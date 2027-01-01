package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// atomicDoc keeps its embedding in the hook-synced sidecar only.
type atomicDoc struct {
	ID        int64
	Slug      string       `orm:"slug,unique"`
	DeletedAt sql.NullTime `orm:"deleted_at,softdelete"`
	Embedding []float32    `orm:"-"`
}

func (atomicDoc) TableName() string { return "atomic_docs" }

func (atomicDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 3)}
}

// atomicSetup migrates atomicDoc, stores one row and then breaks the sidecar,
// so every later write to it fails after the row's own write succeeded.
func atomicSetup(t *testing.T) (*liteorm.DB, *atomicDoc) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "atomic.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[atomicDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	doc := &atomicDoc{Slug: "kept", Embedding: []float32{1, 0, 0}}
	if err := orm.NewRepo[atomicDoc](db).Create(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "DROP TABLE atomic_docs_vec"); err != nil {
		t.Fatal(err)
	}
	return db, doc
}

func atomicRows(t *testing.T, sess liteorm.Session) []atomicDoc {
	t.Helper()
	rows, err := query.Select[atomicDoc](sess).OrderBy(query.Asc(query.Col[int64]("id"))).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestSearchSidecarWriteIsAtomic: a write through the Repo whose sidecar write
// fails leaves the row as it was, and the model without the key of a row that
// doesn't exist.
func TestSearchSidecarWriteIsAtomic(t *testing.T) {
	ctx := context.Background()
	emb := []float32{0, 1, 0}
	for _, tc := range []struct {
		name  string
		write func(r *orm.Repo[atomicDoc], kept *atomicDoc) (created []*atomicDoc, err error)
	}{
		{"Create", func(r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			d := &atomicDoc{Slug: "a", Embedding: emb}
			return []*atomicDoc{d}, r.Create(ctx, d)
		}},
		{"CreateMany", func(r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			ds := []*atomicDoc{{Slug: "a", Embedding: emb}, {Slug: "b", Embedding: emb}, {Slug: "c", Embedding: emb}}
			return ds, r.CreateMany(ctx, ds, 2)
		}},
		{"Upsert", func(r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			d := &atomicDoc{Slug: "a", Embedding: emb}
			return []*atomicDoc{d}, r.Upsert(ctx, d, query.OnConflict("slug"))
		}},
		{"UpsertMany", func(r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			ds := []*atomicDoc{{Slug: "a", Embedding: emb}, {Slug: "b", Embedding: emb}}
			return ds, r.UpsertMany(ctx, ds, 2, query.OnConflict("slug"))
		}},
		{"Update", func(r *orm.Repo[atomicDoc], kept *atomicDoc) ([]*atomicDoc, error) {
			kept.Slug = "changed"
			return nil, r.Update(ctx, kept)
		}},
		{"ForceDelete", func(r *orm.Repo[atomicDoc], kept *atomicDoc) ([]*atomicDoc, error) {
			return nil, r.ForceDelete(ctx, kept)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, kept := atomicSetup(t)
			before := atomicRows(t, db)
			created, err := tc.write(orm.NewRepo[atomicDoc](db), kept)
			if err == nil {
				t.Fatal("the write succeeded without its sidecar")
			}
			if after := atomicRows(t, db); !reflect.DeepEqual(after, before) {
				t.Errorf("rows after the failure = %+v, want %+v", after, before)
			}
			for _, d := range created {
				if d.ID != 0 {
					t.Errorf("model %q holds key %d of a row that was rolled back", d.Slug, d.ID)
				}
			}
		})
	}
}

// TestSearchSidecarRestoreIsAtomic: a Restore whose sidecar write fails leaves
// the row, and the model, deleted.
func TestSearchSidecarRestoreIsAtomic(t *testing.T) {
	ctx := context.Background()
	db, doc := atomicSetup(t)
	repo := orm.NewRepo[atomicDoc](db)
	if err := repo.Delete(ctx, doc); err != nil { // a soft delete leaves the sidecar alone
		t.Fatal(err)
	}
	if err := repo.Restore(ctx, doc); err == nil {
		t.Fatal("Restore succeeded without its sidecar")
	}
	if rows := atomicRows(t, db); !rows[0].DeletedAt.Valid || !doc.DeletedAt.Valid {
		t.Errorf("after the failure: row deleted %v, model deleted %v, want both", rows[0].DeletedAt.Valid, doc.DeletedAt.Valid)
	}
}

// panickyDoc is an atomicDoc whose AfterUpdate hook panics.
type panickyDoc atomicDoc

func (panickyDoc) TableName() string { return "atomic_docs" }

func (panickyDoc) SearchIndexes() []orm.SearchIndex { return atomicDoc{}.SearchIndexes() }

func (*panickyDoc) AfterUpdate(context.Context, *orm.Event[panickyDoc]) error { panic("no") }

// TestSearchSidecarRestoreWithPanic: a Restore whose hook panics leaves the row, and the
// model, deleted.
func TestSearchSidecarRestoreWithPanic(t *testing.T) {
	ctx := context.Background()
	db, doc := atomicSetup(t)
	if err := orm.AutoMigrate[atomicDoc](ctx, db); err != nil { // the sidecar again
		t.Fatal(err)
	}
	if err := orm.NewRepo[atomicDoc](db).Delete(ctx, doc); err != nil {
		t.Fatal(err)
	}
	panicky := panickyDoc(*doc)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Restore didn't pass the panic of the hook on")
			}
		}()
		_ = orm.NewRepo[panickyDoc](db).Restore(ctx, &panicky)
	}()
	if rows := atomicRows(t, db); !rows[0].DeletedAt.Valid || !panicky.DeletedAt.Valid {
		t.Errorf("after the panic: row deleted %v, model deleted %v, want both", rows[0].DeletedAt.Valid, panicky.DeletedAt.Valid)
	}
}

