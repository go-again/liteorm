package conformance_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type wtEvent struct {
	ID      int64      `orm:"id,pk,noauto"`
	KindID  int64      `orm:"kind_id"`
	Name    string     `orm:"order,size:50"` // a word that has to be quoted
	N       int64      `orm:"n"`
	At      time.Time  `orm:"at,codec:unixtime"`
	Deleted *time.Time `orm:"deleted_at,softdelete"`
}

func (wtEvent) TableName() string { return "wt_events" }

// wtArchive has the table of old events.
type wtArchive struct{ wtEvent }

func (wtArchive) TableName() string { return "wt_events_2024" }

type wtKind struct {
	ID int64 `orm:"id,pk,noauto"`
	N  int64 `orm:"n"`
}

func (wtKind) TableName() string { return "wt_kinds" }

// TestWriteTable: Update and Delete with Table write the other table and leave the model's
// own one alone.
func TestWriteTable(t *testing.T) {
	ctx := t.Context()
	const old = "wt_events_2024"
	id, kind, name, n := query.Col[int64]("id"), query.Col[int64]("kind_id"), query.Col[string]("order"), query.Col[int64]("n")
	at := query.Col[time.Time]("at").Of("wt_events")
	when := time.Unix(1700000000, 0).UTC()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "wt_events", old, "wt_kinds")
			t.Cleanup(func() { dropTables(t, db, "wt_events", old, "wt_kinds") })
			if err := orm.AutoMigrateAll(ctx, db, []any{wtEvent{}, wtArchive{}, wtKind{}}); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[wtKind](db).InsertMany(ctx, []wtKind{{1, 10}, {2, 20}}); err != nil {
				t.Fatal(err)
			}
			var events []wtEvent
			for i := range int64(4) {
				events = append(events, wtEvent{ID: i + 1, KindID: i%2 + 1, Name: "e", N: i + 1, At: when.Add(time.Duration(i) * time.Hour)})
			}
			archived := make([]wtArchive, len(events))
			for i, e := range events {
				archived[i] = wtArchive{e}
			}
			if err := errors.Join(query.NewRepo[wtEvent](db).InsertMany(ctx, events), query.NewRepo[wtArchive](db).InsertMany(ctx, archived)); err != nil {
				t.Fatal(err)
			}
			check := func(what string, got int64, err error, want int64, ns ...int64) {
				t.Helper()
				if err != nil || got != want {
					t.Fatalf("%s: %d rows, %v; want %d", what, got, err, want)
				}
				rows, err := query.Pluck(ctx, query.Select[wtEvent](db).From(old).OrderBy(query.Asc(id)), n)
				if err != nil || !slices.Equal(rows, ns) {
					t.Fatalf("%s: n is %v, %v; want %v", what, rows, err, ns)
				}
			}
			update := func() *query.UpdateBuilder[wtEvent] { return query.Update[wtEvent](db).Table(old) }
			kinds := func() *query.SelectBuilder[wtKind] { return query.Select[wtKind](db).Project("1") }

			got, err := update().Set(n.Of("wt_events").Inc(100), name.To("x")).Filter(id.Of("wt_events").Eq(1)).Exec(ctx)
			check("a key", got, err, 1, 101, 2, 3, 4)
			got, err = update().Set(n.ToExpr("? + ? * ?", n.Of("wt_events"), id, 10)).Filter(at.Eq(when.Add(time.Hour))).Exec(ctx)
			check("a codec and an expression", got, err, 1, 101, 22, 3, 4)
			got, err = update().Set(n.To(0)).Where("? = ? AND ? > ?", name, "e", id.Of("wt_events"), 1).
				Filter(query.Exists(kinds().Filter(id.EqCol(kind.Of("wt_events")), n.Eq(10)))).Exec(ctx)
			check("a subquery", got, err, 1, 101, 22, 0, 4)
			want := []int64{101, 22, 0, 4}
			if db.Dialect().Features().Has(dialect.FeatUpdateFrom) {
				got, err = update().Set(n.ToExpr("wt_kinds.n")).From("wt_kinds").Where("? = wt_kinds.id", kind).Filter(id.Of("wt_events").In(3, 4)).Exec(ctx)
				check("from", got, err, 2, 101, 22, 10, 20)
				want = []int64{101, 22, 10, 20}
			}
			if db.Dialect().Features().Has(dialect.FeatReturning) || db.Dialect().Features().Has(dialect.FeatOutput) {
				rows, err := update().Set(name.To("y")).Filter(id.Of("wt_events").Eq(1)).Returning(ctx)
				if err != nil || len(rows) != 1 || rows[0].Name != "y" || rows[0].N != 101 || !rows[0].At.Equal(when) {
					t.Errorf("returning: %+v, %v", rows, err)
				}
			}
			if _, err := update().Set(n.To(1)).Exec(ctx); !errors.Is(err, query.ErrUnfilteredWrite) {
				t.Errorf("without a condition: %v", err)
			}
			// A subquery on the model's own table reads that one.
			got, err = query.Delete[wtEvent](db).Table(old).Filter(id.InQuery(query.Select[wtEvent](db).Project("id").Filter(n.Of("wt_events").Eq(2)))).Exec(ctx)
			check("a delete by the own table", got, err, 1, slices.Delete(slices.Clone(want), 1, 2)...)
			got, err = query.Delete[wtEvent](db).Table(old).Filter(id.Of("wt_events").Ne(1)).Exec(ctx)
			check("a delete", got, err, 2, 101)

			left, err := query.Pluck(ctx, query.Select[wtEvent](db).Filter(name.Eq("e")).OrderBy(query.Asc(id)), n)
			if err != nil || !slices.Equal(left, []int64{1, 2, 3, 4}) {
				t.Errorf("the own table has %v, %v", left, err)
			}
			_, err = query.Delete[wtEvent](db).Table("wt_missing").Filter(id.Eq(1)).Exec(ctx)
			if err == nil || liteorm.IsNoRows(err) {
				t.Errorf("a table that doesn't exist: %v", err)
			}
		})
	}
}
