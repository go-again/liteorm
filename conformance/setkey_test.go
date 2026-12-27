package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// Models whose auto-increment key an insert writes when it is set, by a gorm tag and by
// an orm tag, and one whose key it never writes.
type (
	skGorm struct {
		ID        uint32 `gorm:"primaryKey"`
		Name      string `gorm:"size:40;uniqueIndex:ux_sk_gorm"`
		N         int
		Code      string       `gorm:"size:40;default:UPPER('ab')"`
		DeletedAt sql.NullTime `gorm:"softDelete"`
	}
	skORM struct {
		ID   *int64 `orm:"id,pk,omitzero"`
		Name string `orm:"name,size:40"`
	}
	skPlain struct {
		ID   int64  `orm:"id,pk"`
		Name string `orm:"name,size:40"`
	}
	// skBare has no tag on its key; the gorm tag is in the struct it embeds.
	skBare struct {
		ID uint32
		skNamed
		N int
	}
	skNamed struct {
		Name string `gorm:"size:40;uniqueIndex:ux_sk_bare"`
	}
)

func (skGorm) TableName() string  { return "sk_gorm" }
func (skORM) TableName() string   { return "sk_orm" }
func (skPlain) TableName() string { return "sk_plain" }
func (skBare) TableName() string  { return "sk_bare" }

// skStored returns the live rows of sk_gorm as "id name n" in the order of their keys.
func skStored(t *testing.T, sess liteorm.Session) []string {
	t.Helper()
	rows, err := orm.NewRepo[skGorm](sess).OrderBy(query.Asc(query.Col[uint32]("id"))).Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = fmt.Sprintf("%d %s %d", r.ID, r.Name, r.N)
	}
	return out
}

