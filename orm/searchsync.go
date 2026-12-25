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
func (r *Repo[T]) withSidecars(ctx context.Context, s *Schema, vs []*T, multi bool, write func(r *Repo[T]) error) error {
	multi = multi || hookSynced(s, r.sess.Dialect())
	var restore func()
	if _, onDB := r.sess.(*liteorm.DB); onDB && multi {
		restore = snapshotKeys(s, vs)
	}
	err := atomically(ctx, r.sess, multi, func(sess liteorm.Session) error {
		in := *r
		in.sess = sess
		return write(&in)
	})
	if err != nil && restore != nil {
		restore()
	}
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

// syncSearchUpsert keeps hook-synced vector sidecars current after an ORM create
// or update of the model value mv, upserting its embedding into each hook-mode vector sidecar.
// It is a no-op when the model declares no search indexes, the backend cannot
// sync rows, the key is composite, or the embedding is empty (a partial write
// that did not set it) — matching the "skip empty embeddings" behavior so a
// keyless update never clobbers the sidecar with a zero vector. So it is when row says
// that the write skipped mv, whose key and embedding aren't those of a row then.
func syncSearchUpsert(ctx context.Context, sess liteorm.Session, mv reflect.Value, row rowWrite) error {
	if row.skipped {
		return nil
	}
	s, err := schemaOf(mv.Type())
	if err != nil || len(s.SearchIndexes) == 0 || s.PK == nil {
		return err
	}
	rs, ok := sess.Dialect().(dialect.SearchRowSyncer)
	if !ok {
		return nil
	}
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return err
		}
		if spec.Kind != dialect.SearchVector || spec.Sync != dialect.SearchSyncHooks {
			continue // trigger-synced (or non-vector) indexes maintain themselves
		}
		emb := modelField(mv, ix.Fields[0])
		if !emb.IsValid() || emb.Kind() != reflect.Slice || emb.Len() == 0 {
			continue
		}
		kv := row.key
		if !kv.IsValid() {
			if kv, err = mv.FieldByIndexErr(s.PK.Index); err != nil {
				continue // the key sits in a nil embedded pointer: no row to sync
			}
		}
		key := kv.Interface()
		stmts, err := rs.UpsertSearchRowSQL(spec, key, emb.Interface())
		if err != nil {
			return err
		}
		if err := execSearchStmts(ctx, sess, stmts); err != nil {
			return err
		}
	}
	return nil
}

// syncSearchDelete removes a row from its hook-mode vector sidecars on a hard
// delete (a soft delete leaves the sidecar row in place; the search helpers
// exclude soft-deleted rows at query time).
func syncSearchDelete[T any](ctx context.Context, sess liteorm.Session, s *Schema, v *T) error {
	if len(s.SearchIndexes) == 0 || s.PK == nil {
		return nil
	}
	rs, ok := sess.Dialect().(dialect.SearchRowSyncer)
	if !ok {
		return nil
	}
	kv, err := reflect.ValueOf(v).Elem().FieldByIndexErr(s.PK.Index)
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
		if _, err := sess.ExecContext(ctx, st.SQL, st.Args...); err != nil {
			return err
		}
	}
	return nil
}
