package conformance_test

import (
	"cmp"
	"fmt"
	"slices"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// scRunner and the one that comes next: the order of the ranks isn't that of the next ones'.
type scRunner struct {
	ID   int64 `orm:"id,pk,noauto"`
	Rank int64 `orm:"rank"`
	Next int64 `orm:"next_id"`
	Team int64
}

func (scRunner) TableName() string { return "sc_runners" }

type scPlace struct {
	ID    int64
	Rank  int64 `orm:"rank"`
	Place int64
}

func (scPlace) TableName() string { return "sc_places" }

// TestJoinWithItsOwnRows: a table joined with a subquery of itself is sorted, grouped and
// numbered by its own column, also when the subquery's column of that name is selected. MySQL
// goes by the selected one if it isn't given another name.
func TestJoinWithItsOwnRows(t *testing.T) {
	ctx := t.Context()
	rank, team := query.Col[int64]("rank"), query.Col[int64]("team")
	runners := []scRunner{{1, 10, 2, 1}, {2, 40, 3, 1}, {3, 20, 4, 2}, {4, 30, 1, 2}, {5, 50, 2, 1}}
	byRank := slices.SortedFunc(slices.Values(runners), func(a, b scRunner) int { return cmp.Compare(a.Rank, b.Rank) })
	nextRanks := func(n int) (out []int64) { // of the n first by rank
		for _, r := range byRank[:n] {
			out = append(out, runners[r.Next-1].Rank)
		}
		return out
	}
	mine, theirRank := rank.Of("sc_runners"), rank.Of("other").Unvalidated()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP VIEW IF EXISTS sc_runners_view")
			dropTables(t, b.db, "sc_runners", "sc_places")
			t.Cleanup(func() { dropTables(t, b.db, "sc_runners", "sc_places") })
			if err := orm.AutoMigrate[scRunner](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[scPlace](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[scRunner](b.db).InsertMany(ctx, runners); err != nil {
				t.Fatal(err)
			}
			execAll(t, b.db, "CREATE VIEW sc_runners_view AS SELECT * FROM sc_runners")
			t.Cleanup(func() { execAll(t, b.db, "DROP VIEW sc_runners_view") })
			all := func() *query.SelectBuilder[scRunner] { return query.Select[scRunner](b.db) }
			const on = "other.id = sc_runners.next_id"
			joined := func() *query.SelectBuilder[scRunner] { return all().JoinSubquery(query.InnerJoin, "other", all(), on) }
			first := func() *query.SelectBuilder[scRunner] { return joined().OrderBy(query.Asc(mine)).Limit(3) }
			check := func(what string, got any, err error, want any) {
				t.Helper()
				if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s: %v, %v; want %v", what, got, err, want)
				}
			}

			ranks, err := query.Pluck(ctx, first(), theirRank)
			check("Pluck", ranks, err, nextRanks(3))
			ranks, err = query.PluckRaw[scRunner, int64](ctx, first(), "other.rank")
			check("PluckRaw", ranks, err, nextRanks(3))
			ranks, err = query.PluckRaw[scRunner, int64](ctx, first(), "/* theirs */ (other.rank)")
			check("PluckRaw, with a comment and parentheses", ranks, err, nextRanks(3))
			ranks, err = query.Pluck(ctx, all().WithCTE("other", all()).InnerJoin("other", on).OrderBy(query.Asc(mine)).Limit(3), theirRank)
			check("Pluck, a common table expression", ranks, err, nextRanks(3))

			// Without Of a column is the runners' own, also where the other one is selected.
			ranks, err = query.Pluck(ctx, joined().OrderBy(query.Asc(rank)).Limit(3), theirRank)
			check("Pluck, by a column without a table", ranks, err, nextRanks(3))
			ranks, err = query.Pluck(ctx, all().JoinAs(query.InnerJoin, "other", "sc_runners", on).OrderBy(query.Asc(rank)).Limit(3), theirRank)
			check("Pluck, by a column without a table, of a joined table", ranks, err, nextRanks(3))
			none, err := query.Pluck(ctx, all().Distinct().InnerJoin("sc_places", "1 = 0").OrderBy(query.Asc(rank)), rank.Of("sc_runners"))
			check("Pluck, distinct", none, err, []int64{})
			raw, err := joined().Distinct().Project("sc_runners.id", "sc_runners.rank").OrderBy(query.Desc(rank)).All(ctx)
			if err != nil || len(raw) != 5 || raw[0].Rank != 50 {
				t.Errorf("All, distinct: %v, %v; want the rank 50 first", raw, err)
			}
			type ranked struct{ Team, Rank int64 }
			most, err := query.Into[scRunner, ranked](ctx, joined().GroupBy(team.Expr()).OrderBy(query.Desc(rank)), team.Of("sc_runners").Expr(), query.MinAs(theirRank, "rank"))
			check("Into, by the name of an aggregate", most, err, []ranked{{1, 20}, {2, 10}})
			if b.db.Dialect().Features().Has(dialect.FeatDistinctOn) {
				ranks, err = query.Pluck(ctx, joined().DistinctOn(team.Expr()).OrderBy(query.Asc(team), query.Asc(rank)), theirRank)
				check("Pluck, distinct on", ranks, err, []int64{40, 30})
			}

			// A view of the table, with an alias, without one, and first.
			ranks, err = query.Pluck(ctx, all().JoinAs(query.InnerJoin, "other", "sc_runners_view", on).OrderBy(query.Asc(mine)).Limit(3), theirRank)
			check("Pluck, a view with an alias", ranks, err, nextRanks(3))
			theirs := rank.Of("sc_runners_view").Unvalidated()
			ranks, err = query.Pluck(ctx, all().InnerJoin("sc_runners_view", "sc_runners_view.id = sc_runners.next_id").OrderBy(query.Asc(mine)).Limit(3), theirs)
			check("Pluck, a view", ranks, err, nextRanks(3))
			viewed, err := all().From("sc_runners_view").InnerJoin("sc_runners", "sc_runners_view.id = sc_runners.next_id").OrderBy(query.Asc(mine)).Limit(3).All(ctx)
			var viewedRanks []int64
			for _, r := range viewed {
				viewedRanks = append(viewedRanks, r.Rank)
			}
			check("All of a view", viewedRanks, err, nextRanks(3))

			type pair struct{ ID, Rank int64 }
			var pairs []pair
			for _, r := range byRank[:3] {
				pairs = append(pairs, pair{r.ID, runners[r.Next-1].Rank})
			}
			got, err := query.Into[scRunner, pair](ctx, first(), theirRank.Expr(), query.Col[int64]("id").Of("sc_runners").Expr())
			check("Into", got, err, pairs)
			named, err := query.Into[scRunner, pair](ctx, joined().OrderBy(query.Asc(mine), query.Asc(rank)).Limit(3),
				query.Col[int64]("id").Of("sc_runners").Expr(), query.RawExpr("other.next_id AS rank"))
			var nexts []pair
			for _, r := range byRank[:3] {
				nexts = append(nexts, pair{r.ID, runners[r.Next-1].Next})
			}
			check("Into, by the own column and by an item of its name", named, err, nexts)
			var projected []pair
			for r, err := range first().Project("sc_runners.id", "other.rank").Iter(ctx) {
				if err != nil {
					t.Fatal(err)
				}
				projected = append(projected, pair{r.ID, r.Rank})
			}
			check("Iter with Project", projected, nil, pairs)
			some, err := first().Project("sc_runners.id", "other.rank").All(ctx)
			projected = nil
			for _, r := range some {
				projected = append(projected, pair{r.ID, r.Rank})
			}
			check("All with Project", projected, err, pairs)

			// A star is several columns, before the one that gets the alias.
			next, err := first().Project("sc_runners.team", "sc_runners.*", "other.rank AS next_id").
				OrderBy(query.Asc(query.Col[int64]("next_id").Of("sc_runners"))).All(ctx)
			var starred []pair
			for _, r := range next {
				starred = append(starred, pair{r.ID, r.Rank})
			}
			var own []pair
			for _, r := range byRank[:3] {
				own = append(own, pair{r.ID, r.Rank})
			}
			check("All with a star", starred, err, own)

			var others []int64
			for _, r := range byRank[:3] {
				others = append(others, r.Next)
			}
			out, err := query.FromSubquery[scRunner](b.db, "other", all()).InnerJoin("sc_runners", on).
				OrderBy(query.Asc(mine)).Limit(3).All(ctx)
			var ids []int64
			for _, r := range out {
				ids = append(ids, r.ID)
			}
			check("a table joined to the subquery", ids, err, others)

			// By the teams of a runner and of the next one.
			type group struct{ Team, N int64 }
			count := map[[2]int64]int64{}
			for _, r := range runners {
				count[[2]int64{r.Team, runners[r.Next-1].Team}]++
			}
			var groups []group
			for k, n := range count {
				groups = append(groups, group{k[1], n})
			}
			order := func(a, b group) int { return cmp.Or(cmp.Compare(a.Team, b.Team), cmp.Compare(a.N, b.N)) }
			slices.SortFunc(groups, order)
			theirTeam := team.Of("other").Unvalidated()
			byTeams, err := query.Into[scRunner, group](ctx, joined().GroupBy(team.Of("sc_runners").Expr(), theirTeam.Expr()), theirTeam.Expr(), query.CountAs(rank.Of("sc_runners"), "n"))
			slices.SortFunc(byTeams, order)
			check("groups", byTeams, err, groups)

			type numbered struct{ Rank, N int64 }
			var places []numbered
			for i, r := range nextRanks(len(runners)) {
				places = append(places, numbered{r, int64(i + 1)})
			}
			over, err := query.Into[scRunner, numbered](ctx, joined(), theirRank.Expr(), query.RawExpr("ROW_NUMBER() OVER (ORDER BY sc_runners.rank) AS n"))
			slices.SortFunc(over, func(a, b numbered) int { return cmp.Compare(a.N, b.N) })
			check("a window", over, err, places)

			best, err := query.Into[scRunner, struct{ Best int64 }](ctx, all().OrderBy(query.Asc(query.Col[int64]("id"))).Limit(1),
				query.SubqueryAs(joined().Project("other.rank").OrderBy(query.Asc(mine)).Limit(1), "best"))
			check("a scalar subquery", best, err, []struct{ Best int64 }{{nextRanks(1)[0]}})

			if _, err := query.InsertFrom[scPlace](b.db, first()).Set(rank.ToRaw("?", theirRank), query.Col[int64]("place").To(1)).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			ranks, err = query.Pluck(ctx, query.Select[scPlace](b.db).OrderBy(query.Asc(rank)), rank)
			want := nextRanks(3)
			slices.Sort(want)
			check("InsertFrom", ranks, err, want)
		})
	}
}
