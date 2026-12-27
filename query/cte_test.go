package query

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestCTERenders(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	sub := Select[tuser](pg).Filter(Col[string]("email").Eq("a@b.c")) // CTE body, binds first
	q, args, err := Select[tuser](pg).
		WithCTE("active", sub).
		From("active").
		Filter(Col[int]("age").Gt(18)).
		buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(q, `WITH "active" AS (SELECT `) {
		t.Errorf("missing WITH prefix: %q", q)
	}
	// The CTE body's bind numbers before the outer query's (global numbering).
	if !strings.Contains(q, `"email" = $1`) || !strings.Contains(q, `"age" > $2`) {
		t.Errorf("placeholder ordering across CTE/main wrong: %q", q)
	}
	// The main query selects from the CTE, columns re-qualified to it.
	if !strings.Contains(q, `) SELECT "active"."id"`) || !strings.HasSuffix(q, `FROM "active" WHERE "age" > $2`) {
		t.Errorf("main FROM the CTE wrong: %q", q)
	}
	if len(args) != 2 || args[0] != "a@b.c" || args[1] != 18 {
		t.Errorf("args = %v, want [a@b.c 18]", args)
	}
}

// TestRecursiveCTERenders: the RECURSIVE keyword is spelled only where the
// dialect takes it; T-SQL recursive CTEs have none.
func TestRecursiveCTERenders(t *testing.T) {
	cases := []struct {
		d      dialect.Dialect
		prefix string
	}{
		{sqlgen.SQLite, `WITH RECURSIVE "tree" AS (SELECT `},
		{sqlgen.Postgres, `WITH RECURSIVE "tree" AS (SELECT `},
		{sqlgen.MySQL, "WITH RECURSIVE `tree` AS (SELECT "},
		{sqlgen.MSSQL, `WITH [tree] AS (SELECT `},
	}
	for _, c := range cases {
		sess := mockSession{d: c.d}
		anchor := Select[tuser](sess).Where("age IS NULL")
		recur := Select[tuser](sess).Join("JOIN tree ON tree.id = users.age")
		q, _, err := Select[tuser](sess).
			WithRecursiveCTE("tree", anchor.UnionAll(recur)).
			From("tree").
			buildSQL()
		if err != nil {
			t.Fatalf("%s: %v", c.d.Name(), err)
		}
		if !strings.HasPrefix(q, c.prefix) || !strings.Contains(q, " UNION ALL SELECT ") {
			t.Errorf("%s recursive CTE: %q, want prefix %q", c.d.Name(), q, c.prefix)
		}
	}
}

func TestCTEAllDialectsQuote(t *testing.T) {
	cases := []struct {
		d      dialect.Dialect
		prefix string
	}{
		{sqlgen.SQLite, `WITH "t" AS (`},
		{sqlgen.Postgres, `WITH "t" AS (`},
		{sqlgen.MySQL, "WITH `t` AS ("},
		{sqlgen.MSSQL, `WITH [t] AS (`},
	}
	for _, c := range cases {
		sess := mockSession{d: c.d}
		q, _, err := Select[tuser](sess).WithCTE("t", Select[tuser](sess)).From("t").buildSQL()
		if err != nil {
			t.Fatalf("%s: %v", c.d.Name(), err)
		}
		if !strings.HasPrefix(q, c.prefix) {
			t.Errorf("%s: %q missing %q", c.d.Name(), q, c.prefix)
		}
	}
}

func TestFromSubqueryRenders(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	sub := Select[tuser](pg).Filter(Col[int]("age").Gt(18))
	q, args, err := FromSubquery[tuser](pg, "d", sub).Filter(Col[string]("name").Eq("x")).buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, `FROM (SELECT `) || !strings.Contains(q, `) AS "d"`) {
		t.Errorf("derived table FROM wrong: %q", q)
	}
	if !strings.HasPrefix(q, `SELECT "d"."id"`) {
		t.Errorf("columns not qualified to alias: %q", q)
	}
	if len(args) != 2 || args[0] != 18 || args[1] != "x" {
		t.Errorf("args = %v, want [18 x]", args)
	}
}

func TestJoinSubRenders(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	sub := Select[tuser](sess).Project("id").Filter(Col[int]("age").Gt(18))
	q, args, err := Select[tuser](sess).
		JoinSubquery(InnerJoin, "j", sub, "j.id = users.id").
		Where("users.name = ?", "x").
		buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	// Project is the raw select-list escape hatch, so "id" renders verbatim.
	if !strings.Contains(q, `INNER JOIN (SELECT id FROM "users" WHERE "age" > ?) AS "j" ON j.id = users.id`) {
		t.Errorf("join-subquery wrong: %q", q)
	}
	if len(args) != 2 || args[0] != 18 || args[1] != "x" {
		t.Errorf("args = %v, want [18 x]", args)
	}
}

