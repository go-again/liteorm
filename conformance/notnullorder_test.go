package conformance_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// nnoTime is a time type that reads a NULL, as many of a program's own do.
type nnoTime time.Time

func (n nnoTime) Value() (driver.Value, error) { return time.Time(n), nil }

func (n *nnoTime) Scan(src any) error {
	t, _ := src.(time.Time)
	*n = nnoTime(t)
	return nil
}

// nnoBeat declares NOT NULL columns whose fields can read a NULL.
type nnoBeat struct {
	ID        int64      `gorm:"primaryKey;autoIncrement:false"`
	Who       string     `gorm:"size:40;not null;index:nno_who_at,priority:1"`
	At        nnoTime    `gorm:"not null;index:nno_who_at,priority:2"`
	Seen      *time.Time `orm:"seen,notnull,index"`
	Note      *string    `gorm:"size:40;index"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete,notnull"` // stays nullable
}

func (nnoBeat) TableName() string { return "nno_beats" }

// nnoOwner has the names of those columns in another table.
type nnoOwner struct {
	ID  int64  `gorm:"primaryKey;autoIncrement:false"`
	Who string `gorm:"size:40;not null"`
	At  *nnoTime
}

func (nnoOwner) TableName() string { return "nno_owners" }

// TestNotNullIndexes: a NOT NULL column keeps the database's own order in an index and in a
// typed term, whatever its Go type, so that the one serves the other and plain SQL too. An
// index that holds its NULLs first is a changed index.
func TestNotNullIndexes(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "nno.db"), log.options()...) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatNullsSortHigh) {
			continue
		}
		dropTables(t, db, "nno_beats")
		t.Cleanup(func() { dropTables(t, db, "nno_beats") })
		if err := orm.AutoMigrate[nnoBeat](ctx, db); err != nil {
			t.Fatal(err)
		}
		wantSettled[nnoBeat](t, db, &log)
		defs := map[string]string{
			"nno_who_at":              "(who, at)",
			"ix_nno_beats_seen":       "(seen)",
			"ix_nno_beats_note":       "(note NULLS FIRST)",
			"ix_nno_beats_deleted_at": "(deleted_at NULLS FIRST)",
		}
		wantIndexDefs(t, db, "nno_beats", defs)

		execAll(t, db,
			`INSERT INTO nno_beats (id, who, at, seen) SELECT g, 'u' || g % 3, now() - g * interval '1 minute', now() FROM generate_series(1, 20000) g`,
			"ANALYZE nno_beats")
		who, at := query.Col[string]("who"), query.Col[nnoTime]("at")
		if _, err := query.Select[nnoBeat](db).Filter(who.Eq("u1")).OrderBy(query.Desc(at)).Limit(1).All(ctx); err != nil {
			t.Fatal(err)
		}
		typed := explain(t, db, log.query.SQL, log.query.Args...)
		if _, err := query.Into[nnoBeat, struct{ N int64 }](ctx, query.Select[nnoBeat](db).Limit(1),
			query.RowNumber().Over(query.NewWindow().PartitionBy(who.Expr()).OrderBy(query.Desc(at)), "n")); err != nil {
			t.Fatal(err)
		}
		window := log.query.SQL
		if strings.Contains(window, "NULLS") {
			t.Errorf("window: %s, want no order of NULLs", window)
		}
		for name, plan := range map[string]string{
			"typed": typed,
			"plain": explain(t, db, "SELECT id FROM nno_beats WHERE who = 'u1' ORDER BY at DESC LIMIT 1"),
		} {
			if !strings.Contains(plan, "nno_who_at") || strings.Contains(plan, "Sort") {
				t.Errorf("the %s query isn't read in order from the index:\n%s", name, plan)
			}
		}

		// The index of a program that didn't look at the constraint.
		execAll(t, db, "DROP INDEX nno_who_at", "CREATE INDEX nno_who_at ON nno_beats (who, at NULLS FIRST)")
		var got []string
		if err := orm.AutoMigrate[nnoBeat](ctx, db, orm.WithChangedIndexReport(func(c orm.IndexChange) { got = append(got, c.Live.Name+": "+c.Difference) })); err != nil {
			t.Fatal(err)
		}
		ch, err := orm.Diff[nnoBeat](ctx, db)
		if len(got) != 1 || !strings.HasPrefix(got[0], "nno_who_at: NULL order: ") || err != nil || len(ch.ChangedIndexes) != 1 {
			t.Errorf("AutoMigrate reported %q, Diff %+v, %v; want nno_who_at", got, ch.ChangedIndexes, err)
		}
		if err := orm.AutoMigrate[nnoBeat](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
			t.Fatal(err)
		}
		wantIndexDefs(t, db, "nno_beats", defs)

		// The tag is taken at its word: a live column without the constraint keeps its NULLs
		// where the database sorts them, unless the term places them.
		execAll(t, db, "ALTER TABLE nno_beats ALTER seen DROP NOT NULL", "UPDATE nno_beats SET seen = NULL WHERE id = 7")
		wantSettled[nnoBeat](t, db, &log)
		seen := query.Col[*time.Time]("seen")
		for term, wantNull := range map[query.OrderTerm]bool{query.Asc(seen): false, query.Asc(seen).NullsFirst(): true} {
			first, err := query.Select[nnoBeat](db).OrderBy(term).First(ctx)
			if err != nil || (first.Seen == nil) != wantNull {
				t.Errorf("%+v: %+v, %v first; want a NULL first: %t", term, first, err, wantNull)
			}
		}
	}
}

