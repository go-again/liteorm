package search

import (
	"context"
	"fmt"

	"gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// sqlScorer runs the searches as ordinary SQL through the session against the
// vec0/fts5 sidecars, for a SQLite session without an in-process database: a
// remote quicSQL handle (the server executes the SQL and must have vec0
// registered and fts5 built in; it owns the sidecars), a transaction, or a pinned
// connection. Model loading (loadHits) already runs as SQL, so it is shared with
// the in-process path.
type sqlScorer struct{ sess liteorm.Session }

// vector runs a KNN search against a vec0 sidecar and returns the ranked (key,
// distance) pairs. The key column is the vec rowid for an integer PK, or the
// model's PK column for a keyed sidecar. k is inlined (it is a validated int,
// and vec0 wants the KNN bound as a literal LIMIT).
func (q sqlScorer) vector(ctx context.Context, spec dialect.SearchSpec, query []float32, k int) ([]scoredKey, error) {
	keyCol := "rowid"
	if !spec.RowidKeyed() {
		keyCol = spec.PKColumn
	}
	opts, err := vectorOptions(spec)
	if err != nil {
		return nil, err
	}
	ph, val := vec.Encode(query, opts.Encoding)
	stmt := fmt.Sprintf(`SELECT %s, distance FROM %s WHERE embedding MATCH %s ORDER BY distance LIMIT %d`,
		quoteIdent(q.sess, keyCol), quoteIdent(q.sess, spec.Name), ph, k)
	return scanScored(ctx, q.sess, stmt, spec.RowidKeyed(), val)
}

// fullText runs an FTS5 MATCH query against an fts5 sidecar and returns the
// ranked (key, bm25 rank) pairs. FTS5 sidecars are int64-keyed: the sidecar
// rowid is the model's content_rowid (its PK). Query.Build() renders the MATCH
// expression, bound as a parameter.
func (q sqlScorer) fullText(ctx context.Context, spec dialect.SearchSpec, query Query, k int) ([]scoredKey, error) {
	tbl := quoteIdent(q.sess, spec.Name)
	stmt := fmt.Sprintf(`SELECT rowid, rank FROM %s WHERE %s MATCH ? ORDER BY rank LIMIT %d`, tbl, tbl, k)
	return scanScored(ctx, q.sess, stmt, true, query.Build())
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

// quoteIdent quotes a SQL identifier via the session's dialect — the same quoting
// the dialect uses when it provisions the sidecar table and key-column names.
func quoteIdent(sess liteorm.Session, id string) string {
	return string(sess.Dialect().QuoteIdent(nil, id))
}