func TestJoinLateralGated(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	sub := Select[tuser](pg).Project("id").Where("orders.uid = users.id")
	q, _, err := Select[tuser](pg).JoinLateral(LeftJoin, "j", sub, "true").buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, `LEFT JOIN LATERAL (SELECT id`) {
		t.Errorf("lateral join: %q", q)
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
		s := mockSession{d: d}
		ls := Select[tuser](s).Project("id")
		if _, _, err := Select[tuser](s).JoinLateral(LeftJoin, "j", ls, "true").buildSQL(); err == nil {
			t.Errorf("%s: LATERAL should error", d.Name())
		}
	}
}

// TestJoinSubKinds: every JoinKind renders its keyword; a cross join takes no
// ON condition; FULL JOIN is gated by FeatFullJoin; a kind outside the set, an
// ON condition on a cross join and a missing one on any other kind are build
// errors rather than SQL.
func TestJoinSubKinds(t *testing.T) {
	sess := mockSession{d: sqlgen.Postgres}
	sub := func(s mockSession) Subquery { return Select[tuser](s).Project("id") }
	for _, c := range []struct {
		kind JoinKind
		on   string
		want string
	}{
		{InnerJoin, "j.id = users.id", `INNER JOIN (SELECT id FROM "users") AS "j" ON j.id = users.id`},
		{LeftJoin, "j.id = users.id", `LEFT JOIN (SELECT id FROM "users") AS "j" ON j.id = users.id`},
		{RightJoin, "j.id = users.id", `RIGHT JOIN (SELECT id FROM "users") AS "j" ON j.id = users.id`},
		{FullJoin, "j.id = users.id", `FULL JOIN (SELECT id FROM "users") AS "j" ON j.id = users.id`},
		{CrossJoin, "", `CROSS JOIN (SELECT id FROM "users") AS "j"`},
	} {
		q, _, err := Select[tuser](sess).JoinSubquery(c.kind, "j", sub(sess), c.on).buildSQL()
		if err != nil {
			t.Errorf("%s: %v", c.kind, err)
			continue
		}
		if !strings.HasSuffix(q, c.want) {
			t.Errorf("%s: got %q, want suffix %q", c.kind, q, c.want)
		}
	}
	q, _, err := Select[tuser](sess).JoinLateral(CrossJoin, "j", sub(sess), "").buildSQL()
	if err != nil || !strings.HasSuffix(q, `CROSS JOIN LATERAL (SELECT id FROM "users") AS "j"`) {
		t.Errorf("cross lateral: %q, %v", q, err)
	}

	for _, c := range []struct {
		name string
		kind JoinKind
		on   string
	}{
		{"unknown kind", JoinKind("NATURAL JOIN"), "true"},
		{"empty kind", "", "true"},
		{"cross join with ON", CrossJoin, "j.id = users.id"},
		{"inner join without ON", InnerJoin, ""},
	} {
		if q, _, err := Select[tuser](sess).JoinSubquery(c.kind, "j", sub(sess), c.on).buildSQL(); err == nil {
			t.Errorf("%s: rendered %q, want an error", c.name, q)
		}
		if q, _, err := Select[tuser](sess).JoinLateral(c.kind, "j", sub(sess), c.on).buildSQL(); err == nil {
			t.Errorf("%s (lateral): rendered %q, want an error", c.name, q)
		}
	}

	my := mockSession{d: sqlgen.MySQL}
	if q, _, err := Select[tuser](my).JoinSubquery(FullJoin, "j", sub(my), "true").buildSQL(); err == nil {
		t.Errorf("FULL JOIN on MySQL rendered %q, want an error", q)
	}
}

