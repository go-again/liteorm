package query

import (
	"errors"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestSetOperations(t *testing.T) {
	young := func(d dialect.Dialect) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).Filter(Col[int]("age").Lt(18))
	}
	old := func(d dialect.Dialect) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).Filter(Col[int]("age").Gt(65))
	}

	// INTERSECT / EXCEPT render on the supporting dialects.
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
		q, _, err := young(d).Intersect(old(d)).buildSQL()
		if err != nil {
			t.Fatalf("%s intersect: %v", d.Name(), err)
		}
		if !strings.Contains(q, " INTERSECT SELECT") {
			t.Errorf("%s: %q missing INTERSECT", d.Name(), q)
		}
	}
	if q, _, _ := young(sqlgen.SQLite).Except(old(sqlgen.SQLite)).buildSQL(); !strings.Contains(q, " EXCEPT SELECT") {
		t.Errorf("except: %q", q)
	}
	if q, _, _ := young(sqlgen.Postgres).ExceptAll(old(sqlgen.Postgres)).buildSQL(); !strings.Contains(q, " EXCEPT ALL SELECT") {
		t.Errorf("except all: %q", q)
	}
	// MySQL doesn't advertise INTERSECT/EXCEPT — a clear build error, not bad SQL.
	if _, _, err := young(sqlgen.MySQL).Intersect(old(sqlgen.MySQL)).buildSQL(); err == nil {
		t.Error("INTERSECT on MySQL should error")
	}
}

func TestRowLocking(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.MySQL} {
		q, _, err := Select[tuser](mockSession{d: d}).Filter(Col[int]("age").Gt(1)).ForUpdate().buildSQL()
		if err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		if !strings.HasSuffix(q, " FOR UPDATE") {
			t.Errorf("%s: %q missing FOR UPDATE", d.Name(), q)
		}
	}
	if q, _, _ := Select[tuser](mockSession{d: sqlgen.Postgres}).ForShare().SkipLocked().buildSQL(); !strings.HasSuffix(q, " FOR SHARE SKIP LOCKED") {
		t.Errorf("for share skip locked: %q", q)
	}
	// NoWait implies a FOR UPDATE lock.
	if q, _, _ := Select[tuser](mockSession{d: sqlgen.MySQL}).NoWait().buildSQL(); !strings.HasSuffix(q, " FOR UPDATE NOWAIT") {
		t.Errorf("nowait: %q", q)
	}
	// SQLite has no row locks — a clear build error.
	if _, _, err := Select[tuser](mockSession{d: sqlgen.SQLite}).ForUpdate().buildSQL(); !errors.Is(err, liteorm.ErrUnsupported) {
		t.Errorf("sqlite: row locking = %v, want ErrUnsupported", err)
	}
}

