package conformance_test

import (
	"context"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type utDoc struct {
	ID      int64
	Code    string `orm:"code,unique,size:40"`
	Name    string
	Updated time.Time `orm:"updated,autoupdatetime"`
	Millis  *int64    `orm:"millis,autoupdatetime:milli"`
	Parts   []utPart  `orm:"fk:doc_id"`
}

// utPart has a key that its insert writes.
type utPart struct {
	Code    string    `orm:"code,pk,size:40"`
	DocID   int64     `orm:"doc_id"`
	Updated time.Time `orm:"updated,autoupdatetime"`
}

func (utDoc) TableName() string  { return "ut_docs" }
func (utPart) TableName() string { return "ut_parts" }

// TestInsertKeepsUpdateTime: an insert stamps an autoupdatetime field only while it is
// zero, whichever call inserts, and every update stamps it, that of an upsert included.
func TestInsertKeepsUpdateTime(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	own := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	ownMillis := own.UnixMilli()
	byCode := query.OnConflict("code")
	updated := query.Col[time.Time]("updated")

	type step struct {
		name string
		run  func(sess liteorm.Session, d *utDoc) error
		want time.Time // of the row, for a struct that holds own
	}
	docs := func(sess liteorm.Session) *orm.Repo[utDoc] { return orm.NewRepo[utDoc](sess) }
	upsert := func(oc query.OnConflictSpec) func(liteorm.Session, *utDoc) error {
		return func(sess liteorm.Session, d *utDoc) error { return docs(sess).Upsert(ctx, d, oc) }
	}
	upsertMany := func(sess liteorm.Session, d *utDoc) error {
		other := &utDoc{Code: "other"}
		return docs(sess).UpsertInBatches(ctx, []*utDoc{other, d}, byCode, 0)
	}
	inserts := []step{
		{"Create", func(sess liteorm.Session, d *utDoc) error { return docs(sess).Create(ctx, d) }, own},
		{"CreateInBatches", func(sess liteorm.Session, d *utDoc) error {
			return docs(sess).CreateInBatches(ctx, []*utDoc{{Code: "other"}, d}, 0)
		}, own},
		{"CreateWithRelations", func(sess liteorm.Session, d *utDoc) error { return docs(sess).CreateWithRelations(ctx, d) }, own},
		{"Save, zero key", func(sess liteorm.Session, d *utDoc) error { return docs(sess).Save(ctx, d) }, own},
		{"FirstOrCreate", func(sess liteorm.Session, d *utDoc) error {
			_, err := docs(sess).FirstOrCreate(ctx, d, query.Col[string]("code").Eq(d.Code))
			return err
		}, own},
		{"Upsert", upsert(byCode), own},
		{"UpsertInBatches", upsertMany, own},
	}
	updates := []step{ // of the row that exists
		{"Update", func(sess liteorm.Session, d *utDoc) error { return docs(sess).Update(ctx, d) }, now},
		{"Updates", func(sess liteorm.Session, d *utDoc) error {
			return docs(sess).Updates(ctx, d, "name", "updated", "millis")
		}, now},
		{"Save", func(sess liteorm.Session, d *utDoc) error { return docs(sess).Save(ctx, d) }, now},
		{"Upsert", upsert(byCode), now},
		{"UpsertInBatches", upsertMany, now},
		{"Upsert, DoUpdate", upsert(byCode.DoUpdate("name", "updated", "millis")), now},
		{"Upsert, Set", upsert(byCode.DoUpdate("name", "millis").Set(updated.ToExpr("?", updated.Proposed()))), own},
	}

	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"ut_parts", "ut_docs"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrateAll(ctx, db, []any{utDoc{}, utPart{}}); err != nil {
				t.Fatal(err)
			}
			row := func(t *testing.T, code string) utDoc {
				t.Helper()
				d, err := query.Select[utDoc](db).Filter(query.Col[string]("code").Eq(code)).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			check := func(t *testing.T, what string, d utDoc, want, wantMillis time.Time) {
				t.Helper()
				if !d.Updated.Equal(want) || d.Millis == nil || *d.Millis != wantMillis.UnixMilli() {
					t.Errorf("%s: updated %v, millis %v; want %v, %v", what, d.Updated, d.Millis, want, wantMillis)
				}
			}
			clear := func(t *testing.T) {
				t.Helper()
				execAll(t, b.db, "DELETE FROM ut_parts", "DELETE FROM ut_docs")
			}

			for _, s := range inserts {
				t.Run("insert/"+s.name, func(t *testing.T) {
					clear(t)
					d := utDoc{Code: "set", Updated: own, Millis: &ownMillis}
					if err := s.run(db, &d); err != nil {
						t.Fatal(err)
					}
					check(t, "the struct with a time", d, own, own)
					check(t, "its row", row(t, "set"), s.want, s.want)
					clear(t)
					d = utDoc{Code: "zero"}
					if err := s.run(db, &d); err != nil {
						t.Fatal(err)
					}
					check(t, "the struct without a time", d, now, now)
					check(t, "its row", row(t, "zero"), now, now)
				})
			}
			for _, s := range updates {
				t.Run("update/"+s.name, func(t *testing.T) {
					clear(t)
					d := utDoc{Code: "set", Updated: own, Millis: &ownMillis}
					if err := docs(db).Create(ctx, &d); err != nil {
						t.Fatal(err)
					}
					d.ID = row(t, "set").ID // MySQL doesn't return it for a batch
					d.Name = "changed"
					if err := s.run(db, &d); err != nil {
						t.Fatal(err)
					}
					got := row(t, "set")
					check(t, "the row", got, s.want, now)
					if got.Name != "changed" {
						t.Errorf("name = %q, want the row updated", got.Name)
					}
				})
			}

			t.Run("related rows", func(t *testing.T) {
				clear(t)
				d := utDoc{Code: "doc", Parts: []utPart{{Code: "set", Updated: own}, {Code: "zero"}}}
				if err := docs(db).CreateWithRelations(ctx, &d); err != nil {
					t.Fatal(err)
				}
				parts := orm.NewRepo[utPart](db)
				for code, want := range map[string]time.Time{"set": own, "zero": now} {
					if p, err := parts.Get(ctx, code); err != nil || !p.Updated.Equal(want) {
						t.Errorf("part %s: %+v, %v; want updated %v", code, p, err, want)
					}
				}
				// Save stamps a row it finds by its key and one it inserts under it.
				for _, code := range []string{"set", "new"} {
					p := utPart{Code: code, DocID: d.ID, Updated: own}
					if err := parts.Save(ctx, &p); err != nil {
						t.Fatal(err)
					}
					if got, err := parts.Get(ctx, code); err != nil || !got.Updated.Equal(now) || !p.Updated.Equal(now) {
						t.Errorf("Save of part %s: struct %+v, row %+v, %v; want both stamped", code, p, got, err)
					}
				}
			})

			t.Run("upsert without the column", func(t *testing.T) {
				clear(t)
				d := utDoc{Code: "set", Updated: own, Millis: &ownMillis}
				if err := docs(db).Create(ctx, &d); err != nil {
					t.Fatal(err)
				}
				if err := docs(db).Upsert(ctx, &utDoc{Code: "set", Name: "changed"}, byCode.DoUpdate("name")); err != nil {
					t.Fatal(err)
				}
				if got := row(t, "set"); got.Name != "changed" || !got.Updated.Equal(own) {
					t.Errorf("row %+v, want only the name changed", got)
				}
			})
		})
	}
}
