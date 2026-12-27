package query

import (
	"math"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type oddName struct {
	ID int64
	Q  string `db:"we?ird"`
}

func (oddName) TableName() string { return "t?x" }

// TestQuestionMarkInIdentifier: a '?' in a column or table name is part of the
// name, in the query and in a subquery of it.
func TestQuestionMarkInIdentifier(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		want string
	}{
		{sqlgen.SQLite, `SELECT "t?x"."id", "t?x"."we?ird" FROM "t?x" WHERE "we?ird" = ? AND "id" IN (SELECT id FROM "t?x" WHERE "we?ird" = ?) AND "id" = ? ORDER BY "we?ird" ASC`},
		{sqlgen.Postgres, `SELECT "t?x"."id", "t?x"."we?ird" FROM "t?x" WHERE "we?ird" = $1 AND "id" IN (SELECT id FROM "t?x" WHERE "we?ird" = $2) AND "id" = $3 ORDER BY "we?ird" ASC`},
		{sqlgen.MySQL, "SELECT `t?x`.`id`, `t?x`.`we?ird` FROM `t?x` WHERE `we?ird` = ? AND `id` IN (SELECT id FROM `t?x` WHERE `we?ird` = ?) AND `id` = ? ORDER BY `we?ird` ASC"},
		{sqlgen.MSSQL, `SELECT [t?x].[id], [t?x].[we?ird] FROM [t?x] WHERE [we?ird] = @p1 AND [id] IN (SELECT id FROM [t?x] WHERE [we?ird] = @p2) AND [id] = @p3 ORDER BY [we?ird] ASC`},
	} {
		sess := mockSession{d: c.d}
		q, id := Col[string]("we?ird"), Col[int64]("id")
		got, args, err := Select[oddName](sess).
			Filter(q.Eq("a"), id.InSubquery(Select[oddName](sess).Project("id").Filter(q.Eq("b"))), id.Eq(3)).
			OrderBy(Asc(q)).buildSQL()
		if err != nil {
			t.Fatalf("%s: %v", c.d.Name(), err)
		}
		if got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.d.Name(), got, c.want)
		}
		if len(args) != 3 || args[0] != "a" || args[1] != "b" || args[2] != int64(3) {
			t.Errorf("%s: args = %v", c.d.Name(), args)
		}
	}
}

// TestNULInFragment: a NUL byte in a raw fragment, of the query or of a
// subquery, fails the build.
func TestNULInFragment(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	sub := Select[tuser](sess).Project("id").Where("1 = 1\x00")
	for name, b := range map[string]*SelectBuilder[tuser]{
		"where":     Select[tuser](sess).Where("1 = 1\x00"),
		"order":     Select[tuser](sess).OrderBy(RawOrderTerm("id\x00")),
		"subquery":  Select[tuser](sess).Filter(Col[int64]("id").InSubquery(sub)),
		"projected": Select[tuser](sess).Project("id\x00"),
	} {
		if q, _, err := b.buildSQL(); err == nil || !strings.Contains(err.Error(), "NUL") {
			t.Errorf("%s: %q, %v; want a NUL error", name, q, err)
		}
	}
}

// TestJSONKeyIsLiteral: a key is bound as it is where a text operand is always a
// key, and as the path quoting it where it could be read as a path.
func TestJSONKeyIsLiteral(t *testing.T) {
	for key, path := range map[string]string{
		"k":        `$."k"`,
		"$.a.b":    `$."$.a.b"`,
		"a.b":      `$."a.b"`,
		`"q"`:      `$."\"q\""`,
		"[0]":      `$."[0]"`,
		"a<b>&":    `$."a<b>&"`,
		`c:\d`:     `$."c:\\d"`,
		"line\nup": `$."line\nup"`,
	} {
		p := JSON("data").Key(key).Eq("v")
		if _, args := p.render(sqlgen.SQLite); args[0] != path {
			t.Errorf("sqlite: Key(%q) binds %q, want %q", key, args[0], path)
		}
		if _, args := p.render(sqlgen.Postgres); args[0] != key {
			t.Errorf("postgres: Key(%q) binds %q", key, args[0])
		}
	}
}

// TestContainsJSONEncodeError: a value JSON cannot encode fails the build, alone
// and inside a combination.
func TestContainsJSONEncodeError(t *testing.T) {
	bad := JSON("data").ContainsJSON(math.Inf(1))
	for _, p := range []Predicate{bad, Not(bad), And(Col[int64]("id").Eq(1), bad)} {
		_, _, err := Select[tdoc](mockSession{d: sqlgen.Postgres}).Filter(p).buildSQL()
		if err == nil || !strings.Contains(err.Error(), `"data"`) {
			t.Errorf("err = %v, want the encoding error naming the column", err)
		}
	}
}
