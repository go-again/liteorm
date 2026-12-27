package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// A dialect with FeatLockInShareMode spells a shared lock LOCK IN SHARE MODE, on
// a select and on each arm of a compound, with the wait policy after it; an
// exclusive lock is the same everywhere.
func TestLockInShareMode(t *testing.T) {
	d := MySQLFor(MySQLServer{NoForShare: true})
	sel := func(lock *Lock) Select {
		return Select{Projection: []string{"id"}, Table: "t", Lock: lock}
	}
	union := sel(&Lock{Strength: LockShare})
	union.Union = []CompoundTerm{{Op: SetUnion, Select: sel(nil)}}
	for _, c := range []struct {
		d    dialect.Dialect
		sel  Select
		want string
	}{
		{d, sel(&Lock{Strength: LockShare}), "SELECT id FROM `t` LOCK IN SHARE MODE"},
		{d, sel(&Lock{Strength: LockShare, Wait: LockSkipLocked}), "SELECT id FROM `t` LOCK IN SHARE MODE SKIP LOCKED"},
		{d, sel(&Lock{Strength: LockShare, Wait: LockNoWait}), "SELECT id FROM `t` LOCK IN SHARE MODE NOWAIT"},
		{d, sel(&Lock{Strength: LockUpdate, Wait: LockNoWait}), "SELECT id FROM `t` FOR UPDATE NOWAIT"},
		{d, union, "(SELECT id FROM `t` LOCK IN SHARE MODE) UNION (SELECT id FROM `t` LOCK IN SHARE MODE)"},
		{MySQL, sel(&Lock{Strength: LockShare}), "SELECT id FROM `t` FOR SHARE"},
	} {
		if got, _, err := c.sel.Build(c.d); err != nil || got != c.want {
			t.Errorf("got  %s, %v\nwant %s", got, err, c.want)
		}
	}
}

// A dialect without FeatNoKeyUpdate takes the lock for update in place of the weaker one.
func TestLockNoKeyUpdate(t *testing.T) {
	sel := Select{Projection: []string{"id"}, Table: "t", Lock: &Lock{Strength: LockNoKeyUpdate, Wait: LockNoWait}}
	for d, want := range map[dialect.Dialect]string{
		Postgres: `SELECT id FROM "t" FOR NO KEY UPDATE NOWAIT`,
		MySQL:    "SELECT id FROM `t` FOR UPDATE NOWAIT",
		MSSQL:    "SELECT id FROM [t] WITH (UPDLOCK, ROWLOCK, NOWAIT)",
	} {
		if got, _, err := sel.Build(d); err != nil || got != want {
			t.Errorf("got  %s, %v\nwant %s", got, err, want)
		}
	}
}

// A dialect without FeatNoKeyUpdate takes the shared lock in place of the one of the key.
func TestLockKeyShare(t *testing.T) {
	sel := Select{Projection: []string{"id"}, Table: "t", Lock: &Lock{Strength: LockKeyShare, Wait: LockSkipLocked}}
	for d, want := range map[dialect.Dialect]string{
		Postgres:                                `SELECT id FROM "t" FOR KEY SHARE SKIP LOCKED`,
		MySQL:                                   "SELECT id FROM `t` FOR SHARE SKIP LOCKED",
		MySQLFor(MySQLServer{NoForShare: true}): "SELECT id FROM `t` LOCK IN SHARE MODE SKIP LOCKED",
		MSSQL:                                   "SELECT id FROM [t] WITH (REPEATABLEREAD, ROWLOCK, READPAST)",
	} {
		if got, _, err := sel.Build(d); err != nil || got != want {
			t.Errorf("got  %s, %v\nwant %s", got, err, want)
		}
	}
}

// A dialect with FeatRowLockHint writes the lock after the table instead, on a
// select and on each arm of a compound, which then needs no parentheses.
func TestLockHint(t *testing.T) {
	sel := func(lock *Lock) Select {
		return Select{Projection: []string{"id"}, Table: "t", Where: []Expr{{SQL: "n = ?", Args: []any{1}}}, Lock: lock}
	}
	union := sel(&Lock{Strength: LockShare, Wait: LockSkipLocked})
	union.Union = []CompoundTerm{{Op: SetUnion, Select: sel(nil)}}
	union.OrderBy = []string{"id"}
	for _, c := range []struct {
		sel  Select
		want string
	}{
		{sel(nil), "SELECT id FROM [t] WHERE n = @p1"},
		{sel(&Lock{Strength: LockUpdate}), "SELECT id FROM [t] WITH (UPDLOCK, ROWLOCK) WHERE n = @p1"},
		{sel(&Lock{Strength: LockUpdate, Wait: LockSkipLocked}), "SELECT id FROM [t] WITH (UPDLOCK, ROWLOCK, READPAST) WHERE n = @p1"},
		{sel(&Lock{Strength: LockShare, Wait: LockNoWait}), "SELECT id FROM [t] WITH (REPEATABLEREAD, ROWLOCK, NOWAIT) WHERE n = @p1"},
		{union, "SELECT id FROM [t] WITH (REPEATABLEREAD, ROWLOCK, READPAST) WHERE n = @p1 UNION SELECT id FROM [t] WITH (REPEATABLEREAD, ROWLOCK, READPAST) WHERE n = @p2 ORDER BY id"},
	} {
		if got, _, err := c.sel.Build(MSSQL); err != nil || got != c.want {
			t.Errorf("got  %s, %v\nwant %s", got, err, c.want)
		}
	}
}

// Where JSON is an alias of LONGTEXT, a json column and every text type are one
// type, and the other types keep their own.
func TestJSONAliasCanonicalType(t *testing.T) {
	native := MySQL.(dialect.ColumnTypeCanonicalizer)
	alias := MySQLFor(MySQLServer{NoJSONType: true}).(dialect.ColumnTypeCanonicalizer)
	for _, c := range []struct{ raw, native, alias string }{
		{"JSON", "json", "text"},
		{"longtext", "text", "text"},
		{"datetime(6)", "datetime(6)", "datetime(6)"},
		{"longblob", "longblob", "longblob"},
	} {
		if got, ok := native.CanonicalColumnType(c.raw); !ok || got != c.native {
			t.Errorf("with a JSON type, %s = %q, %v; want %q", c.raw, got, ok, c.native)
		}
		if got, ok := alias.CanonicalColumnType(c.raw); !ok || got != c.alias {
			t.Errorf("without a JSON type, %s = %q, %v; want %q", c.raw, got, ok, c.alias)
		}
	}
}