// TestRowLockHint: on a dialect whose row lock is a table hint, the hint follows
// the table the query reads, a table expression included, and a lock is refused on
// a query that reads rows the hint would not cover: a join or a derived table.
func TestRowLockHint(t *testing.T) {
	ms := mockSession{d: sqlgen.MSSQL}
	sel := func() *SelectBuilder[tuser] { return Select[tuser](ms).Project("id") }
	for _, c := range []struct {
		b    *SelectBuilder[tuser]
		want string
	}{
		{sel().ForUpdate().Where("age > ?", 1).Limit(2), "SELECT id FROM [users] WITH (UPDLOCK, ROWLOCK) WHERE age > @p1 ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 2 ROWS ONLY"},
		{sel().SkipLocked(), "SELECT id FROM [users] WITH (UPDLOCK, ROWLOCK, READPAST)"},
		{sel().ForShare().NoWait(), "SELECT id FROM [users] WITH (REPEATABLEREAD, ROWLOCK, NOWAIT)"},
		{sel().WithCTE("u", sel()).From("u").ForUpdate(), "WITH [u] AS (SELECT id FROM [users]) SELECT id FROM [u] WITH (UPDLOCK, ROWLOCK)"},
		{sel().Filter(Exists(sel().ForUpdate())), "SELECT id FROM [users] WHERE EXISTS (SELECT id FROM [users] WITH (UPDLOCK, ROWLOCK))"},
		{FromSubquery[tuser](ms, "s", sel().ForUpdate()).Project("id"), "SELECT id FROM (SELECT id FROM [users] WITH (UPDLOCK, ROWLOCK)) AS [s]"},
	} {
		if got, _, err := c.b.buildSQL(); err != nil || got != c.want {
			t.Errorf("got  %s, %v\nwant %s", got, err, c.want)
		}
	}
	const join = "a row lock on a query with a join"
	const derived = "a row lock on a select from a subquery"
	for want, bs := range map[string][]*SelectBuilder[tuser]{
		join: {
			sel().InnerJoin("orders", "orders.uid = users.id").ForUpdate(),
			sel().ForShare().Join("CROSS JOIN orders"),
			sel().Union(sel().CrossJoin("orders")).ForUpdate(),
		},
		derived: {
			FromSubquery[tuser](ms, "s", sel()).ForUpdate(),
			sel().Union(FromSubquery[tuser](ms, "s", sel()).Project("id")).ForUpdate(),
		},
	} {
		for i, b := range bs {
			if _, _, err := b.buildSQL(); !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), want) {
				t.Errorf("%s, case %d: %v, want ErrUnsupported", want, i, err)
			}
		}
	}
	// Elsewhere the clause covers every table the query reads.
	if q, _, err := Select[tuser](mockSession{d: sqlgen.Postgres}).CrossJoin("orders").ForUpdate().buildSQL(); err != nil || !strings.HasSuffix(q, " FOR UPDATE") {
		t.Errorf("postgres join: %q, %v", q, err)
	}
}

func TestCompoundArmLockRejected(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	young := func() *SelectBuilder[tuser] { return Select[tuser](pg).Filter(Col[int]("age").Lt(18)) }
	old := func() *SelectBuilder[tuser] { return Select[tuser](pg).Filter(Col[int]("age").Gt(65)) }

	// A lock belongs on the whole compound (the receiver), not an arm — reject it
	// rather than silently drop it.
	if _, _, err := young().Union(old().ForUpdate()).buildSQL(); err == nil {
		t.Error("a row lock on a compound arm should error")
	}
}

// TestCompoundArmIsCompound: an arm that is itself a compound is a build error,
// not a compound that drops the inner arms; chaining on the receiver works.
func TestCompoundArmIsCompound(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		s := mockSession{d: d}
		age := func(n int) *SelectBuilder[tuser] { return Select[tuser](s).Filter(Col[int]("age").Eq(n)) }
		_, _, err := age(1).Union(age(2).Union(age(3))).buildSQL()
		if err == nil || !strings.Contains(err.Error(), "cannot itself be a compound") {
			t.Errorf("%s: nested compound arm: %v, want a build error", d.Name(), err)
		}
		q, args, err := age(1).Union(age(2)).Union(age(3)).buildSQL()
		if err != nil || len(args) != 3 || strings.Count(q, "UNION") != 2 {
			t.Errorf("%s: chained compound = %q %v, %v; want three arms", d.Name(), q, args, err)
		}
	}
}

