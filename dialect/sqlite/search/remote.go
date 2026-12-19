package search

import (
	"context"
	"fmt"

	"gosqlite.org/fusion"
	"gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
)

// This file gives the search read-paths a SQL implementation for REMOTE sessions
// — a liteorm.DB backed by a *sql.DB (e.g. a quicSQL server) rather than a local
// *gosqlite.DB. The native vec/fts handles need the in-process database; over the
// wire the same searches run as ordinary SQL against the vec0/fts5 sidecars,
// which the server executes (it must have vec0 registered and fts5 built in). The
// server owns those sidecars; the client only issues MATCH queries. Model loading
// (loadHits) already runs as SQL, so it is reused unchanged.

// runsAsSQL selects the read path for sess. A database opened in-process by
// dialect/sqlite uses the native vec/fts handles (false). Any other SQLite
// session — a remote quicSQL handle, a transaction, a pinned connection — runs the
// searches as SQL through the session (true). A session on another dialect has no
// vec0/fts5 sidecars and returns ErrUnsupportedBackend.
func runsAsSQL(sess liteorm.Session) (bool, error) {
	if _, ok := sqlite.Conn(sess); ok {
		return false, nil
	}
	if sess.Dialect() != sqlgen.SQLite {
		return false, ErrUnsupportedBackend
	}
	return true, nil
}

// vecEncoding maps a SearchSpec encoding token to the gosqlite/vec encoding used
// to bind the query vector on the right-hand side of MATCH: a float column takes
// JSON text; int8/bit columns quantize the JSON vector at the SQL layer.
func vecEncoding(enc string) vec.Encoding {
	switch enc {
	case "int8":
		return vec.Int8
	case "bit":
		return vec.Bit
	default:
		return vec.JSON
	}
}

// vectorScoredSQL runs a KNN search against a vec0 sidecar as SQL and returns the
// ranked (key, distance) pairs. The key column is the vec rowid for an int64 PK,
// or the model's PK column for a keyed sidecar. k is inlined (it is a validated
// int, and vec0 wants the KNN bound as a literal LIMIT).
func vectorScoredSQL(ctx context.Context, sess liteorm.Session, spec dialect.SearchSpec, query []float32, k int) ([]scoredKey, error) {
	keyCol := "rowid"
	if !spec.RowidKeyed() {
		keyCol = spec.PKColumn
	}
	ph, val := vec.Encode(query, vecEncoding(spec.Encoding))
	q := fmt.Sprintf(`SELECT %s, distance FROM %s WHERE embedding MATCH %s ORDER BY distance LIMIT %d`,
		quoteIdent(sess, keyCol), quoteIdent(sess, spec.Name), ph, k)
	return scanScored(ctx, sess, q, spec.RowidKeyed(), val)
}

// ftsScoredSQL runs an FTS5 MATCH query against an fts5 sidecar as SQL and returns
// the ranked (key, bm25 rank) pairs. FTS5 sidecars are int64-keyed: the sidecar
// rowid is the model's content_rowid (its PK). Query.Build() renders the MATCH
// expression, bound as a parameter.
func ftsScoredSQL(ctx context.Context, sess liteorm.Session, spec dialect.SearchSpec, query Query, k int) ([]scoredKey, error) {
	tbl := quoteIdent(sess, spec.Name)
	q := fmt.Sprintf(`SELECT rowid, rank FROM %s WHERE %s MATCH ? ORDER BY rank LIMIT %d`, tbl, tbl, k)
	return scanScored(ctx, sess, q, true, query.Build())
}

// hybridSQL runs the vector and full-text SQL searches and fuses their rankings
// with the same reciprocal rank fusion the native Hybrid uses. It is int64-keyed,
// matching the native path.
func hybridSQL[T any](ctx context.Context, sess liteorm.Session, vspec, fspec dialect.SearchSpec, query []float32, q Query, k int, opts ...Option) ([]Hit[T], error) {
	vItems, err := vectorScoredSQL(ctx, sess, vspec, query, k)
	if err != nil {
		return nil, err
	}
	tItems, err := ftsScoredSQL(ctx, sess, fspec, q, k)
	if err != nil {
		return nil, err
	}
	fused, err := fusion.RRF2(intKeys(vItems), intKeys(tItems), append([]Option{fusion.WithLimit(k)}, opts...)...)
	if err != nil {
		return nil, err
	}
	items := make([]scoredKey, len(fused))
	for i, r := range fused {
		items[i] = scoredKey{key: r.Key, score: r.Score}
	}
	return loadHits[T](ctx, sess, items)
}

// scanScored runs a (key, score) query through the session and collects ranked
// results. keyIsInt selects the key scan type (int64 rowid vs a string PK).
func scanScored(ctx context.Context, sess liteorm.Session, query string, keyIsInt bool, args ...any) ([]scoredKey, error) {
	rows, err := sess.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []scoredKey
	for rows.Next() {
		var score float64
		if keyIsInt {
			var key int64
			if err := rows.Scan(&key, &score); err != nil {
				return nil, err
			}
			out = append(out, scoredKey{key: key, score: score})
		} else {
			var key string
			if err := rows.Scan(&key, &score); err != nil {
				return nil, err
			}
			out = append(out, scoredKey{key: key, score: score})
		}
	}
	return out, rows.Err()
}

// intKeys extracts the int64 keys from scored results (the hybrid path is
// int64-keyed; a non-int key is skipped rather than panicking).
func intKeys(items []scoredKey) []int64 {
	out := make([]int64, 0, len(items))
	for _, it := range items {
		if k, ok := it.key.(int64); ok {
			out = append(out, k)
		}
	}
	return out
}

// quoteIdent quotes a SQL identifier via the session's dialect — the same quoting
// the dialect uses when it provisions the sidecar table and key-column names.
func quoteIdent(sess liteorm.Session, id string) string {
	return string(sess.Dialect().QuoteIdent(nil, id))
}
