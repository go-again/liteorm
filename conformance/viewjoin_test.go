package conformance_test

import (
	"slices"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type vjTeam struct {
	ID        int64      `orm:"id,pk,noauto"`
	Name      string     `orm:"name,notnull"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`

	Players []vjPlayer `orm:"fk:team_id"`
}

func (vjTeam) TableName() string { return "vj_teams" }

type vjPlayer struct {
	ID        int64      `orm:"id,pk,noauto"`
	Name      string     `orm:"name,notnull"`
	TeamID    int64      `orm:"team_id,notnull"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (vjPlayer) TableName() string { return "vj_players" }

// TestViewWithJoin: every read of a Repo whose scope joins a table that has the model's key
// and soft-delete column too goes by the model's own.
func TestViewWithJoin(t *testing.T) {
	ctx := t.Context()
	gone := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { dropTables(t, b.db, "vj_players", "vj_teams") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(ctx, b.db, []any{vjTeam{}, vjPlayer{}}); err != nil {
				t.Fatal(err)
			}
			teams := []vjTeam{{ID: 1, Name: "a"}, {ID: 2, Name: "b", DeletedAt: &gone}}
			players := []vjPlayer{
				{ID: 1, Name: "p", TeamID: 2}, {ID: 2, Name: "p", TeamID: 1}, {ID: 3, Name: "p", TeamID: 1, DeletedAt: &gone},
				{ID: 4, Name: "q", TeamID: 2}, {ID: 5, Name: "p", TeamID: 9}, {ID: 6, Name: "p", TeamID: 2},
			}
			if err := query.NewRepo[vjTeam](b.db).InsertMany(ctx, teams); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[vjPlayer](b.db).InsertMany(ctx, players); err != nil {
				t.Fatal(err)
			}
			id, name := query.Col[int64]("id"), query.Col[string]("name").Of("vj_players")
			view := orm.NewRepo[vjPlayer](b.db).Scopes(func(q *query.SelectBuilder[vjPlayer]) *query.SelectBuilder[vjPlayer] {
				return q.InnerJoin("vj_teams", "vj_teams.id = vj_players.team_id").Filter(name.Eq("p"))
			})
			check := func(what string, got []vjPlayer, err error, want ...int64) {
				t.Helper()
				var ids []int64
				for _, p := range got {
					ids = append(ids, p.ID)
				}
				if err != nil || !slices.Equal(ids, want) {
					t.Errorf("%s: %v, %v; want %v", what, ids, err, want)
				}
			}
			ordered := view.OrderBy(query.Asc(id))
			got, err := ordered.Find(ctx)
			check("Find", got, err, 1, 2, 6)
			got, err = ordered.OnlyDeleted().Find(ctx)
			check("OnlyDeleted", got, err, 3)
			got, err = ordered.GetMany(ctx, 1, 3, 4, 5, 6)
			slices.SortFunc(got, func(a, b vjPlayer) int { return int(a.ID - b.ID) })
			check("GetMany", got, err, 1, 6)
			one, err := view.Get(ctx, 6)
			check("Get", []vjPlayer{one}, err, 6)
			if n, err := view.Count(ctx); err != nil || n != 3 {
				t.Errorf("Count: %d, %v; want 3", n, err)
			}
			got = nil
			err = view.FindInBatches(ctx, 1, func(batch []vjPlayer) error { got = append(got, batch...); return nil })
			check("FindInBatches", got, err, 1, 2, 6)

			own, err := orm.NewRepo[vjTeam](b.db).IncludeDeleted().Scopes(func(q *query.SelectBuilder[vjTeam]) *query.SelectBuilder[vjTeam] {
				return q.InnerJoin("vj_players", "vj_players.team_id = vj_teams.id AND vj_players.name = 'q'")
			}).Preload("Players").Find(ctx)
			if err != nil || len(own) != 1 || len(own[0].Players) != 3 {
				t.Errorf("Preload: %+v, %v; want team 2 with 3 players", own, err)
			}
		})
	}
}