// TestSetKey: with omitzero an insert writes an auto-increment key that is set, the
// database assigns one that is zero, and the model holds the key of its row either way.
func TestSetKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		returns := db.Dialect().Features().Has(dialect.FeatReturning) || db.Dialect().Features().Has(dialect.FeatOutput)
		migrate := func(t *testing.T) *orm.Repo[skGorm] {
			t.Helper()
			drop := func() { dropTables(t, db, "sk_gorm", "sk_orm", "sk_plain") }
			drop()
			t.Cleanup(drop)
			if err := errors.Join(orm.AutoMigrate[skGorm](ctx, db), orm.AutoMigrate[skORM](ctx, db), orm.AutoMigrate[skPlain](ctx, db)); err != nil {
				t.Fatal(err)
			}
			return orm.NewRepo[skGorm](db)
		}
		check := func(t *testing.T, want ...string) {
			t.Helper()
			if got := skStored(t, db); !slices.Equal(got, want) {
				t.Errorf("stored %q, want %q", got, want)
			}
		}

		t.Run(string(b.id)+"/Create", func(t *testing.T) {
			repo := migrate(t)
			set, zero := skGorm{ID: 50, Name: "set"}, skGorm{Name: "zero"}
			if err := errors.Join(repo.Create(ctx, &set), repo.Create(ctx, &zero)); err != nil {
				t.Fatal(err)
			}
			if set.ID != 50 || set.Code != "AB" || zero.ID == 0 || zero.Code != "AB" {
				t.Errorf("after Create: %+v and %+v", set, zero)
			}
			// Postgres takes the next key from a sequence that a set key doesn't move.
			if behind := zero.ID < 50; behind != (b.id == conformance.BackendPostgres) {
				t.Errorf("the key after 50 is %d", zero.ID)
			}
			if b.id == conformance.BackendPostgres {
				if _, err := db.ExecContext(ctx, "SELECT setval(pg_get_serial_sequence('sk_gorm', 'id'), (SELECT MAX(id) FROM sk_gorm))"); err != nil {
					t.Fatal(err)
				}
				next := skGorm{Name: "next"}
				if err := repo.Create(ctx, &next); err != nil || next.ID != 51 {
					t.Errorf("after setval: key %d, %v; want 51", next.ID, err)
				}
				if err := repo.Delete(ctx, &next); err != nil {
					t.Fatal(err)
				}
			}
			if err := repo.Create(ctx, &skGorm{ID: 50, Name: "again"}); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("a second row with the key: %v, want ErrUnique", err)
			}
			omitted := skGorm{ID: 70, Name: "omitted"}
			if err := repo.Omit("ID").Create(ctx, &omitted); err != nil || omitted.ID == 70 || omitted.ID == 0 {
				t.Errorf("Omit(ID): key %d, %v", omitted.ID, err)
			}
			if n, err := repo.Count(ctx); err != nil || n != 3 {
				t.Errorf("%d rows, %v; want 3", n, err)
			}

			keys := orm.NewRepo[skORM](db)
			five, none, null := skORM{ID: new(int64(5))}, skORM{ID: new(int64(0))}, skORM{}
			if err := errors.Join(keys.Create(ctx, &five), keys.Create(ctx, &none), keys.Create(ctx, &null)); err != nil {
				t.Fatal(err)
			}
			for _, v := range []skORM{five, none, null} {
				if _, err := keys.Get(ctx, *v.ID); err != nil || *v.ID == 0 {
					t.Errorf("row of key %d: %v", *v.ID, err)
				}
			}
			if *five.ID != 5 {
				t.Errorf("the pointer key is %d, want 5", *five.ID)
			}

			plain := skPlain{ID: 5}
			if err := orm.NewRepo[skPlain](db).Create(ctx, &plain); err != nil || plain.ID != 1 {
				t.Errorf("without omitzero: key %d, %v; want 1", plain.ID, err)
			}
		})

		t.Run(string(b.id)+"/CreateInBatches", func(t *testing.T) {
			repo := migrate(t)
			var vs []*skGorm
			for i, id := range []uint32{120, 110, 0, 0, 130, 0, 105} { // the set keys are out of order
				v := &skGorm{ID: id, Name: fmt.Sprint("r", i), N: i}
				if i == 1 {
					v.Code = "own"
				}
				vs = append(vs, v)
			}
			if err := repo.CreateInBatches(ctx, vs, 5); err != nil {
				t.Fatal(err)
			}
			rows, err := repo.OrderBy(query.Asc(query.Col[int]("n"))).Find(ctx)
			if err != nil || len(rows) != len(vs) {
				t.Fatalf("%d rows, %v", len(rows), err)
			}
			for i, id := range []uint32{120, 110, 0, 0, 130, 0, 105} {
				code := "AB"
				if i == 1 {
					code = "own"
				}
				if got := rows[i]; got.Name != fmt.Sprint("r", i) || got.Code != code || got.ID == 0 || id != 0 && got.ID != id {
					t.Errorf("row %d is %+v, want key %d", i, got, id)
				}
				if returns && *vs[i] != rows[i] || id != 0 && vs[i].ID != id {
					t.Errorf("element %d is %+v, its row %+v", i, *vs[i], rows[i])
				}
			}

			// One statement for each kind of key, all or nothing.
			free, taken := &skGorm{Name: "free"}, &skGorm{ID: 120, Name: "taken"}
			if err := repo.CreateInBatches(ctx, []*skGorm{free, taken}, 0); !errors.Is(err, liteorm.ErrUnique) || free.ID != 0 || taken.ID != 120 {
				t.Errorf("a batch with a taken key: %v; keys %d and %d", err, free.ID, taken.ID)
			}
			if n, err := repo.Count(ctx); err != nil || n != int64(len(vs)) {
				t.Errorf("%d rows, %v; want %d", n, err, len(vs))
			}

			keys := orm.NewRepo[skORM](db) // no other column to read back
			five, three := skORM{ID: new(int64(5)), Name: "five"}, skORM{ID: new(int64(3)), Name: "three"}
			if err := keys.CreateInBatches(ctx, []*skORM{&five, &three}, 0); err != nil || *five.ID != 5 || *three.ID != 3 {
				t.Errorf("keys %d and %d, %v; want 5 and 3", *five.ID, *three.ID, err)
			}
			if got, err := keys.Get(ctx, 3); err != nil || got.Name != "three" {
				t.Errorf("row 3 is %+v, %v", got, err)
			}
		})

		t.Run(string(b.id)+"/Upsert", func(t *testing.T) {
			repo := migrate(t)
			first := skGorm{ID: 40, Name: "a", N: 1}
			if err := repo.Upsert(ctx, &first, query.OnConflict("id")); err != nil || first.ID != 40 {
				t.Fatalf("key %d, %v", first.ID, err)
			}
			byID := skGorm{ID: 40, Name: "b", N: 2}
			if err := repo.Upsert(ctx, &byID, query.OnConflict("id")); err != nil || byID.ID != 40 {
				t.Errorf("on the key: key %d, %v", byID.ID, err)
			}
			check(t, "40 b 2")
			// The row keeps its own key, and the model gets it.
			byName := skGorm{ID: 60, Name: "b", N: 3}
			if err := repo.Upsert(ctx, &byName, query.OnConflict("name")); err != nil || byName.ID != 40 {
				t.Errorf("on the name: key %d, %v; want 40", byName.ID, err)
			}
			check(t, "40 b 3")
			inserted := skGorm{ID: 80, Name: "c", N: 4}
			if err := repo.Upsert(ctx, &inserted, query.OnConflict("name")); err != nil || inserted.ID != 80 {
				t.Errorf("a new name: key %d, %v; want 80", inserted.ID, err)
			}
			if err := repo.Upsert(ctx, &skGorm{ID: 80, Name: "c", N: 5}, query.OnConflict("name").DoNothing()); err != nil {
				t.Error(err)
			}
			check(t, "40 b 3", "80 c 4")
			zero := skGorm{Name: "z", N: 5}
			if err := repo.Upsert(ctx, &zero, query.OnConflict("id")); err != nil || zero.ID == 0 {
				t.Errorf("a zero key: key %d, %v", zero.ID, err)
			}
			if got, err := repo.Get(ctx, zero.ID); err != nil || got.Name != "z" {
				t.Errorf("the row of a zero key: %+v, %v", got, err)
			}
			if err := repo.Upsert(ctx, &skGorm{ID: 1, Name: "b"}, query.OnConflict("name").DoUpdate("id")); err == nil {
				t.Error("an upsert that updates the auto-increment key went through")
			}
		})

		t.Run(string(b.id)+"/Save", func(t *testing.T) {
			repo := migrate(t)
			v := skGorm{ID: 30, Name: "a"}
			if err := repo.Save(ctx, &v); err != nil || v.ID != 30 {
				t.Fatalf("no such row: key %d, %v", v.ID, err)
			}
			v.N = 1
			if err := repo.Save(ctx, &v); err != nil {
				t.Fatal(err)
			}
			check(t, "30 a 1")
			if err := repo.Omit("ID").Save(ctx, &skGorm{ID: 31, Name: "b"}); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("a key the insert would not write: %v, want ErrNoRows", err)
			}
			if err := repo.Delete(ctx, &v); err != nil {
				t.Fatal(err)
			}
			if err := repo.Save(ctx, &skGorm{ID: 30, Name: "c"}); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("a soft-deleted row: %v, want ErrNoRows", err)
			}
			if n, err := repo.IncludeDeleted().Count(ctx); err != nil || n != 1 {
				t.Errorf("%d rows, %v; want 1", n, err)
			}
			if err := orm.NewRepo[skPlain](db).Save(ctx, &skPlain{ID: 7}); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("without omitzero: %v, want ErrNoRows", err)
			}
		})

		t.Run(string(b.id)+"/FirstOrCreate", func(t *testing.T) {
			repo := migrate(t)
			byName := query.Col[string]("name").Eq("a")
			v := skGorm{ID: 20, Name: "a"}
			if created, err := repo.FirstOrCreate(ctx, &v, byName); err != nil || !created || v.ID != 20 {
				t.Errorf("created %v, key %d, %v", created, v.ID, err)
			}
			found := skGorm{ID: 21, Name: "a"}
			if created, err := repo.FirstOrCreate(ctx, &found, byName); err != nil || created || found.ID != 20 {
				t.Errorf("created %v, key %d, %v; want the row 20", created, found.ID, err)
			}
			check(t, "20 a 0")
		})
	}
}

