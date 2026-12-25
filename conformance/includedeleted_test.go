package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// idFlag has unique indexes over every row, one in an orm and one in a gorm tag.
type idFlag struct {
	ID        int64
	Key       string       `orm:"flag_key,size:40,uniqueindex::includedeleted"`
	Owner     string       `orm:"owner,size:40,uniqueindex:ux_id_flag_pair:includedeleted"`
	Slug      string       `gorm:"size:40;uniqueIndex:ux_id_flag_pair"`
	Tag       string       `gorm:"size:40;uniqueIndex:ux_id_flag_tag,includeDeleted"`
	Note      string       `orm:"note,size:40"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (idFlag) TableName() string { return "id_flags" }

// idFlagLive is idFlag with the indexes a soft-delete model has without the option.
type idFlagLive struct {
	ID        int64
	Key       string       `orm:"flag_key,size:40,unique"`
	Owner     string       `orm:"owner,size:40,uniqueindex:ux_id_flag_pair"`
	Slug      string       `orm:"slug,size:40,uniqueindex:ux_id_flag_pair"`
	Tag       string       `orm:"tag,size:40,uniqueindex:ux_id_flag_tag"`
	Note      string       `orm:"note,size:40"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (idFlagLive) TableName() string { return "id_flags" }

// idFlagBare is idFlag without indexes.
type idFlagBare struct {
	ID        int64
	Key       string `orm:"flag_key,size:40"`
	Owner     string `orm:"owner,size:40"`
	Slug      string `orm:"slug,size:40"`
	Tag       string `orm:"tag,size:40"`
	Note      string `orm:"note,size:40"`
	DeletedAt sql.NullTime
}

func (idFlagBare) TableName() string { return "id_flags" }

// TestIndexIncludeDeleted: a unique index with includedeleted covers the soft-deleted rows
// on every backend, a live one that already does is neither reported nor replaced, and the
// upserts find a deleted row by it.
func TestIndexIncludeDeleted(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		drop := func() { dropTables(t, db, "id_flags") }
		t.Cleanup(drop)
		q := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
		// inSync fails the test when AutoMigrate, Diff or GenerateMigration finds
		// something to do or to report, whether it may replace indexes or not.
		inSync := func(t *testing.T) {
			t.Helper()
			before := indexNames(t, db, "id_flags")
			report := orm.WithChangedIndexReport(func(c orm.IndexChange) { t.Errorf("reported %+v", c) })
			for _, opts := range [][]orm.MigrateOption{{report}, {report, orm.WithReplaceChangedIndexes()}} {
				if err := orm.AutoMigrate[idFlag](ctx, db, opts...); err != nil {
					t.Fatal(err)
				}
			}
			if after := indexNames(t, db, "id_flags"); !reflect.DeepEqual(after, before) {
				t.Errorf("AutoMigrate changed the indexes: %+v -> %+v", before, after)
			}
			if ch, err := orm.Diff[idFlag](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff = %+v, %v; want none", ch, err)
			}
			if up, down, err := orm.GenerateMigration[idFlag](ctx, db); err != nil || up != "" || down != "" {
				t.Errorf("GenerateMigration = %q, %q, %v; want none", up, down, err)
			}
		}

		t.Run(string(b.id)+"/Built", func(t *testing.T) {
			drop()
			if err := orm.AutoMigrate[idFlag](ctx, db); err != nil {
				t.Fatal(err)
			}
			inSync(t)
			repo := orm.NewRepo[idFlag](db)
			gone := idFlag{Key: "k", Owner: "o", Slug: "s", Tag: "t"}
			if err := repo.Create(ctx, &gone); err != nil {
				t.Fatal(err)
			}
			if err := repo.Delete(ctx, &gone); err != nil {
				t.Fatal(err)
			}
			for name, v := range map[string]idFlag{
				"own index":  {Key: "k", Owner: "x", Slug: "x", Tag: "x"},
				"composite":  {Key: "x", Owner: "o", Slug: "s", Tag: "x"},
				"gorm index": {Key: "x", Owner: "x", Slug: "x", Tag: "t"},
			} {
				if err := repo.Create(ctx, &v); !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("%s: Create with a deleted row's value = %v, want ErrUnique", name, err)
				}
			}
			if err := repo.Create(ctx, &idFlag{Key: "x", Owner: "o", Slug: "x", Tag: "x"}); err != nil {
				t.Errorf("Create with values of its own: %v", err)
			}
		})

		t.Run(string(b.id)+"/Live", func(t *testing.T) {
			drop()
			if err := orm.AutoMigrate[idFlagBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			// SQL Server counts NULLs as equal, so the index of a nullable column
			// leaves them out there.
			where := func(cols ...string) string {
				if b.id != conformance.BackendMSSQL {
					return ""
				}
				s := " WHERE "
				for i, c := range cols {
					if i > 0 {
						s += " AND "
					}
					s += q(c) + " IS NOT NULL"
				}
				return s
			}
			execAll(t, db,
				"CREATE UNIQUE INDEX idx_id_flags_flag_key ON id_flags (flag_key)"+where("flag_key"),
				"CREATE UNIQUE INDEX ux_id_flag_pair ON id_flags (owner, slug)"+where("owner", "slug"),
				"CREATE UNIQUE INDEX ux_id_flag_tag ON id_flags (tag)"+where("tag"))
			if err := orm.AutoMigrate[idFlag](ctx, db); err != nil { // adds the index on deleted_at
				t.Fatal(err)
			}
			if ixs := indexNames(t, db, "id_flags"); len(ixs) != 4 || !ixs["idx_id_flags_flag_key"].Unique {
				t.Errorf("indexes = %+v, want the three unique ones and that on deleted_at", ixs)
			}
			inSync(t)
		})

		t.Run(string(b.id)+"/Changed", func(t *testing.T) {
			drop()
			if err := orm.AutoMigrate[idFlagLive](ctx, db); err != nil {
				t.Fatal(err)
			}
			ch, err := orm.Diff[idFlag](ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if !indexesLiveRows(db) {
				inSync(t) // the unique index covers every row with or without the option
				return
			}
			if len(ch.ChangedIndexes) != 3 {
				t.Errorf("Diff = %+v, want the three unique indexes changed", ch)
			}
			if err := orm.AutoMigrate[idFlag](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			inSync(t)
		})

		for name, upsert := range usUpserts[idFlag](db) {
			t.Run(string(b.id)+"/Upsert "+name, func(t *testing.T) {
				for _, c := range []struct {
					name    string
					oc      query.OnConflictSpec
					note    string
					deleted bool
				}{
					{"every column", query.OnConflict("flag_key"), "new", false},
					{"named column", query.OnConflict("flag_key").DoUpdate("note"), "new", true},
					{"nothing", query.OnConflict("flag_key").DoNothing(), "old", true},
				} {
					drop()
					if err := orm.AutoMigrate[idFlag](ctx, db); err != nil {
						t.Fatal(err)
					}
					gone := idFlag{Key: "k", Owner: "o", Slug: "s", Tag: "t", Note: "old", DeletedAt: sql.NullTime{Time: time.Now(), Valid: true}}
					if err := orm.NewRepo[idFlag](db).Create(ctx, &gone); err != nil {
						t.Fatal(err)
					}
					if err := upsert(ctx, []idFlag{{Key: "k", Owner: "o2", Slug: "s2", Tag: "t2", Note: "new"}}, c.oc); err != nil {
						t.Errorf("%s: %v", c.name, err)
						continue
					}
					got, err := orm.NewRepo[idFlag](db).IncludeDeleted().Find(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if len(got) != 1 || got[0].ID != gone.ID || got[0].Note != c.note || got[0].DeletedAt.Valid != c.deleted {
						t.Errorf("%s: rows = %+v, want the one row with note %q, deleted %v", c.name, got, c.note, c.deleted)
					}
				}
			})
		}
	}
}
