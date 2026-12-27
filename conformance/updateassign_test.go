package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type uaCountry struct {
	Code    string `orm:"code,pk,size:2"`
	Name    string `orm:"name,size:40"`
	AddedBy string `gorm:"column:added_by;size:20;<-:create"`
}

func (uaCountry) TableName() string { return "ua_countries" }

// TestUpdateAssignsOnlyWhatUpdatesWrite: the multi-row update refuses the key and a
// create-only column, and writes them when they are unvalidated.
func TestUpdateAssignsOnlyWhatUpdatesWrite(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "ua_countries")
			t.Cleanup(func() { dropTables(t, db, "ua_countries") })
			if err := orm.AutoMigrate[uaCountry](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[uaCountry](db)
			old := uaCountry{Code: "FX", Name: "France", AddedBy: "ada"}
			if err := repo.Insert(ctx, &old); err != nil {
				t.Fatal(err)
			}
			code, addedBy, name := query.Col[string]("code"), query.Col[string]("added_by"), query.Col[string]("name")
			update := func(as ...query.Assignment) error {
				_, err := query.Update[uaCountry](db).Set(as...).Filter(code.Eq("FX")).Exec(ctx)
				return err
			}
			for col, a := range map[string]query.Assignment{"code": code.To("FR"), "added_by": addedBy.ToRaw("'x'")} {
				if err := update(name.To("changed"), a); err == nil || !strings.Contains(err.Error(), `cannot assign column "`+col+`"`) {
					t.Errorf("%s: err = %v", col, err)
				}
			}
			if got, err := repo.Get(ctx, "FX"); err != nil || got != old {
				t.Errorf("after the refusals: %+v, %v; want %+v", got, err, old)
			}
			if err := update(code.Unvalidated().To("FR"), addedBy.Unvalidated().To("bob")); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, "FR"); err != nil || got != (uaCountry{"FR", "France", "bob"}) {
				t.Errorf("after the unvalidated update: %+v, %v", got, err)
			}
		})
	}
}

// TestUpdateFromSameColumns: next to another table with the same columns, the ones that an
// assignment reads are those of the table it writes.
func TestUpdateFromSameColumns(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatUpdateFrom) {
				t.Skip("no UPDATE … FROM")
			}
			dropTables(t, b.db, "sc_runners")
			t.Cleanup(func() { dropTables(t, b.db, "sc_runners") })
			if err := orm.AutoMigrate[scRunner](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[scRunner](b.db).InsertMany(ctx, []scRunner{{1, 10, 2, 5}, {2, 40, 1, 7}}); err != nil {
				t.Fatal(err)
			}
			rank, team := query.Col[int64]("rank"), query.Col[int64]("team")
			update := func() *query.UpdateBuilder[scRunner] {
				return query.Update[scRunner](b.db).Set(rank.Inc(1), team.ToRaw("? + ?", team, team.Of("n"))).
					From("(SELECT * FROM sc_runners) AS n").Where("n.id = sc_runners.next_id")
			}
			n, err := update().Exec(ctx)
			rows, readErr := query.Select[scRunner](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if want := []scRunner{{1, 11, 2, 12}, {2, 41, 1, 12}}; err != nil || readErr != nil || n != 2 || !slices.Equal(rows, want) {
				t.Errorf("%d rows, %v; %+v, %v; want %+v", n, err, rows, readErr, want)
			}
			rows, err = update().Returning(ctx)
			slices.SortFunc(rows, func(a, b scRunner) int { return int(a.ID - b.ID) })
			if want := []scRunner{{1, 12, 2, 24}, {2, 42, 1, 24}}; err != nil || !slices.Equal(rows, want) {
				t.Errorf("Returning: %+v, %v; want %+v", rows, err, want)
			}
		})
	}
}

// TestUpdateFromItself: an update that joins its own table under an alias writes the rows that
// match, and is refused on SQL Server, which would write those of the alias.
func TestUpdateFromItself(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatUpdateFrom) {
				t.Skip("no UPDATE … FROM")
			}
			dropTables(t, b.db, "sc_runners")
			t.Cleanup(func() { dropTables(t, b.db, "sc_runners") })
			if err := orm.AutoMigrate[scRunner](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[scRunner](b.db).InsertMany(ctx, []scRunner{{1, 10, 2, 5}, {2, 40, 1, 7}}); err != nil {
				t.Fatal(err)
			}
			team := query.Col[int64]("team")
			update := func(from string) (int64, error) {
				return query.Update[scRunner](b.db).Set(team.ToRaw("n.team + 1")).From(from).Where("n.id = ?", 1).Exec(ctx)
			}
			want := int64(2)
			if b.id == conformance.BackendMSSQL {
				want = 0
			}
			if n, err := update("sc_runners AS n"); (err != nil) != (want == 0) || n != want {
				t.Errorf("under an alias: %d rows, %v; want %d", n, err, want)
			}
			if n, err := update("(SELECT * FROM sc_runners) AS n"); err != nil || n != 2 {
				t.Errorf("in a subquery: %d rows, %v; want 2", n, err)
			}
			if b.id == conformance.BackendMSSQL {
				// Under its own name the table is the one to write.
				if n, err := update("sc_runners JOIN sc_runners AS n ON n.next_id = sc_runners.id"); err != nil || n != 1 {
					t.Errorf("joined: %d rows, %v; want 1", n, err)
				}
			}
		})
	}
}