// TestSetKeyUntagged: every insert writes the set key of a model that has a gorm tag on
// another column only.
func TestSetKeyUntagged(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			drop := func() { dropTables(t, db, "sk_bare") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[skBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[skBare](db)
			row := func(id uint32, name string, n int) *skBare {
				return &skBare{ID: id, skNamed: skNamed{Name: name}, N: n}
			}
			set, zero := row(50, "create", 1), row(0, "zero", 2)
			if err := errors.Join(repo.Create(ctx, set), repo.Create(ctx, zero)); err != nil || set.ID != 50 || zero.ID == 0 {
				t.Fatalf("Create: keys %d and %d, %v", set.ID, zero.ID, err)
			}
			if err := repo.Delete(ctx, zero); err != nil {
				t.Fatal(err)
			}
			byName := func(name string) query.Predicate { return query.Col[string]("name").Eq(name) }
			for verb, insert := range map[string]func() error{
				"CreateInBatches": func() error {
					return repo.CreateInBatches(ctx, []*skBare{row(120, "batch a", 3), row(110, "batch b", 4)}, 0)
				},
				"mixed CreateInBatches": func() error {
					mixed := row(0, "mixed zero", 5)
					err := repo.CreateInBatches(ctx, []*skBare{row(130, "mixed set", 6), mixed}, 0)
					_, del := query.Delete[skBare](db).Filter(byName("mixed zero")).Exec(ctx)
					return errors.Join(err, del)
				},
				"Upsert": func() error {
					return errors.Join(
						repo.Upsert(ctx, row(140, "upsert", 0), query.OnConflict("id")),
						repo.Upsert(ctx, row(140, "upsert", 7), query.OnConflict("id")))
				},
				"Save": func() error { return repo.Save(ctx, row(150, "save", 8)) },
				"FirstOrCreate": func() error {
					_, err := repo.FirstOrCreate(ctx, row(160, "first", 9), byName("first"))
					return err
				},
			} {
				if err := insert(); err != nil {
					t.Errorf("%s: %v", verb, err)
				}
			}
			rows, err := repo.OrderBy(query.Asc(query.Col[uint32]("id"))).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range rows {
				got = append(got, fmt.Sprintf("%d %s %d", r.ID, r.Name, r.N))
			}
			if want := []string{"50 create 1", "110 batch b 4", "120 batch a 3", "130 mixed set 6", "140 upsert 7", "150 save 8", "160 first 9"}; !slices.Equal(got, want) {
				t.Errorf("stored %q, want %q", got, want)
			}
		})
	}
}