// TestCompoundRowLock: a lock on a compound query is taken by every arm where an
// arm can carry one, and is a build error that says what to do elsewhere, as is a
// lock on an arm.
func TestCompoundRowLock(t *testing.T) {
	arms := func(d dialect.Dialect) (a, b *SelectBuilder[tuser]) {
		return Select[tuser](mockSession{d: d}).Project("id").Where("age < ?", 18), Select[tuser](mockSession{d: d}).Project("id").Where("age > ?", 65)
	}
	a, b := arms(sqlgen.MySQL)
	q, args, err := a.UnionAll(b).ForShare().SkipLocked().OrderBy(Asc(Col[int64]("id"))).Limit(3).buildSQL()
	want := "(SELECT id FROM `users` WHERE age < ? FOR SHARE SKIP LOCKED) UNION ALL (SELECT id FROM `users` WHERE age > ? FOR SHARE SKIP LOCKED) ORDER BY `id` ASC LIMIT 3"
	if err != nil || q != want || !slices.Equal(args, []any{18, 65}) {
		t.Errorf("mysql: %s %v, %v\nwant %s", q, args, err, want)
	}

	subquery := "lock the rows in a separate SELECT … FOR UPDATE, or in a subquery (FromSubquery) the arm selects from"
	for _, c := range []struct {
		d             dialect.Dialect
		compound, arm string // what each error says, "" for none
	}{
		{sqlgen.SQLite, "row locking (FOR UPDATE/SHARE) is not supported by the sqlite dialect", "row locking (FOR UPDATE/SHARE) is not supported by the sqlite dialect"},
		{sqlgen.Postgres, "a row lock on a compound query (UNION, INTERSECT, EXCEPT) is not supported by the postgres dialect — " + subquery, "a row lock cannot be set on a UNION arm — " + subquery},
		{sqlgen.MySQL, "", "a row lock cannot be set on a UNION arm — apply it to the whole compound"},
		{sqlgen.MSSQL, "", "a row lock cannot be set on a UNION arm — apply it to the whole compound"},
	} {
		a, b := arms(c.d)
		_, _, err := a.ForUpdate().Union(b).buildSQL() // the lock may come before the arm or after it
		check := func(what, want string, unsupported bool) {
			t.Helper()
			switch {
			case want == "" && err != nil:
				t.Errorf("%s: %s: %v", c.d.Name(), what, err)
			case want != "" && (err == nil || err.Error() != "query: "+want):
				t.Errorf("%s: %s: err = %v, want %q", c.d.Name(), what, err, want)
			case want != "" && errors.Is(err, liteorm.ErrUnsupported) != unsupported:
				t.Errorf("%s: %s: %v: matches ErrUnsupported = %v", c.d.Name(), what, err, !unsupported)
			}
		}
		check("compound", c.compound, true)
		a, b = arms(c.d)
		_, _, err = a.Union(b.ForUpdate()).buildSQL()
		check("arm", c.arm, !c.d.Features().Has(dialect.FeatRowLocking))
	}

	// A subquery of an arm keeps its own lock, the form Postgres takes.
	pg := mockSession{d: sqlgen.Postgres}
	locked := func(alias string) *SelectBuilder[tuser] {
		return FromSubquery[tuser](pg, alias, Select[tuser](pg).ForUpdate())
	}
	q, _, err = locked("a").Union(locked("b")).buildSQL()
	if err != nil || strings.Count(q, `FROM "users" FOR UPDATE) AS `) != 2 {
		t.Errorf("locked subqueries: %s, %v", q, err)
	}
}

func TestScalarAggRejectsGrouping(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	// A whole-set aggregate can't combine with GROUP BY (use Into instead).
	if _, err := Sum(t.Context(), Select[tuser](sess).GroupBy(Col[int]("age").Expr()), Col[int]("age")); err == nil {
		t.Error("Sum over a GroupBy query should error")
	}
	// A plain whole-set aggregate path doesn't trip the guard (it reaches exec).
	if _, err := Sum(t.Context(), Select[tuser](sess), Col[string]("nope")); err == nil {
		t.Error("Sum on an unknown column should error")
	}
}

