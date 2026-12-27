package query

import (
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestRawPredicateRenders: a raw condition stays one operand wherever it stands, and its
// parameters are numbered with those around it.
func TestRawPredicateRenders(t *testing.T) {
	id := Col[int64]("id")
	either := RawPredicate("age > ? OR name IN ?", 5, []string{"a", "b"})
	for _, c := range []struct {
		name string
		d    dialect.Dialect
		p    Predicate
		want string
		args []any
	}{
		{"alone", sqlgen.Postgres, either, `(age > $2 OR name IN ($3, $4))`, []any{5, "a", "b"}},
		{"in Or", sqlgen.MSSQL, Or(id.Eq(1), either, id.Eq(2)), `([id] = @p2 OR (age > @p3 OR name IN (@p4, @p5)) OR [id] = @p6)`, []any{int64(1), 5, "a", "b", int64(2)}},
		{"in Not", sqlgen.SQLite, Not(either), `NOT ((age > ? OR name IN (?, ?)))`, []any{5, "a", "b"}},
		{"an operator", sqlgen.Postgres, And(RawPredicate("data ?? ?", "k"), id.Eq(1)), `((data ? $2) AND "id" = $3)`, []any{"k", int64(1)}},
		{"a comment", sqlgen.MySQL, Or(RawPredicate("age > ? # old", 5), id.Eq(1)), "((age > ? # old\n) OR `id` = ?)", []any{5, int64(1)}},
		{"a literal", sqlgen.Postgres, RawPredicate("name = 'why?' AND age = ?", 5), `(name = 'why?' AND age = $2)`, []any{5}},
	} {
		sess := mockSession{d: c.d}
		q, args, err := Select[tuser](sess).Where("email <> ?", "x").Filter(c.p).buildSQL()
		if err != nil || !strings.HasSuffix(q, " AND "+c.want) || !slices.Equal(args[1:], c.args) {
			t.Errorf("%s: %s with %v, %v\nwant … AND %s with %v", c.name, q, args, err, c.want, c.args)
		}
	}

	pg := mockSession{d: sqlgen.Postgres}
	sub := Select[tuser](pg).Project("id").Filter(RawPredicate("data ?? ?", "k"))
	q, _, err := Select[tuser](pg).Filter(id.InSubquery(sub), either).buildSQL()
	if err != nil || !strings.Contains(q, `(data ? $1)`) || !strings.HasSuffix(q, `(age > $2 OR name IN ($3, $4))`) {
		t.Errorf("in a subquery: %s, %v", q, err)
	}
}

// TestRawPredicateErrors: a condition that can't be rendered fails the statement, however
// deep it is, on every kind of statement.
func TestRawPredicateErrors(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	id := Col[int64]("id").Eq(1)
	for _, c := range []struct {
		p    Predicate
		want string
	}{
		{RawPredicate("age = ? OR age = ?", 1), `query: RawPredicate("age = ? OR age = ?"): liteorm: the SQL has 2 ? markers for 1 arguments`},
		{RawPredicate("age = 1", 1), "has 0 ? markers for 1 arguments"},
		{RawPredicate("age = ?"), "has 1 ? markers for 0 arguments"},
		{RawPredicate(" \n"), "query: RawPredicate without SQL"},
	} {
		for where, p := range map[string]Predicate{"alone": c.p, "in a group": Or(id, Not(And(id, c.p)))} {
			_, _, selErr := Select[tuser](sess).Filter(p).buildSQL()
			_, _, subErr := Select[tuser](sess).Filter(Exists(Select[tuser](sess).Filter(p))).buildSQL()
			_, upErr := Update[tuser](sess).Set(Col[string]("name").To("x")).Filter(p).resolved()
			_, delErr := Delete[tuser](sess).Filter(p).resolved()
			for verb, err := range map[string]error{"select": selErr, "subquery": subErr, "update": upErr, "delete": delErr} {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s, %s: err = %v, want %q", where, verb, err, c.want)
				}
			}
		}
	}
}

// TestRawPredicateKeepsItsArguments: a change of the slice a caller passed doesn't reach a
// predicate that was made of it.
func TestRawPredicateKeepsItsArguments(t *testing.T) {
	args := []any{1, 2}
	p := RawPredicate("age BETWEEN ? AND ?", args...)
	args[0] = 9
	if _, got := p.render(sqlgen.SQLite); !slices.Equal(got, []any{1, 2}) {
		t.Errorf("bound %v", got)
	}
}