// TestTableJoinKinds: the table join methods render each kind, and reject a join
// without the ON condition its kind needs or the dialect feature it needs.
func TestTableJoinKinds(t *testing.T) {
	const on = "orders.user_id = users.id AND orders.total > ?"
	join := func(d dialect.Dialect, kind JoinKind, on string, args ...any) (string, []any, error) {
		b := Select[tuser](mockSession{d: d})
		switch kind {
		case InnerJoin:
			b.InnerJoin("orders", on, args...)
		case LeftJoin:
			b.LeftJoin("orders", on, args...)
		case RightJoin:
			b.RightJoin("orders", on, args...)
		case FullJoin:
			b.FullJoin("orders", on, args...)
		case CrossJoin:
			b.CrossJoin("orders")
		}
		return b.buildSQL()
	}
	for _, kind := range []JoinKind{InnerJoin, LeftJoin, RightJoin, FullJoin} {
		q, args, err := join(sqlgen.Postgres, kind, on, 5)
		want := string(kind) + ` "orders" ON orders.user_id = users.id AND orders.total > $1`
		if err != nil || !strings.HasSuffix(q, want) || len(args) != 1 {
			t.Errorf("%s: got %q %v, %v; want suffix %q", kind, q, args, err, want)
		}
		if q, _, err := join(sqlgen.Postgres, kind, ""); err == nil {
			t.Errorf("%s without ON rendered %q, want an error", kind, q)
		}
	}
	if q, _, err := join(sqlgen.Postgres, CrossJoin, ""); err != nil || !strings.HasSuffix(q, `CROSS JOIN "orders"`) {
		t.Errorf("cross join: %q, %v", q, err)
	}
	if q, _, err := join(sqlgen.MySQL, FullJoin, on, 5); err == nil {
		t.Errorf("FULL JOIN on MySQL rendered %q, want an error", q)
	}
}

// TestJoinAs: a joined table takes an alias, quoted by the dialect like the table, with every
// JoinKind and under the rules of the other joins.
func TestJoinAs(t *testing.T) {
	sel := func(d dialect.Dialect) *SelectBuilder[tuser] { return Select[tuser](mockSession{d: d}).Project("1") }
	const on = "m.id = users.boss_id AND m.age > ?"
	for _, c := range []struct {
		b    *SelectBuilder[tuser]
		want string
	}{
		{sel(sqlgen.Postgres).JoinAs(InnerJoin, "m", "users", on, 5), `SELECT 1 FROM "users" INNER JOIN "users" AS "m" ON m.id = users.boss_id AND m.age > $1`},
		{sel(sqlgen.SQLite).JoinAs(LeftJoin, "m", "users", on, 5), `SELECT 1 FROM "users" LEFT JOIN "users" AS "m" ON m.id = users.boss_id AND m.age > ?`},
		{sel(sqlgen.MySQL).JoinAs(RightJoin, "m", "users", on, 5), "SELECT 1 FROM `users` RIGHT JOIN `users` AS `m` ON m.id = users.boss_id AND m.age > ?"},
		{sel(sqlgen.MSSQL).JoinAs(FullJoin, "m", "users", on, 5), "SELECT 1 FROM [users] FULL JOIN [users] AS [m] ON m.id = users.boss_id AND m.age > @p1"},
	} {
		if q, args, err := c.b.buildSQL(); err != nil || q != c.want || len(args) != 1 || args[0] != 5 {
			t.Errorf("got  %s %v, %v\nwant %s", q, args, err, c.want)
		}
	}
	q, _, err := sel(sqlgen.Postgres).JoinAs(CrossJoin, "m", "users", "").Filter(Col[int]("age").Of("m").Gt(1)).buildSQL()
	if want := `SELECT 1 FROM "users" CROSS JOIN "users" AS "m" WHERE "m"."age" > $1`; err != nil || q != want {
		t.Errorf("got  %s, %v\nwant %s", q, err, want)
	}
	for name, b := range map[string]*SelectBuilder[tuser]{
		"no alias":           sel(sqlgen.Postgres).JoinAs(InnerJoin, "", "users", "true"),
		"no table":           sel(sqlgen.Postgres).JoinAs(InnerJoin, "m", "", "true"),
		"no ON":              sel(sqlgen.Postgres).JoinAs(LeftJoin, "m", "users", ""),
		"cross join with ON": sel(sqlgen.Postgres).JoinAs(CrossJoin, "m", "users", "true"),
		"unknown kind":       sel(sqlgen.Postgres).JoinAs("NATURAL JOIN", "m", "users", "true"),
		"full on MySQL":      sel(sqlgen.MySQL).JoinAs(FullJoin, "m", "users", "true"),
		"lock hint":          sel(sqlgen.MSSQL).JoinAs(InnerJoin, "m", "users", "true").ForUpdate(),
	} {
		if q, _, err := b.buildSQL(); err == nil {
			t.Errorf("%s: rendered %q, want an error", name, q)
		}
	}
}

