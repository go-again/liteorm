package orm

import (
	"context"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// withSidecars runs write, a write of vs through r that hooks and search sidecar
// writes follow. When T has a hook-synced sidecar on this backend and r's session
// is a *liteorm.DB, write gets a view of r on a transaction instead, so the row
// and its sidecar entry are written together or not at all, and a failure puts
// each generated key back to its value before the call. multi asks for that
// transaction whatever T declares.
func (r *repoCore) withSidecars(ctx context.Context, s *Schema, vs []reflect.Value, multi bool, write func(r *repoCore) error) error {
	multi = multi || hookSynced(s, r.sess.Dialect())
	var restore func()
	if _, onDB := r.sess.(*liteorm.DB); onDB && multi {
		restore = snapshotKeys(s, vs)
	}
	written := false // a hook may panic too
	defer func() {
		if !written && restore != nil {
			restore()
		}
	}()
	err := atomically(ctx, r.sess, multi, func(sess liteorm.Session) error {
		in := *r
		in.sess = sess
		return write(&in)
	})
	written = err == nil
	return err
}

// hookSynced reports whether the ORM write path keeps one of s's search sidecars
// current on d: syncSearchUpsert and syncSearchDelete have work to do. An index
// that doesn't resolve counts, since they then fail after the row's write.
func hookSynced(s *Schema, d dialect.Dialect) bool {
	if len(s.SearchIndexes) == 0 || s.PK == nil {
		return false
	}
	if _, ok := d.(dialect.SearchRowSyncer); !ok {
		return false
	}
	return slices.ContainsFunc(s.SearchIndexes, func(ix SearchIndex) bool {
		spec, err := searchSpecOf(s, ix)
		return err != nil || spec.Kind == dialect.SearchVector && spec.Sync == dialect.SearchSyncHooks
	})
}

// embeddingColumn returns the field of the column that holds the embedding of ix, a
// vector index of s, or nil when it is no column.
func embeddingColumn(s *Schema, ix SearchIndex) *Field {
	if ix.Kind != dialect.SearchVector {
		return nil
	}
	for _, f := range s.Fields {
		if f.GoName == ix.Fields[0] {
			return f
		}
	}
	return nil
}

// syncSearchUpsert keeps hook-synced vector sidecars current after row, an ORM create
// or update of the model value mv. It is a no-op when the model declares no search
// indexes, the backend cannot sync rows, the key is composite or the write skipped the
// row.
//
// An embedding that is a column is indexed as the row holds it, and only by a write of
// that column; an empty one, a NULL, has no entry. One that only the sidecar keeps is
// indexed whatever the columns written, but an empty one leaves the entry as it is, since
// nothing tells a model without its embedding from one read without it.
//
// It runs hooks, the After hooks of the write or nil, when the entries are there: they may
// change the key and the embedding in mv, or write the row again. Only an embedding of the
// sidecar's own that they gave the model is indexed after them, under the key of the row.
func syncSearchUpsert(ctx context.Context, sess liteorm.Session, mv reflect.Value, row rowWrite, hooks func() error) error {
	own, err := syncSearchRow(ctx, sess, mv, row)
	if err != nil || hooks == nil {
		return err
	}
	for i, e := range own {
		if emb := modelField(mv, e.field); hasEmbedding(emb) {
			own[i].indexed = reflect.AppendSlice(reflect.MakeSlice(emb.Type(), 0, emb.Len()), emb).Interface()
		}
	}
	if err := hooks(); err != nil {
		return err
	}
	for _, e := range own {
		if emb := modelField(mv, e.field); hasEmbedding(emb) && !reflect.DeepEqual(emb.Interface(), e.indexed) {
			if err := e.write(emb); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownEmbedding is an embedding of a written row that only the sidecar keeps.
type ownEmbedding struct {
	field   string                        // the field of the model
	indexed any                           // a copy of what the entry holds, nil for none written
	write   func(emb reflect.Value) error // writes the entry of the row
}

// syncSearchRow writes the entries of syncSearchUpsert, and returns the embeddings that
// are no column.
func syncSearchRow(ctx context.Context, sess liteorm.Session, mv reflect.Value, row rowWrite) ([]ownEmbedding, error) {
	if row.skipped {
		return nil, nil
	}
	s, err := schemaOf(mv.Type())
	if err != nil || len(s.SearchIndexes) == 0 || s.PK == nil {
		return nil, err
	}
	rs, ok := sess.Dialect().(dialect.SearchRowSyncer)
	if !ok {
		return nil, nil
	}
	held := mv
	if row.stored.IsValid() {
		held = row.stored
	}
	var own []ownEmbedding
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return nil, err
		}
		if spec.Kind != dialect.SearchVector || spec.Sync != dialect.SearchSyncHooks {
			continue // trigger-synced (or non-vector) indexes maintain themselves
		}
		kv, err := held.FieldByIndexErr(s.PK.GoIndex)
		if err != nil {
			continue // the key sits in a nil embedded pointer: no row to sync
		}
		key := kv.Interface()
		write := func(emb reflect.Value) error {
			stmts, err := rs.UpsertSearchRowSQL(spec, key, emb.Interface())
			if err != nil {
				return err
			}
			return execSearchStmts(ctx, sess, stmts)
		}
		from, column := mv, embeddingColumn(s, ix)
		if column == nil {
			own = append(own, ownEmbedding{field: ix.Fields[0], write: write})
		} else if from = held; !row.stored.IsValid() && !slices.Contains(row.columns, column.Column) {
			continue
		}
		if emb := modelField(from, ix.Fields[0]); hasEmbedding(emb) {
			err = write(emb)
		} else if column != nil {
			var stmts []dialect.SearchStmt
			if stmts, err = rs.DeleteSearchRowSQL(spec, key); err == nil {
				err = execSearchStmts(ctx, sess, stmts)
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return own, nil
}

// hasEmbedding reports whether emb, a field that modelField returned, holds one.
func hasEmbedding(emb reflect.Value) bool {
	return emb.IsValid() && emb.Kind() == reflect.Slice && emb.Len() > 0
}

// syncSearchDelete removes a row from its hook-mode vector sidecars on a hard
// delete (a soft delete leaves the sidecar row in place; the search helpers
// exclude soft-deleted rows at query time).
func syncSearchDelete(ctx context.Context, sess liteorm.Session, s *Schema, rv reflect.Value) error {
	if len(s.SearchIndexes) == 0 || s.PK == nil {
		return nil
	}
	rs, ok := sess.Dialect().(dialect.SearchRowSyncer)
	if !ok {
		return nil
	}
	kv, err := rv.FieldByIndexErr(s.PK.GoIndex)
	if err != nil {
		return nil // the key sits in a nil embedded pointer: no row to remove
	}
	key := kv.Interface()
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return err
		}
		if spec.Kind != dialect.SearchVector || spec.Sync != dialect.SearchSyncHooks {
			continue
		}
		stmts, err := rs.DeleteSearchRowSQL(spec, key)
		if err != nil {
			return err
		}
		if err := execSearchStmts(ctx, sess, stmts); err != nil {
			return err
		}
	}
	return nil
}

// modelField returns the field of model value mv named name, promoted through
// embedded structs, or the zero Value when there is none or it sits in a nil
// embedded pointer.
func modelField(mv reflect.Value, name string) reflect.Value {
	sf, ok := mv.Type().FieldByName(name)
	if !ok {
		return reflect.Value{}
	}
	fv, err := mv.FieldByIndexErr(sf.Index)
	if err != nil {
		return reflect.Value{}
	}
	return fv
}

func execSearchStmts(ctx context.Context, sess liteorm.Session, stmts []dialect.SearchStmt) error {
	for _, st := range stmts {
		if _, err := sess.Exec(ctx, st.SQL, st.Args...); err != nil {
			return err
		}
	}
	return nil
}
