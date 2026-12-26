package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"testing"

	_ "gosqlite.org/vec"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models below differ in the key and in the kind of their hook-synced index.

type upAuto struct {
	ID        int64
	Slug      string    `orm:"slug,unique"`
	Title     string    `orm:"title"`
	Embedding []float32 `orm:"-" vec:"dim=8;sync=hooks"`
}

type upOmitZero struct {
	ID        int64     `orm:"id,pk,omitzero"`
	Slug      string    `orm:"slug,unique"`
	Title     string    `orm:"title"`
	Embedding []float32 `orm:"-" vec:"dim=8;metric=l2;encoding=int8;sync=hooks"`
}

type upString struct {
	Code      string    `orm:"code,pk"`
	Slug      string    `orm:"slug,unique"`
	Title     string    `orm:"title"`
	Embedding []float32 `orm:"-" vec:"dim=8;metric=hamming;encoding=bit;sync=hooks"`
}

type upNumber struct {
	ID        int64     `orm:"id,pk,noauto"`
	Slug      string    `orm:"slug,unique"`
	Title     string    `orm:"title"`
	Embedding []float32 `orm:"-"`
}

func (upNumber) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 8).WithMetric(orm.L1).WithSync(orm.SyncHooks)}
}

// upStored has its embedding in the table too, encoded by the caller.
type upStored struct {
	Code      string `orm:"code,pk"`
	Slug      string `orm:"slug,unique"`
	Title     string `orm:"title"`
	Embedding []byte `orm:"embedding" vec:"dim=8;sync=hooks"`
}

// upVec is a vector that differs from the others in every encoding.
func upVec(n int) []float32 {
	v := make([]float32, 8)
	for i := range v {
		v[i] = -0.25
		if n>>i&1 == 1 {
			v[i] = 0.25
		}
	}
	return v
}

// upKind is a model and how to make and read a row of it. n is the key it gets and vec
// its embedding.
type upKind[T any] struct {
	stored func(vec int) string // SQL of the embedding as the index holds it
	model  func(n int, slug, title string, vec int) *T
	key    func(v *T) any
	auto   bool // an upsert reads the key of the row back into the model
	column bool // the embedding is a column too, which the index has to match
}

func vecSQL(quantize string) func(int) string {
	return func(n int) string {
		f := fmt.Sprintf("x'%x'", vblob(upVec(n)...))
		if quantize == "" {
			return f
		}
		return fmt.Sprintf(quantize, "vec_f32("+f+")")
	}
}