// TestCompoundOrder: every set operator applies to the result of those before it, for which a
// dialect whose INTERSECT binds tighter needs parentheses.
func TestCompoundOrder(t *testing.T) {
	arm := func(d dialect.Dialect, name string) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).Project(name)
	}
	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.MSSQL, sqlgen.SQLite} {
		on := func(name string) *SelectBuilder[tuser] { return arm(d, name) }
		for _, c := range []struct {
			b    *SelectBuilder[tuser]
			want string
		}{
			{on("a").Union(on("b")).Intersect(on("c")), "(a UNION b) INTERSECT c"},
			{on("a").Except(on("b")).Intersect(on("c")).Intersect(on("d")), "(a EXCEPT b) INTERSECT c INTERSECT d"},
			{on("a").UnionAll(on("b")).Intersect(on("c")).Except(on("d")).Intersect(on("e")), "((a UNION ALL b) INTERSECT c EXCEPT d) INTERSECT e"},
			{on("a").Intersect(on("b")).Intersect(on("c")).Union(on("d")), "a INTERSECT b INTERSECT c UNION d"},
			{on("a").Union(on("b")).Except(on("c")), "a UNION b EXCEPT c"},
		} {
			q, _, err := c.b.buildSQL()
			q = strings.ReplaceAll(strings.ReplaceAll(q, "SELECT ", ""), " FROM "+string(d.QuoteIdent(nil, "users")), "")
			want := c.want
			if d == sqlgen.SQLite {
				want = strings.NewReplacer("(", "", ")", "").Replace(want)
			}
			if err != nil || q != want {
				t.Errorf("%s: got %s, %v; want %s", d.Name(), q, err, want)
			}
		}
	}
}

// TestOrderedCompoundOfJoin: an ORDER BY of a compound names the columns of its result, which
// SQLite takes from the names that AS gives when the first arm has a join.
func TestOrderedCompoundOfJoin(t *testing.T) {
	joined := func(d dialect.Dialect) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).InnerJoin("pets", "pets.user_id = users.id")
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		id := string(d.QuoteIdent(nil, "id"))
		aliased := " AS " + id + ", "
		q, _, err := joined(d).Union(joined(d)).OrderBy(Asc(Col[int64]("id"))).buildSQL()
		if err != nil || !strings.Contains(q, aliased) || !strings.HasSuffix(strings.TrimSuffix(q, " NULLS FIRST"), " ORDER BY "+id+" ASC") {
			t.Errorf("%s: %s, %v; want%s in it, and the order by the name alone", d.Name(), q, err, aliased)
		}
		for what, b := range map[string]*SelectBuilder[tuser]{
			"no order": joined(d).Union(joined(d)),
			"no join":  Select[tuser](mockSession{d: d}).Union(joined(d)).OrderBy(Asc(Col[int64]("id"))),
		} {
			if q, _, err := b.buildSQL(); err != nil || strings.Contains(q, aliased) {
				t.Errorf("%s, %s: %s, %v; want no alias", d.Name(), what, q, err)
			}
		}
	}
}