// TestSearchSidecarWriteInCallersTransaction: inside a caller's transaction the
// caller decides: the failed write's row is still there until the rollback.
func TestSearchSidecarWriteInCallersTransaction(t *testing.T) {
	ctx := context.Background()
	db, _ := atomicSetup(t)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := &atomicDoc{Slug: "a", Embedding: []float32{0, 1, 0}}
	if err := orm.NewRepo[atomicDoc](tx).Create(ctx, d); err == nil {
		t.Fatal("Create succeeded without its sidecar")
	}
	if n := len(atomicRows(t, tx)); n != 2 || d.ID == 0 {
		t.Errorf("in the transaction: %d rows, key %d, want the row the caller can still keep", n, d.ID)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(atomicRows(t, db)); n != 1 {
		t.Errorf("after the rollback: %d rows, want 1", n)
	}
}

type atomicShelf struct {
	ID   int64
	Docs []shelvedDoc `orm:"fk:shelf_id"`
}

type shelvedDoc struct {
	ID        int64
	ShelfID   int64     `orm:"shelf_id"`
	Embedding []float32 `orm:"-"`
}

func (shelvedDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 3)}
}

// TestSearchSidecarCreateWithRelations: the sidecar entry of a related row is written
// with it, and one that fails leaves no row of the call.
func TestSearchSidecarCreateWithRelations(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "shelves.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrateAll(ctx, db, []any{atomicShelf{}, shelvedDoc{}}); err != nil {
		t.Fatal(err)
	}
	shelves := orm.NewRepo[atomicShelf](db)
	shelf := &atomicShelf{Docs: []shelvedDoc{{Embedding: []float32{1, 0, 0}}, {Embedding: []float32{0, 1, 0}}}}
	if err := shelves.CreateWithRelations(ctx, shelf); err != nil {
		t.Fatal(err)
	}
	for _, d := range shelf.Docs {
		n, err := query.Raw[int](ctx, db, "SELECT count(*) FROM shelved_doc_vec WHERE rowid = ? AND vec_distance_l2(embedding, ?) = 0", d.ID, vblob(d.Embedding...))
		if err != nil || len(n) != 1 || n[0] != 1 {
			t.Errorf("doc %d: %v sidecar entries with its embedding, %v; want 1", d.ID, n, err)
		}
	}

	if _, err := db.Exec(ctx, "DROP TABLE shelved_doc_vec"); err != nil {
		t.Fatal(err)
	}
	lost := &atomicShelf{Docs: []shelvedDoc{{Embedding: []float32{0, 0, 1}}}}
	if err := shelves.CreateWithRelations(ctx, lost); err == nil || !strings.Contains(err.Error(), "atomicShelf.Docs[0]: ") {
		t.Errorf("err = %v, want one that names the doc", err)
	}
	if lost.ID != 0 || lost.Docs[0].ID != 0 || lost.Docs[0].ShelfID != 0 {
		t.Errorf("the structs hold keys of rows that were rolled back: %+v", lost)
	}
	if n, err := shelves.Count(ctx); err != nil || n != 1 {
		t.Errorf("%d shelves, %v; want 1", n, err)
	}
	if n, err := orm.NewRepo[shelvedDoc](db).Count(ctx); err != nil || n != 2 {
		t.Errorf("%d docs, %v; want 2", n, err)
	}
}