// upEntries returns the entries of T's index, the embedding in hex by the key.
func upEntries[T any](t *testing.T, sess liteorm.Session) map[string]string {
	t.Helper()
	specs, err := orm.SearchSpecs[T]()
	if err != nil {
		t.Fatal(err)
	}
	key := "rowid"
	if !specs[0].RowidKeyed() {
		key = specs[0].PKColumn
	}
	rows, err := sess.QueryContext(context.Background(), `SELECT CAST(`+key+` AS TEXT), hex(embedding) FROM "`+specs[0].Name+`"`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var k, e string
		if err := rows.Scan(&k, &e); err != nil {
			t.Fatal(err)
		}
		got[k] = e
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// check compares the index with the rows that have the slugs of want, and with the
// embeddings it names or, when they are a column, with those in the table.
func (k upKind[T]) check(t *testing.T, sess liteorm.Session, table string, want map[string]int) {
	t.Helper()
	entries := map[string]string{}
	for slug, vec := range want {
		embedding := "embedding"
		if !k.column {
			embedding = k.stored(vec)
		}
		rows, err := sess.QueryContext(context.Background(), `SELECT CAST(`+k.keyColumn(t)+` AS TEXT), hex(`+embedding+`) FROM "`+table+`" WHERE slug = ?`, slug)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for rows.Next() {
			var key, e string
			if err := rows.Scan(&key, &e); err != nil {
				t.Fatal(err)
			}
			entries[key] = e
			n++
		}
		_ = rows.Close()
		if n != 1 {
			t.Fatalf("%d rows with the slug %q", n, slug)
		}
	}
	if got := upEntries[T](t, sess); !maps.Equal(got, entries) {
		t.Errorf("the index holds %v, want %v", got, entries)
	}
}

func (k upKind[T]) keyColumn(t *testing.T) string {
	t.Helper()
	s, err := orm.SchemaOf[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s.PK.Column
}

func (k upKind[T]) run(t *testing.T) {
	ctx := context.Background()
	s, err := orm.SchemaOf[T]()
	if err != nil {
		t.Fatal(err)
	}
	onSlug := query.OnConflict("slug")
	type repo = *orm.Repo[T]
	// Every case starts with the row "a", of key 1 and embedding 1.
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, r repo) error
		want  map[string]int
	}{
		{"skipped", func(t *testing.T, r repo) error {
			v := k.model(9, "a", "new", 2)
			before := k.key(v)
			if err := r.Upsert(ctx, v, onSlug.DoNothing()); err != nil {
				return err
			}
			if got := k.key(v); got != before {
				t.Errorf("the skipped model has the key %v, had %v", got, before)
			}
			return nil
		}, map[string]int{"a": 1}},
		{"skipped on any conflict", func(t *testing.T, r repo) error {
			return r.Upsert(ctx, k.model(9, "a", "new", 2), query.OnConflict().DoNothing())
		}, map[string]int{"a": 1}},
		{"stored", func(t *testing.T, r repo) error {
			return r.Upsert(ctx, k.model(9, "b", "new", 2), onSlug.DoNothing())
		}, map[string]int{"a": 1, "b": 2}},
		{"batch", func(t *testing.T, r repo) error {
			return r.UpsertInBatches(ctx, []*T{
				k.model(5, "b", "", 2), k.model(6, "a", "", 3), k.model(7, "b", "", 4), k.model(8, "c", "", 5),
			}, onSlug.DoNothing(), 0)
		}, map[string]int{"a": 1, "b": 2, "c": 5}},
		{"batches", func(t *testing.T, r repo) error {
			return r.UpsertInBatches(ctx, []*T{
				k.model(5, "a", "", 2), k.model(6, "b", "", 3), k.model(7, "b", "", 4), k.model(8, "a", "", 5), k.model(4, "c", "", 6),
			}, onSlug.DoNothing(), 2)
		}, map[string]int{"a": 1, "b": 3, "c": 6}},
		{"updated", func(t *testing.T, r repo) error {
			v := k.model(9, "a", "new", 2)
			if err := r.Upsert(ctx, v, onSlug.DoUpdate("title")); err != nil {
				return err
			}
			want := k.key(k.model(9, "", "", 0))
			if k.auto {
				want = int64(1)
			}
			if got := k.key(v); got != want {
				t.Errorf("the model has the key %v, want %v", got, want)
			}
			return nil
		}, map[string]int{"a": 2}},
		{"updated by default", func(t *testing.T, r repo) error {
			return r.Upsert(ctx, k.model(9, "a", "new", 2), onSlug)
		}, map[string]int{"a": 2}},
		{"updated by Set", func(t *testing.T, r repo) error {
			title := query.Col[string]("title")
			return r.Upsert(ctx, k.model(9, "a", "new", 2), onSlug.Set(title.To("set")))
		}, map[string]int{"a": 2}},
		{"updated under a condition", func(t *testing.T, r repo) error {
			return r.Upsert(ctx, k.model(9, "a", "new", 2), onSlug.DoUpdate("title").Filter(query.Col[string]("title").Eq("old")))
		}, map[string]int{"a": 2}},
		{"left alone by a condition", func(t *testing.T, r repo) error {
			v := k.model(9, "a", "new", 2)
			err := r.Upsert(ctx, v, onSlug.DoUpdate("title").Filter(query.Col[string]("title").Eq("other")))
			if !errors.Is(err, liteorm.ErrNoRows) || !reflect.DeepEqual(v, k.model(9, "a", "new", 2)) {
				return fmt.Errorf("the upsert gave %v and %+v, want ErrNoRows and the model as it was", err, v)
			}
			return nil
		}, map[string]int{"a": 1}},
		{"batch updated", func(t *testing.T, r repo) error {
			return r.UpsertInBatches(ctx, []*T{
				k.model(5, "b", "", 2), k.model(6, "a", "", 3), k.model(7, "b", "", 4), k.model(8, "c", "", 5),
			}, onSlug.DoUpdate("title"), 0)
		}, map[string]int{"a": 3, "b": 4, "c": 5}},
		{"update refused by a trigger", func(t *testing.T, r repo) error {
			return r.Upsert(ctx, k.model(9, "a", "refused", 2), onSlug.DoUpdate("title"))
		}, map[string]int{"a": 1}},
	} {
		for _, where := range []string{"db", "tx", "remote"} {
			t.Run(tc.name+"/"+where, func(t *testing.T) {
				var db *liteorm.DB
				if where == "remote" {
					db = openRemoteFake(t)
				} else {
					var err error
					if db, err = sqlite.Open(ctx, filepath.Join(t.TempDir(), "up.db")); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = db.Close() })
				}
				if err := orm.AutoMigrate[T](ctx, db); err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, `CREATE TRIGGER refuse BEFORE UPDATE ON "`+s.Table+`" WHEN NEW.title = 'refused' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[T](db).Create(ctx, k.model(1, "a", "old", 1)); err != nil {
					t.Fatal(err)
				}
				k.check(t, db, s.Table, map[string]int{"a": 1})
				if where != "tx" {
					err = tc.write(t, orm.NewRepo[T](db))
				} else {
					err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return tc.write(t, orm.NewRepo[T](tx)) })
				}
				if err != nil {
					t.Fatal(err)
				}
				k.check(t, db, s.Table, tc.want)
			})
		}
	}
}

// TestUpsertAndTheSearchIndex: after an upsert the index has the embedding of each row
// that was stored or updated, under the key the row has in the table. A row that was
// skipped leaves the index alone.
func TestUpsertAndTheSearchIndex(t *testing.T) {
	code := func(n int) string { return fmt.Sprintf("k%d", n) }
	t.Run("auto-increment key", upKind[upAuto]{
		stored: vecSQL(""), auto: true, key: func(v *upAuto) any { return v.ID },
		model: func(n int, slug, title string, vec int) *upAuto {
			return &upAuto{ID: int64(n), Slug: slug, Title: title, Embedding: upVec(vec)}
		},
	}.run)
	t.Run("zero auto-increment key", upKind[upAuto]{
		stored: vecSQL(""), auto: true, key: func(v *upAuto) any { return v.ID },
		model: func(_ int, slug, title string, vec int) *upAuto {
			return &upAuto{Slug: slug, Title: title, Embedding: upVec(vec)}
		},
	}.run)
	t.Run("omitzero key and int8", upKind[upOmitZero]{
		stored: vecSQL("vec_quantize_int8(%s, 'unit')"), auto: true, key: func(v *upOmitZero) any { return v.ID },
		model: func(n int, slug, title string, vec int) *upOmitZero {
			return &upOmitZero{ID: int64(n), Slug: slug, Title: title, Embedding: upVec(vec)}
		},
	}.run)
	t.Run("string key and bit", upKind[upString]{
		stored: vecSQL("vec_quantize_binary(%s)"), key: func(v *upString) any { return v.Code },
		model: func(n int, slug, title string, vec int) *upString {
			return &upString{Code: code(n), Slug: slug, Title: title, Embedding: upVec(vec)}
		},
	}.run)
	t.Run("assigned integer key", upKind[upNumber]{
		stored: vecSQL(""), key: func(v *upNumber) any { return v.ID },
		model: func(n int, slug, title string, vec int) *upNumber {
			return &upNumber{ID: int64(n), Slug: slug, Title: title, Embedding: upVec(vec)}
		},
	}.run)
	t.Run("stored embedding", upKind[upStored]{
		stored: vecSQL(""), column: true, key: func(v *upStored) any { return v.Code },
		model: func(n int, slug, title string, vec int) *upStored {
			return &upStored{Code: code(n), Slug: slug, Title: title, Embedding: vblob(upVec(vec)...)}
		},
	}.run)
}

// TestEmptyHookSyncedIndex: dropping a hook-synced index and saving the rows again is the
// way to get rid of its wrong entries.
func TestEmptyHookSyncedIndex(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "up.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[upString](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[upString](db)
	row := &upString{Code: "k1", Slug: "a", Embedding: upVec(1)}
	if err := repo.Create(ctx, row); err != nil {
		t.Fatal(err)
	}
	specs, err := orm.SearchSpecs[upString]()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO "`+specs[0].Name+`"(code, embedding) VALUES ('k9', vec_quantize_binary(vec_f32(?)))`, vblob(upVec(2)...)); err != nil {
		t.Fatal(err)
	}
	if err := orm.DropSearchIndexes[upString](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[upString](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got := upEntries[upString](t, db); !maps.Equal(got, map[string]string{"k1": "01"}) {
		t.Errorf("the index holds %v, want the entry of k1 alone", got)
	}
}