// TestNotNullOrder: a typed term puts NULLs below every value also where a NOT NULL column
// has some: in the rows an outer join adds, in another table, and in a select list.
func TestNotNullOrder(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			drop := func() { dropTables(t, db, "nno_beats", "nno_owners") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(ctx, db, []any{nnoBeat{}, nnoOwner{}}); err != nil {
				t.Fatal(err)
			}
			day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, time.UTC) }
			for id, d := range map[int64]int{1: 3, 2: 1, 3: 2} {
				seen := day(d)
				if err := orm.NewRepo[nnoBeat](db).Create(ctx, &nnoBeat{ID: id, Who: fmt.Sprint("u", id), At: nnoTime(day(d)), Seen: &seen}); err != nil {
					t.Fatal(err)
				}
			}
			at2, at4 := nnoTime(day(2)), nnoTime(day(4))
			for _, o := range []nnoOwner{{ID: 2, Who: "u2", At: &at2}, {ID: 3, Who: "u3"}, {ID: 4, Who: "u4", At: &at4}} {
				if err := orm.NewRepo[nnoOwner](db).Create(ctx, &o); err != nil {
					t.Fatal(err)
				}
			}
			type item struct{ ID *int64 }
			beats := func() *query.SelectBuilder[nnoBeat] { return query.Select[nnoBeat](db) }
			beatID, ownerID := query.RawExpr("nno_beats.id AS id"), query.RawExpr("nno_owners.id AS id")
			at, seen, who := query.Col[nnoTime]("at"), query.Col[*time.Time]("seen"), query.Col[string]("who")
			const on = "nno_owners.id = nno_beats.id"
			for name, c := range map[string]struct {
				q         func() *query.SelectBuilder[nnoBeat]
				id        query.Expr
				by        func(desc bool) query.OrderTerm
				ascending []int64
			}{
				"own table":        {beats, beatID, term(at), []int64{2, 3, 1}},
				"left join":        {func() *query.SelectBuilder[nnoBeat] { return beats().LeftJoin("nno_owners", on) }, beatID, term(at.Of("nno_owners")), []int64{1, 3, 2}},
				"left join, by it": {func() *query.SelectBuilder[nnoBeat] { return beats().LeftJoin("nno_owners", on) }, beatID, term(at.Of("nno_beats")), []int64{2, 3, 1}},
				"right join":       {func() *query.SelectBuilder[nnoBeat] { return beats().RightJoin("nno_owners", on) }, ownerID, term(at.Of("nno_beats")), []int64{4, 2, 3}},
				"right join, text": {func() *query.SelectBuilder[nnoBeat] { return beats().RightJoin("nno_owners", on) }, ownerID, term(who.Of("nno_beats")), []int64{4, 2, 3}},
				"raw join":         {func() *query.SelectBuilder[nnoBeat] { return beats().Join("right  outer join nno_owners ON " + on) }, ownerID, term(seen.Of("nno_beats")), []int64{4, 2, 3}},
			} {
				for _, desc := range []bool{false, true} {
					want := slices.Clone(c.ascending)
					if desc {
						slices.Reverse(want)
						if name == "left join" { // 1 and 3 are both NULL there
							want = []int64{2, 1, 3}
						}
					}
					rows, err := query.Into[nnoBeat, item](ctx, c.q().OrderBy(c.by(desc), query.RawOrderTerm("1")), c.id)
					var got []int64
					for _, r := range rows {
						got = append(got, *r.ID)
					}
					if err != nil || !slices.Equal(got, want) {
						t.Errorf("%s, descending %t: %v, %v; want %v", name, desc, got, err, want)
					}
				}
			}

			// An item of the select list hides the column of its name.
			type listed struct {
				ID int64
				At *nnoTime
			}
			rows, err := query.Into[nnoBeat, listed](ctx, beats().LeftJoin("nno_owners", on).OrderBy(query.Desc(at)), beatID, query.RawExpr("nno_owners.at AS at"))
			if err != nil || len(rows) != 3 || rows[0].ID != 2 {
				t.Errorf("by an item of the select list: %+v, %v; want 2 first, the only one with a time", rows, err)
			}
		})
	}
}

func term[V any](c query.Column[V]) func(desc bool) query.OrderTerm {
	return func(desc bool) query.OrderTerm {
		if desc {
			return query.Desc(c)
		}
		return query.Asc(c)
	}
}
