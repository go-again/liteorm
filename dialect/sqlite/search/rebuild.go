package search

import (
	"context"
	"fmt"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// Rebuild fills every search index model T declares from T's base table, as if
// each row had been written after the index was created. A sidecar indexes only
// the writes made after AutoMigrate provisioned it, so call Rebuild once after
// adding a search index to a table that already has rows, after adopting a
// previous table name, or after rows were written with the sync triggers
// dropped (sqlite.DropTriggers).
//
// What each index is rebuilt from:
//
//   - A full-text index is rebuilt by FTS5 from the base table's text columns.
//   - A vector index kept in sync by triggers (its embedding is a stored column)
//     is emptied and refilled from that column; a row whose embedding is NULL
//     has no entry, and an entry whose row is gone is dropped.
//   - A vector index kept in sync by hooks (its embedding is not stored on the
//     base table) has nothing to rebuild from and is left as it is: it is
//     filled by the ORM write path, so save the rows with their embeddings. To
//     empty it first, drop it with orm.DropSearchIndexes and let AutoMigrate
//     create it again.
//
// Rebuild runs in one transaction: on a *liteorm.DB it begins and commits its
// own, and on a transaction it joins the caller's. It takes any SQLite session,
// including a remote one, and returns sqlite.ErrUnsupportedBackend for a session
// on another dialect. A model that declares no search index is an error.
func Rebuild[T any](ctx context.Context, sess liteorm.Session) error {
	if sess.Dialect() != sqlgen.SQLite {
		return sqlite.ErrUnsupportedBackend
	}
	specs, err := orm.SearchSpecs[T]()
	if err != nil {
		return err
	}
	if len(specs) == 0 {
		return fmt.Errorf("%w: %T has no search index", ErrNoIndex, *new(T))
	}
	var stmts []string
	for _, spec := range specs {
		s, err := rebuildSQL(sess, spec)
		if err != nil {
			return err
		}
		stmts = append(stmts, s...)
	}
	run := func(s liteorm.Session) error {
		for _, q := range stmts {
			if _, err := s.ExecContext(ctx, q); err != nil {
				return fmt.Errorf("search: rebuild %T: %w", *new(T), err)
			}
		}
		return nil
	}
	if db, ok := sess.(*liteorm.DB); ok {
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return run(tx) })
	}
	return run(sess)
}

// rebuildSQL returns the statements that refill one sidecar from its base table:
// FTS5's 'rebuild' command for an external-content full-text index, and a delete
// then a copy of the stored embedding column for a trigger-synced vector index,
// keyed as the sync triggers key it. A hook-synced vector index has no stored
// source and yields no statement.
func rebuildSQL(sess liteorm.Session, spec dialect.SearchSpec) ([]string, error) {
	name := quoteIdent(sess, spec.Name)
	switch spec.Kind {
	case dialect.SearchFullText:
		return []string{"INSERT INTO " + name + "(" + name + ") VALUES('rebuild')"}, nil
	case dialect.SearchVector:
		switch spec.Sync {
		case dialect.SearchSyncHooks:
			return nil, nil
		case dialect.SearchSyncTriggers:
			keyCol := "rowid"
			if !spec.RowidKeyed() {
				keyCol = quoteIdent(sess, spec.PKColumn)
			}
			pk, emb := quoteIdent(sess, spec.PKColumn), quoteIdent(sess, spec.Columns[0])
			return []string{
				"DELETE FROM " + name,
				"INSERT INTO " + name + "(" + keyCol + ", embedding) SELECT " + pk + ", " + emb +
					" FROM " + quoteIdent(sess, spec.Table) + " WHERE " + emb + " IS NOT NULL",
			}, nil
		}
		return nil, fmt.Errorf("search: vector index %q has unknown sync %v", spec.Name, spec.Sync)
	}
	return nil, fmt.Errorf("search: index %q has unknown kind %v", spec.Name, spec.Kind)
}
