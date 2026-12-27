package conformance_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type peScore struct {
	ID     int64
	User   string `orm:"user_name,size:20"`
	Game   string `orm:"game,size:20"`
	Points int64
	GameID int64
}

func (peScore) TableName() string { return "pe_scores" }

type peGame struct {
	ID   int64
	Game string `orm:"game,size:20"`
}

func (peGame) TableName() string { return "pe_games" }

// pePlaced is a row of the queries below.
type pePlaced struct {
	User  string `orm:"user_name"`
	Game  string
	Place int64
	Total int64
}

// peGroup and pePlayer are rows of fewer columns.
type peGroup struct {
	User  string `orm:"user_name"`
	Place int64
	Total int64
}

type pePlayer struct {
	User string `orm:"user_name"`
	Game string
}

// TestProjectExprs: a select list of typed expressions works wherever a query is read by
// another one, with bound values in the select list numbered before those that follow.
func TestProjectExprs(t *testing.T) {
	ctx := context.Background()
	id, user, game, points := query.Col[int64]("id"), query.Col[string]("user_name"), query.Col[string]("game"), query.Col[int64]("points")
	place, total := query.Col[int64]("place"), query.Col[int64]("total")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "pe_scores", "pe_games")
			t.Cleanup(func() { dropTables(t, b.db, "pe_scores", "pe_games") })
			if err := orm.AutoMigrate[peScore](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[peGame](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			games := []*peGame{{Game: "chess"}, {Game: "go"}}
			for _, g := range games { // one by one: a batch doesn't return its keys on MySQL
				if err := orm.NewRepo[peGame](b.db).Create(ctx, g); err != nil {
					t.Fatal(err)
				}
			}
			chess, goGame := games[0].ID, games[1].ID
			if err := orm.NewRepo[peScore](b.db).CreateMany(ctx, []*peScore{
				{User: "ann", Game: "chess", Points: 10, GameID: chess},
				{User: "bob", Game: "chess", Points: 30, GameID: chess},
				{User: "cid", Game: "chess", Points: 20, GameID: chess},
				{User: "ann", Game: "go", Points: 7, GameID: goGame},
				{User: "ANN", Game: "go", Points: 5, GameID: goGame},
			}, 0); err != nil {
				t.Fatal(err)
			}
			scores := func() *query.SelectBuilder[peScore] { return query.Select[peScore](b.db) }
			same := func(t *testing.T, got, want any, err error) {
				t.Helper()
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("got %+v, %v; want %+v", got, err, want)
				}
			}
			ranked := func() *query.SelectBuilder[peScore] {
				return scores().Filter(points.Gt(5)).ProjectExprs(user.Expr(), game.Expr(),
					query.RowNumber().Over(query.NewWindow().PartitionBy(game.Expr()).OrderBy(query.Desc(points)), "place"),
					query.RawExpr("? * ?", points, 2).As("total"))
			}
			top := []pePlaced{{"bob", "chess", 1, 60}, {"cid", "chess", 2, 40}, {"ann", "go", 1, 14}}

			t.Run("a derived table", func(t *testing.T) {
				got, err := query.FromSubquery[pePlaced](b.db, "r", ranked()).Filter(place.Le(2)).
					OrderBy(query.Asc(query.Col[string]("game")), query.Asc(place)).All(ctx)
				same(t, got, top, err)
			})
			t.Run("a common table expression", func(t *testing.T) {
				got, err := query.Select[pePlaced](b.db).WithCTE("r", ranked()).From("r").Filter(place.Le(2)).
					OrderBy(query.Asc(query.Col[string]("game")), query.Asc(place)).All(ctx)
				same(t, got, top, err)
			})
			t.Run("groups by an expression", func(t *testing.T) {
				name := query.RawExpr("lower(?)", user).As("user_name")
				sub := scores().ProjectExprs(name, query.SumAs(points, "total"), query.CountDistinctAs(game, "place")).GroupBy(name)
				got, err := query.FromSubquery[peGroup](b.db, "g", sub).OrderBy(query.Desc(total)).All(ctx)
				same(t, got, []peGroup{{User: "bob", Total: 30, Place: 1}, {User: "ann", Total: 22, Place: 2}, {User: "cid", Total: 20, Place: 1}}, err)
				n, err := sub.Count(ctx)
				same(t, n, int64(3), err)
				found, err := sub.Having("SUM(points) > ?", 29).Exists(ctx)
				same(t, found, true, err)
			})
			t.Run("a condition", func(t *testing.T) {
				winners := scores().ProjectExprs(query.MaxAs(points, "best")).GroupBy(game.Expr())
				got, err := query.Pluck(ctx, scores().Filter(points.InSubquery(winners)).OrderBy(query.Asc(id)), user)
				same(t, got, []string{"bob", "ann"}, err)
			})
			t.Run("next to a join", func(t *testing.T) {
				joined := scores().InnerJoin("pe_games", "pe_games.id = pe_scores.game_id").
					ProjectExprs(user.Expr(), query.RawExpr("upper(?)", game).As("game"), id.Of("pe_games").Expr().As("place"), id.Of("pe_scores").Expr().As("total"))
				got, err := query.FromSubquery[pePlaced](b.db, "j", joined).Filter(place.Eq(goGame)).OrderBy(query.Asc(total)).All(ctx)
				if err != nil || len(got) != 2 || got[0].User != "ann" || got[0].Game != "GO" {
					t.Errorf("got %+v, %v", got, err)
				}
				// Two columns with one name, and a DISTINCT, which counts them in a derived table.
				n, err := scores().InnerJoin("pe_games", "pe_games.id = pe_scores.game_id").
					ProjectExprs(id.Of("pe_games").Expr(), id.Of("pe_scores").Expr()).Distinct().Count(ctx)
				same(t, n, int64(5), err)
			})
			t.Run("a union", func(t *testing.T) {
				arm := func(g string) *query.SelectBuilder[peScore] {
					return scores().Filter(game.Eq(g)).ProjectExprs(user.Expr(), query.RawExpr("CAST(? AS CHAR(5))", g).As("game"))
				}
				all := arm("chess").UnionAll(arm("go"))
				n, err := all.Count(ctx)
				same(t, n, int64(5), err)
				got, err := query.FromSubquery[pePlayer](b.db, "u", all).Filter(user.Eq("bob")).All(ctx)
				if err != nil || len(got) != 1 || strings.TrimSpace(got[0].Game) != "chess" {
					t.Errorf("got %+v, %v", got, err)
				}
			})
			t.Run("terminals", func(t *testing.T) {
				q := scores().Project("user_name").ProjectExprs(query.RawExpr("? + ?", points, 1).As("points")).Project("game").OrderBy(query.Asc(id))
				got, err := q.First(ctx)
				same(t, got, peScore{User: "ann", Game: "chess", Points: 11}, err)
				n, err := q.Count(ctx)
				same(t, n, int64(5), err)
				sum, err := query.Sum(ctx, q, points)
				same(t, sum, int64(72), err)
				found, err := q.Exists(ctx)
				same(t, found, true, err)
				names, err := query.Pluck(ctx, q.Filter(points.Lt(8)), user)
				same(t, names, []string{"ann", "ANN"}, err)
			})
			t.Run("an insert", func(t *testing.T) {
				q := scores().Filter(points.Eq(30)).ProjectExprs(query.RawExpr("?", 1).As("points"))
				n, err := query.InsertFrom[peGame](b.db, q).Set(game.ToRaw("?", user)).Exec(ctx)
				same(t, n, int64(1), err)
				found, err := query.Select[peGame](b.db).Filter(game.Eq("bob")).Exists(ctx)
				same(t, found, true, err)
			})
			t.Run("a window over an expression with a value", func(t *testing.T) {
				w := query.NewWindow().PartitionBy(query.RawExpr("CASE WHEN ? > ? THEN 1 ELSE 0 END", points, 9)).OrderBy(query.Asc(points))
				got, err := query.Into[peScore, pePlaced](ctx, scores().Filter(points.Ne(20)).OrderBy(query.Asc(points)), user.Expr(), query.RowNumber().Over(w, "place"))
				same(t, got, []pePlaced{{User: "ANN", Place: 1}, {User: "ann", Place: 2}, {User: "ann", Place: 1}, {User: "bob", Place: 2}}, err)
			})
		})
	}
}
