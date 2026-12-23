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
	// SQLite and MSSQL have no FOR UPDATE — a clear build error.
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MSSQL} {
		if _, _, err := Select[tuser](mockSession{d: d}).ForUpdate().buildSQL(); err == nil {
			t.Errorf("%s: row locking should error", d.Name())
		}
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
		{sqlgen.MSSQL, "row locking (FOR UPDATE/SHARE) is not supported by the mssql dialect", "row locking (FOR UPDATE/SHARE) is not supported by the mssql dialect"},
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