// TestSearchSidecarUpsertInBatches: a batch upsert keys each sidecar entry by its own
// row, one that existed included.
func TestSearchSidecarUpsertInBatches(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[atomicDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[atomicDoc](db)
	kept := &atomicDoc{Slug: "kept", Embedding: []float32{1, 0, 0}}
	if err := repo.Create(ctx, kept); err != nil {
		t.Fatal(err)
	}
	ds := []*atomicDoc{{Slug: "a", Embedding: []float32{0, 1, 0}}, {Slug: "kept", Embedding: []float32{0, 0, 1}}}
	if err := repo.UpsertMany(ctx, ds, 0, query.OnConflict("slug").DoUpdate("slug")); err != nil {
		t.Fatal(err)
	}
	if ds[0].ID == 0 || ds[1].ID != kept.ID {
		t.Errorf("keys %d and %d, want a new one and %d", ds[0].ID, ds[1].ID, kept.ID)
	}
	for _, d := range ds {
		n, err := query.Raw[int](ctx, db, "SELECT count(*) FROM atomic_docs_vec WHERE rowid = ? AND vec_distance_l2(embedding, ?) = 0", d.ID, vblob(d.Embedding...))
		if err != nil || len(n) != 1 || n[0] != 1 {
			t.Errorf("%s: %v sidecar entries with its embedding, %v; want 1", d.Slug, n, err)
		}
	}
}

// stopAt ends the context of a call at its n-th statement, the steps of its transaction
// included.
type stopAt struct {
	left   int
	cancel context.CancelFunc
}

func (o *stopAt) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	if o.left--; o.left == 0 {
		o.cancel()
	}
	return ctx
}

func (*stopAt) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// TestSearchSidecarCanceledWrite: a write whose context ends at any of its statements
// leaves the rows, their sidecar entries and the structs as they were.
func TestSearchSidecarCanceledWrite(t *testing.T) {
	ctx := context.Background()
	emb := []float32{0, 1, 0}
	for name, write := range map[string]func(ctx context.Context, r *orm.Repo[atomicDoc], kept *atomicDoc) (created []*atomicDoc, err error){
		"Create": func(ctx context.Context, r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			d := &atomicDoc{Slug: "a", Embedding: emb}
			return []*atomicDoc{d}, r.Create(ctx, d)
		},
		"CreateMany": func(ctx context.Context, r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			ds := []*atomicDoc{{Slug: "a", Embedding: emb}, {Slug: "b", Embedding: emb}, {Slug: "c", Embedding: emb}}
			return ds, r.CreateMany(ctx, ds, 2)
		},
		"UpsertMany": func(ctx context.Context, r *orm.Repo[atomicDoc], _ *atomicDoc) ([]*atomicDoc, error) {
			ds := []*atomicDoc{{Slug: "a", Embedding: emb}, {Slug: "kept", Embedding: emb}}
			return ds, r.UpsertMany(ctx, ds, 1, query.OnConflict("slug"))
		},
		"Update": func(ctx context.Context, r *orm.Repo[atomicDoc], kept *atomicDoc) ([]*atomicDoc, error) {
			kept.Slug, kept.Embedding = "changed", emb
			return nil, r.Update(ctx, kept)
		},
		"ForceDelete": func(ctx context.Context, r *orm.Repo[atomicDoc], kept *atomicDoc) ([]*atomicDoc, error) {
			return nil, r.ForceDelete(ctx, kept)
		},
	} {
		t.Run(name, func(t *testing.T) {
			for at := 1; ; at++ {
				o := &stopAt{}
				db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "canceled.db"), liteorm.WithObserver(o))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				if err := orm.AutoMigrate[atomicDoc](ctx, db); err != nil {
					t.Fatal(err)
				}
				repo, kept := orm.NewRepo[atomicDoc](db), &atomicDoc{Slug: "kept", Embedding: []float32{1, 0, 0}}
				if err := repo.Create(ctx, kept); err != nil {
					t.Fatal(err)
				}
				before := atomicRows(t, db)
				short, cancel := context.WithCancel(ctx)
				o.left, o.cancel = at, cancel
				created, err := write(short, repo, kept)
				fired := o.left <= 0
				cancel()
				if !fired {
					if err != nil || at < 4 {
						t.Errorf("after %d statements: %v", at-1, err)
					}
					return
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("statement %d: %v", at, err)
				}
				if after := atomicRows(t, db); !reflect.DeepEqual(after, before) {
					t.Errorf("statement %d: rows %+v, want %+v", at, after, before)
				}
				if n, err := query.Raw[int](ctx, db, "SELECT count(*) FROM atomic_docs_vec WHERE rowid = ? AND vec_distance_l2(embedding, ?) = 0", before[0].ID, vblob(1, 0, 0)); err != nil || n[0] != 1 {
					t.Errorf("statement %d: %v entries of the old embedding, %v", at, n, err)
				}
				if n, err := query.Raw[int](ctx, db, "SELECT count(*) FROM atomic_docs_vec"); err != nil || n[0] != 1 {
					t.Errorf("statement %d: %v sidecar entries, %v", at, n, err)
				}
				for _, d := range created {
					if d.ID != 0 {
						t.Errorf("statement %d: %q has the key %d", at, d.Slug, d.ID)
					}
				}
			}
		})
	}
}