// TestSetKeyFailure: a failed insert of a set key leaves nothing behind on its
// connection, inside a transaction or not. SQL Server would otherwise refuse both a
// generated key of the same table and a set key of another one.
func TestSetKeyFailure(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "setkey.db"), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1})) {
		db := b.db
		drop := func() { dropTables(t, db, "sk_gorm", "sk_orm") }
		drop()
		t.Cleanup(drop)
		if err := errors.Join(orm.AutoMigrate[skGorm](ctx, db), orm.AutoMigrate[skORM](ctx, db)); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[skGorm](db).Create(ctx, &skGorm{ID: 1000, Name: "taken"}); err != nil {
			t.Fatal(err)
		}
		n := 0
		run := func(t *testing.T, sess liteorm.Session, fail func(insert func(liteorm.Session) error) error) {
			t.Helper()
			for name, insert := range map[string]func(liteorm.Session) error{
				"Create": func(sess liteorm.Session) error {
					return orm.NewRepo[skGorm](sess).Create(ctx, &skGorm{ID: 1000, Name: "dup"})
				},
				"CreateInBatches": func(sess liteorm.Session) error {
					return orm.NewRepo[skGorm](sess).CreateInBatches(ctx, []*skGorm{{ID: 1001, Name: "new"}, {ID: 1000, Name: "dup"}}, 0)
				},
				"Upsert": func(sess liteorm.Session) error {
					return orm.NewRepo[skGorm](sess).Upsert(ctx, &skGorm{ID: 1000, Name: "dup"}, query.OnConflict("name"))
				},
				"Insert": func(sess liteorm.Session) error {
					return query.NewRepo[skGorm](sess).Insert(ctx, &skGorm{ID: 1000, Name: "dup"})
				},
				"InsertMany": func(sess liteorm.Session) error {
					return query.NewRepo[skGorm](sess).InsertMany(ctx, []skGorm{{ID: 1001, Name: "new"}, {ID: 1000, Name: "dup"}})
				},
				"mixed InsertMany": func(sess liteorm.Session) error {
					return query.NewRepo[skGorm](sess).InsertMany(ctx, []skGorm{{Name: "other"}, {ID: 1000, Name: "dup"}})
				},
			} {
				n++
				err := fail(insert)
				if name == "Upsert" && (b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB) {
					// ON DUPLICATE KEY UPDATE takes a conflict on any unique key.
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
				} else if !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("%s of a taken key: %v, want ErrUnique", name, err)
				}
				if err := orm.NewRepo[skGorm](sess).Omit("ID").Create(ctx, &skGorm{Name: fmt.Sprint("gen", n)}); err != nil {
					t.Errorf("after %s, a generated key: %v", name, err)
				}
				if err := orm.NewRepo[skORM](sess).Create(ctx, &skORM{ID: new(int64(n))}); err != nil {
					t.Errorf("after %s, a set key of another table: %v", name, err)
				}
			}
		}
		t.Run(string(b.id)+"/pool", func(t *testing.T) {
			run(t, db, func(insert func(liteorm.Session) error) error { return insert(db) })
		})
		t.Run(string(b.id)+"/transaction", func(t *testing.T) {
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				run(t, tx, func(insert func(liteorm.Session) error) error {
					if b.id != conformance.BackendPostgres {
						return insert(tx)
					}
					// After an error Postgres takes no statement until a savepoint is rolled back.
					return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error { return insert(tx) })
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