// TestClauseColumnNextToJoin: next to a join a typed column of an ORDER BY, GROUP BY or DISTINCT
// ON is the one of the query's own source, but for a name that the select list gives.
func TestClauseColumnNextToJoin(t *testing.T) {
	age, name := Col[int]("age"), Col[string]("name")
	sel := func() *SelectBuilder[tuser] { return Select[tuser](mockSession{d: sqlgen.SQLite}) }
	joined := func(items ...string) *SelectBuilder[tuser] {
		return sel().Project(items...).InnerJoin("pets", "pets.owner = users.id")
	}
	for what, c := range map[string]struct {
		b    *SelectBuilder[tuser]
		want string // from the first ORDER BY or GROUP BY on
	}{
		"no join":               {sel().OrderBy(Asc(age)), `ORDER BY "age" ASC`},
		"order":                 {joined("pets.age").OrderBy(Asc(age), Desc(name)), `ORDER BY "users"."age" ASC, "users"."name" DESC`},
		"order of another":      {joined("pets.age").OrderBy(Asc(age.Of("pets"))), `ORDER BY "pets"."age" ASC`},
		"unvalidated":           {joined("COUNT(*) AS n").OrderBy(Asc(Col[int]("n").Unvalidated())), `ORDER BY "n" ASC`},
		"a name given":          {joined("users.name", "MAX(pets.age) AS age").OrderBy(Desc(age), Asc(name)), `ORDER BY "age" DESC, "users"."name" ASC`},
		"a name in a list":      {joined(`MAX(pets.age) AS "Age", users.name`).OrderBy(Desc(age)), `ORDER BY "age" DESC`},
		"a name without AS":     {joined("MAX(pets.age) age").OrderBy(Desc(age)), `ORDER BY "age" DESC`},
		"group":                 {joined("COUNT(*)").GroupBy(age.Expr(), Name("name")), `GROUP BY "users"."age", "users"."name"`},
		"group, a name given":   {joined("LOWER(pets.name) AS name").GroupBy(Name("name"), RawExpr("age")), `GROUP BY "name", age`},
		"another table":         {joined("pets.age").From("archive").OrderBy(Asc(age)), `ORDER BY "archive"."age" ASC`},
		"a set operation":       {joined("age").GroupBy(age.Expr()).Union(sel().Project("age")).OrderBy(Asc(age)), `GROUP BY "users"."age" UNION SELECT age FROM "users" ORDER BY "age" ASC`},
		"a derived table":       {FromSubquery[tuser](mockSession{d: sqlgen.SQLite}, "u", sel()).InnerJoin("pets", "true").OrderBy(Asc(age)), `ORDER BY "u"."age" ASC`},
		"its subquery, no join": {joined("1").Filter(Col[int64]("id").InSubquery(sel().Project("id").GroupBy(age.Expr()))), `GROUP BY "age")`},
	} {
		q, _, err := c.b.buildSQL()
		at := strings.Index(q, "ORDER BY")
		if g := strings.Index(q, "GROUP BY"); g >= 0 {
			at = g
		}
		if err != nil || at < 0 || q[at:] != c.want {
			t.Errorf("%s: %s, %v; want %s", what, q, err, c.want)
		}
	}
	pg := Select[tuser](mockSession{d: sqlgen.Postgres}).Project("pets.age").InnerJoin("pets", "true").DistinctOn(age.Expr()).OrderBy(Asc(age))
	if q, _, err := pg.buildSQL(); err != nil || !strings.HasPrefix(q, `SELECT DISTINCT ON ("users"."age") pets.age`) {
		t.Errorf("DISTINCT ON: %s, %v", q, err)
	}
}

// TestNestedCTESQL: the CTEs of a derived table and of another CTE go to the beginning of the
// statement, before what reads them.
func TestNestedCTESQL(t *testing.T) {
	id := Col[int64]("id")
	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
		s := mockSession{d: d}
		inner := func() *SelectBuilder[tuser] {
			return Select[tuser](s).WithCTE("a", Select[tuser](s).Project("id").Filter(id.Eq(1))).From("a").Project("id")
		}
		derived, _, err := FromSubquery[tuser](s, "x", inner()).Project("id").core.buildSQL()
		if err != nil || !strings.HasPrefix(derived, "WITH ") || strings.Count(derived, "WITH ") != 1 {
			t.Errorf("%s: a derived table: %s, %v", d.Name(), derived, err)
		}
		nested, _, err := Select[tuser](s).WithCTE("b", inner()).From("b").Project("id").core.buildSQL()
		if a, b := strings.Index(nested, " AS (SELECT id FROM "), strings.LastIndex(nested, " AS (SELECT id FROM "); err != nil || a < 0 || a == b || strings.Count(nested, "WITH ") != 1 {
			t.Errorf("%s: a CTE: %s, %v", d.Name(), nested, err)
		}
	}
}
