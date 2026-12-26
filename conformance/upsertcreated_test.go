package conformance_test

import (
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type upsertCreated struct {
	Slug    string    `orm:"slug,pk,size:40"`
	Name    string    `orm:"name"`
	Created time.Time `orm:"created,autocreatetime"`
	Millis  int64     `gorm:"column:millis;autoCreateTime:milli"`
	Seen    int64     `orm:"seen,autocreatetime,autoupdatetime"`
	Updated time.Time `orm:"updated,autoupdatetime"`
}

func (upsertCreated) TableName() string { return "upsert_created" }

// TestUpsertKeepsCreateTime: an upsert that updates a row leaves the time the row was
// created alone, through either front-end and in a batch, unless DoUpdate names the column.
func TestUpsertKeepsCreateTime(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			dropTables(t, b.db, "upsert_created")
			t.Cleanup(func() { dropTables(t, b.db, "upsert_created") })
			born := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
			now := born
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrate[upsertCreated](ctx, db); err != nil {
				t.Fatal(err)
			}
			byOrm, byQuery, slug := orm.NewRepo[upsertCreated](db), query.NewRepo[upsertCreated](db), query.OnConflict("slug")
			if err := byOrm.Upsert(ctx, &upsertCreated{Slug: "a", Name: "new"}, slug); err != nil {
				t.Fatal(err)
			}
			check := func(step, name string, created, seen time.Time) {
				t.Helper()
				got, err := byOrm.Get(ctx, "a")
				if err != nil {
					t.Fatal(err)
				}
				if got.Name != name || !got.Created.Equal(created) || got.Millis != created.UnixMilli() || got.Seen != seen.Unix() || !got.Updated.Equal(seen) {
					t.Errorf("%s: the row is %+v, want %s, created %v and updated %v", step, got, name, created, seen)
				}
			}
			check("the insert", "new", born, born)

			later := func() time.Time { now = now.Add(time.Hour); return now }
			row := func(name string) upsertCreated {
				at := later()
				return upsertCreated{Slug: "a", Name: name, Created: at, Millis: at.UnixMilli(), Seen: at.Unix(), Updated: at}
			}
			later()
			if err := byOrm.Upsert(ctx, &upsertCreated{Slug: "a", Name: "zero"}, slug); err != nil {
				t.Fatal(err)
			}
			check("Upsert of a struct without times", "zero", born, now)
			v := row("set")
			if err := byOrm.Upsert(ctx, &v, slug); err != nil {
				t.Fatal(err)
			}
			check("Upsert of a struct with times", "set", born, now)
			v = row("batch")
			if err := byOrm.UpsertInBatches(ctx, []*upsertCreated{&v, {Slug: "b"}}, slug, 10); err != nil {
				t.Fatal(err)
			}
			check("UpsertInBatches", "batch", born, now)
			v = row("query")
			if err := byQuery.Upsert(ctx, &v, slug); err != nil {
				t.Fatal(err)
			}
			check("Upsert of query", "query", born, now)
			if err := byQuery.UpsertMany(ctx, []upsertCreated{row("many"), {Slug: "b", Created: now, Updated: now}}, slug); err != nil {
				t.Fatal(err)
			}
			check("UpsertMany", "many", born, now)

			all := slug.DoUpdate("name", "created", "millis", "seen", "updated")
			v = row("named")
			if err := byOrm.Upsert(ctx, &v, all); err != nil {
				t.Fatal(err)
			}
			check("Upsert with DoUpdate", "named", now, now)
			v = row("named again")
			if err := byQuery.Upsert(ctx, &v, all); err != nil {
				t.Fatal(err)
			}
			check("Upsert of query with DoUpdate", "named again", now, now)
		})
	}
}
