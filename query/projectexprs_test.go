package query

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

func TestProjectExprsSQL(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	email, age := Col[string]("email"), Col[int]("age")
	lower := RawExpr("lower(?)", email).As("name")
	for name, c := range map[string]struct {
		q    *SelectBuilder[tuser]
		want string
		args []any
	}{
		"columns and aliases": {
			q:    Select[tuser](pg).ProjectExprs(email.Expr(), age.Expr().As("years"), Name("id").As("a").As("b")),
			want: `SELECT "email", "age" AS "years", "id" AS "b" FROM "users"`,
		},
		"values number before the conditions": {
			q:    Select[tuser](pg).ProjectExprs(RawExpr("coalesce(?, ?)", email, "none").As("mail")).Filter(age.Gt(18)),
			want: `SELECT coalesce("email", $1) AS "mail" FROM "users" WHERE "age" > $2`,
			args: []any{"none", 18},
		},
		"a group has no alias": {
			q:    Select[tuser](pg).ProjectExprs(lower, CountDistinctAs(age, "ages")).GroupBy(lower),
			want: `SELECT lower("email") AS "name", COUNT(DISTINCT "age") AS "ages" FROM "users" GROUP BY lower("email")`,
		},
		"with raw items, in the order of the calls": {
			q:    Select[tuser](pg).Project("1 AS one").ProjectExprs(age.Expr()).Project("2 AS two"),
			want: `SELECT 1 AS one, "age", 2 AS two FROM "users"`,
		},
		"a column argument next to a join": {
			q:    Select[tuser](pg).InnerJoin("orders", "orders.user_id = users.id").ProjectExprs(lower, RawExpr("? + 1", Col[int64]("id").Of("orders").Unvalidated())),
			want: `SELECT lower("users"."email") AS "name", "orders"."id" + 1 FROM "users" INNER JOIN "orders" ON orders.user_id = users.id`,
		},
		"a list and an operator": {
			q:    Select[tuser](pg).ProjectExprs(RawExpr("age IN ? AND data ?? 'k'", []int{1, 2}).As("both")),
			want: `SELECT age IN ($1, $2) AND data ? 'k' AS "both" FROM "users"`,
			args: []any{1, 2},
		},
		"nothing": {
			q:    Select[tuser](pg).Project("1").ProjectExprs(),
			want: `SELECT 1 FROM "users"`,
		},
	} {
		q, args, err := c.q.buildSQL()
		if err != nil || q != c.want || !slices.EqualFunc(args, c.args, func(a, b any) bool { return a == b }) {
			t.Errorf("%s:\n got %s %v, %v\nwant %s %v", name, q, args, err, c.want, c.args)
		}
	}
	if got, _ := CountDistinctAs(age, "n").render(sqlgen.MSSQL); got != "COUNT_BIG(DISTINCT [age]) AS [n]" {
		t.Errorf("SQL Server: %s", got)
	}
}

// TestProjectExprsKeepsBuilder: a builder that others are made from doesn't change with them.
func TestProjectExprsKeepsBuilder(t *testing.T) {
	base := Select[tuser](mockSession{d: sqlgen.SQLite}).ProjectExprs(Name("id"))
	a, b := *base, *base
	a.ProjectExprs(Name("age"))
	b.ProjectExprs(Name("email"))
	for q, want := range map[*SelectBuilder[tuser]]string{base: `"id"`, &a: `"id", "age"`, &b: `"id", "email"`} {
		if got, _, err := q.buildSQL(); err != nil || got != "SELECT "+want+` FROM "users"` {
			t.Errorf("got %s, %v; want %s", got, err, want)
		}
	}
}

func TestExprErrors(t *testing.T) {
	ctx, sess := context.Background(), &fakeSession{d: sqlgen.SQLite}
	id := Col[int64]("id")
	bad := func(e Expr) *SelectBuilder[tuser] { return Select[tuser](sess).ProjectExprs(e) }
	for name, c := range map[string]struct {
		q    *SelectBuilder[tuser]
		want string
	}{
		"unknown column":                {bad(Name("nope")), `unknown column "nope"`},
		"unknown column of a raw one":   {bad(RawExpr("lower(?)", Col[string]("nope"))), `unknown column "nope"`},
		"in a condition":                {Select[tuser](sess).Filter(id.InSubquery(bad(Name("nope")))), `unknown column "nope"`},
		"in a derived table":            {FromSubquery[tuser](sess, "s", bad(Name("nope"))), `unknown column "nope"`},
		"too few values":                {bad(RawExpr("? + ?", 1)), `RawExpr("? + ?")`},
		"too many values":               {bad(RawExpr("? + 1", 1, 2)), `RawExpr("? + 1")`},
		"an empty alias":                {bad(id.Expr().As("")), "alias of an expression is empty"},
		"a value in GROUP BY":           {Select[tuser](sess).GroupBy(RawExpr("? + ?", id, 1)), "parameterized expression is not supported in GROUP BY"},
		"a proposed column":             {bad(RawExpr("? + 1", id.Proposed())), "Proposed row"},
		"a wrong partition of a window": {bad(RowNumber().Over(NewWindow().PartitionBy(RawExpr("?", 1, 2)), "n")), `RawExpr("?")`},
	} {
		if _, err := c.q.All(ctx); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if len(sess.queries) > 0 {
		t.Errorf("sent %q", sess.queries)
	}
}
