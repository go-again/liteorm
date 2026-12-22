package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/query"
)

type qjLeft struct{ ID int64 }

func (qjLeft) TableName() string { return "qj_left" }

type qjRight struct{ ID int64 }

func (qjRight) TableName() string { return "qj_right" }

// TestJoinSubKindsAllBackends joins a subquery with every JoinKind and counts
// the joined rows: left ids {1,2,3}, right ids {2,3,4}. FULL JOIN runs where
// the dialect has FeatFullJoin and is a build error elsewhere.
func TestJoinSubKindsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db,
				"DROP TABLE IF EXISTS qj_left",
				"DROP TABLE IF EXISTS qj_right",
				"CREATE TABLE qj_left (id INTEGER NOT NULL PRIMARY KEY)",
				"CREATE TABLE qj_right (id INTEGER NOT NULL PRIMARY KEY)",
				"INSERT INTO qj_left (id) VALUES (1), (2), (3)",
				"INSERT INTO qj_right (id) VALUES (2), (3), (4)",
			)
			t.Cleanup(func() {
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS qj_left")
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS qj_right")
			})
			right := func() query.Subquery {
				return query.Select[qjRight](b.db).Project("id").Filter(query.Col[int64]("id").Gt(0))
			}
			const on = "r.id = qj_left.id"
			for _, c := range []struct {
				kind query.JoinKind
				on   string
				want int64
			}{
				{query.InnerJoin, on, 2},
				{query.LeftJoin, on, 3},
				{query.RightJoin, on, 3},
				{query.FullJoin, on, 4},
				{query.CrossJoin, "", 9},
			} {
				n, err := query.Select[qjLeft](b.db).JoinSub(c.kind, "r", right(), c.on).Count(ctx)
				if c.kind == query.FullJoin && !b.db.Dialect().Features().Has(dialect.FeatFullJoin) {
					if err == nil {
						t.Errorf("%s: want a build error on a dialect without FeatFullJoin", c.kind)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", c.kind, err)
					continue
				}
				if n != c.want {
					t.Errorf("%s: %d rows, want %d", c.kind, n, c.want)
				}
			}

			n, err := query.Select[qjLeft](b.db).FullJoin("qj_right", "qj_right.id = qj_left.id").Count(ctx)
			if b.db.Dialect().Features().Has(dialect.FeatFullJoin) {
				if err != nil || n != 4 {
					t.Errorf("FullJoin of a table: %d rows, %v; want 4", n, err)
				}
			} else if err == nil {
				t.Error("FullJoin of a table: want a build error on a dialect without FeatFullJoin")
			}

			got, err := query.Select[qjLeft](b.db).JoinSub(query.InnerJoin, "r", right(), on).
				OrderBy(query.Asc(query.Col[int64]("id").Of("qj_left"))).All(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0].ID != 2 || got[1].ID != 3 {
				t.Errorf("inner join rows = %v, want ids [2 3]", got)
			}
		})
	}
}