// TestDistinctCompound: a Distinct on a set operation is that of all its rows, before or after
// the arms, and so is DistinctOn; one of a further arm stays there.
func TestDistinctCompound(t *testing.T) {
	arm := func(d dialect.Dialect, n int) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).Project("id").Where("age = ?", n)
	}
	pg, my := func(n int) *SelectBuilder[tuser] { return arm(sqlgen.Postgres, n) }, func(n int) *SelectBuilder[tuser] { return arm(sqlgen.MySQL, n) }
	id := Col[int64]("id")
	const a, b, c = `SELECT id FROM "users" WHERE age = $1`, `SELECT id FROM "users" WHERE age = $2`, `SELECT id FROM "users" WHERE age = $3`
	for _, tc := range []struct {
		b    *SelectBuilder[tuser]
		want string
	}{
		{pg(1).UnionAll(pg(2)).Distinct(), a + " UNION " + b},
		{pg(1).Distinct().UnionAll(pg(2)).UnionAll(pg(3)).OrderBy(Asc(id)).Limit(2), a + " UNION ALL " + b + " UNION " + c + ` ORDER BY "id" ASC LIMIT 2`},
		{pg(1).UnionAll(pg(2).Distinct()), a + ` UNION ALL SELECT DISTINCT id FROM "users" WHERE age = $2`},
		{pg(1).UnionAll(pg(2)).Except(pg(3)).Distinct(), a + " UNION ALL " + b + " EXCEPT " + c},
		{pg(1).ExceptAll(pg(2)).Distinct().Limit(2), `SELECT DISTINCT * FROM (` + a + " EXCEPT ALL " + b + `) AS "users" LIMIT 2`},
		{pg(1).UnionAll(pg(2)).IntersectAll(pg(3)).Distinct(), "(" + a + " UNION ALL " + b + ") INTERSECT " + c},
		{pg(1).UnionAll(pg(2)).DistinctOn(id.Expr()).OrderBy(Asc(id)), `SELECT DISTINCT ON ("id") * FROM (` + a + " UNION ALL " + b + `) AS "users" ORDER BY "id" ASC`},
		{my(1).UnionAll(my(2)).Distinct().ForUpdate(), "(SELECT id FROM `users` WHERE age = ? FOR UPDATE) UNION (SELECT id FROM `users` WHERE age = ? FOR UPDATE)"},
	} {
		before := len(tc.b.core.sel.Union)
		for range 2 { // building changes nothing
			if q, _, err := tc.b.buildSQL(); err != nil || q != tc.want {
				t.Errorf("got  %s, %v\nwant %s", q, err, tc.want)
			}
		}
		if len(tc.b.core.sel.Union) != before {
			t.Error("the builder changed")
		}
	}
	twice := pg(1).UnionAll(pg(2)).Distinct()
	if _, _, err := pg(3).Union(twice).buildSQL(); err == nil {
		t.Error("a compound with a Distinct was taken as an arm")
	}
	for _, q := range []*SelectBuilder[tuser]{twice, pg(1).ExceptAll(pg(2)).Distinct()} {
		if _, err := Sum(t.Context(), q, Col[int]("age")); err == nil || !strings.Contains(err.Error(), "whole-set aggregate") {
			t.Errorf("Sum of a compound with a Distinct: %v", err)
		}
	}
}

func TestDistinctOn(t *testing.T) {
	q, _, err := Select[tuser](mockSession{d: sqlgen.Postgres}).
		DistinctOn(Col[int]("age").Expr()).
		OrderBy(Asc(Col[int]("age"))).buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(q, `SELECT DISTINCT ON ("age") `) {
		t.Errorf("distinct on: %q", q)
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
		if _, _, err := Select[tuser](mockSession{d: d}).DistinctOn(Col[int]("age").Expr()).buildSQL(); err == nil {
			t.Errorf("%s: DISTINCT ON should error", d.Name())
		}
	}
}

// TestProjectedCompoundSQL: the expressions of a projection are read of the whole set
// operation, unless an arm has a select list of its own to go with them.
func TestProjectedCompoundSQL(t *testing.T) {
	ctx := t.Context()
	id, age := Col[int64]("id"), Col[int64]("age")
	s := &fakeSession{d: sqlgen.Postgres}
	_, _ = Pluck(ctx, Select[tuser](s).From("old").Filter(id.Eq(1)).Union(Select[tuser](s).Filter(id.Eq(2))).OrderBy(Asc(id)).Limit(3), age.Of("users"))
	_, _ = Pluck(ctx, Select[tuser](s).Filter(id.Eq(1)).Union(Select[tuser](s).Project("id")), age)
	want := []string{
		`SELECT "old"."age" FROM (SELECT "old"."id", "old"."name", "old"."age", "old"."email" FROM "old" WHERE "id" = $1 UNION SELECT "users"."id", "users"."name", "users"."age", "users"."email" FROM "users" WHERE "id" = $2) AS "old" ORDER BY "old"."id" ASC LIMIT 3`,
		`SELECT "age" FROM "users" WHERE "id" = $1 UNION SELECT id FROM "users"`,
	}
	if !slices.Equal(s.queries, want) {
		t.Errorf("ran %q, want %q", s.queries, want)
	}
}
