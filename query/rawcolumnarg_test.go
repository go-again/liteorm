package query

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestRawConditionColumnArgs: a column among the arguments of a raw condition is written
// into it as its name, qualified where another source is beside the query's own.
func TestRawConditionColumnArgs(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	id, name, age := Col[int64]("id"), Col[string]("name"), Col[int]("age")
	built := func(q string, args []any, err error) (string, []any, error) { return q, args, err }
	stmt := func(st stmt, err error, d dialect.Dialect) (string, []any, error) {
		if err != nil {
			return "", nil, err
		}
		return st.Build(d)
	}
	sel := func(s mockSession) *SelectBuilder[tuser] { return Select[tuser](s) }
	for what, c := range map[string]struct {
		build func() (string, []any, error)
		want  string // the end of the statement
		args  []any
	}{
		"where": {func() (string, []any, error) {
			return built(sel(pg).Where("? > ? AND ? = ?", age, 5, name, "x").core.buildSQL())
		}, ` WHERE "age" > $1 AND "name" = $2`, []any{5, "x"}},
		"predicate": {func() (string, []any, error) {
			return built(sel(pg).Filter(id.Gt(1), Not(Or(RawPredicate("? > ?", age, 5), id.Eq(9)))).core.buildSQL())
		}, ` WHERE "id" > $1 AND NOT ((("age" > $2) OR "id" = $3))`, []any{int64(1), 5, int64(9)}},
		"a list and an operator": {func() (string, []any, error) {
			return built(sel(pg).Where("? ?? ? AND ? IN ?", name, "k", age, []int{1, 2}).core.buildSQL())
		}, ` WHERE "name" ? $1 AND "age" IN ($2, $3)`, []any{"k", 1, 2}},
		"an empty list": {func() (string, []any, error) {
			return built(sel(pg).Filter(RawPredicate("? IN ?", age, []int{})).core.buildSQL())
		}, ` WHERE ("age" = ANY ('{}'))`, nil},
		"a join": {func() (string, []any, error) {
			return built(sel(pg).Join("JOIN orders AS o ON o.user_id = users.id").
				Where("? > ?", id, age.Of("o")).Filter(RawPredicate("? = ?", Col[int]("total").Of("o").Unvalidated(), id)).core.buildSQL())
		}, ` WHERE ("users"."id" > "o"."age") AND ("o"."total" = "users"."id")`, nil},
		"a derived table and a join": {func() (string, []any, error) {
			return built(FromSubquery[tuser](pg, "u", sel(pg)).CrossJoin("orders").Where("? > 1", id).core.buildSQL())
		}, ` WHERE "u"."id" > 1`, nil},
		"unvalidated": {func() (string, []any, error) {
			return built(sel(pg).CrossJoin("orders").Where("? > 1", Col[int]("rowid").Unvalidated()).core.buildSQL())
		}, ` WHERE "rowid" > 1`, nil},
		"a subquery": {func() (string, []any, error) {
			return built(sel(pg).Filter(Exists(Select[tdoc](pg).Project("1").Where("? = ?", id, id.Of("users")))).core.buildSQL())
		}, ` WHERE EXISTS (SELECT 1 FROM "docs" WHERE "id" = "users"."id")`, nil},
		"having": {func() (string, []any, error) {
			return built(sel(pg).Project("name").GroupBy(name.Expr()).Having("SUM(?) > ? AND MIN(?) = ?", age, 5, name, "a").core.buildSQL())
		}, ` GROUP BY "name" HAVING SUM("age") > $1 AND MIN("name") = $2`, []any{5, "a"}},
		"having, beside a join": {func() (string, []any, error) {
			return built(sel(pg).Project("users.id").CrossJoin("orders").GroupBy(id.Of("users").Expr()).Having("MAX(?) > MIN(?)", age, id.Of("orders")).core.buildSQL())
		}, ` HAVING MAX("users"."age") > MIN("orders"."id")`, nil},
		"joins": {func() (string, []any, error) {
			return built(sel(pg).Join("JOIN docs AS d ON ? = ? AND ? > ?", id.Of("d"), id, age, 3).
				LeftJoin("orders", "? = ? AND ? IN ?", id, Col[int64]("user_id").Of("orders").Unvalidated(), id, []int{1, 2}).Where("? = ?", name, "x").core.buildSQL())
		}, ` JOIN docs AS d ON "d"."id" = "users"."id" AND "users"."age" > $1 LEFT JOIN "orders" ON "users"."id" = "orders"."user_id" AND "users"."id" IN ($2, $3) WHERE "users"."name" = $4`, []any{3, 1, 2, "x"}},
		"a joined subquery": {func() (string, []any, error) {
			return built(sel(pg).JoinSubquery(InnerJoin, "s", sel(pg).Where("name = '?' AND ? > ?", age, 1), "? = ? AND ? IN ? AND s.name = ?", id.Of("s"), id, age, []int{7}, "x").core.buildSQL())
		}, ` WHERE name = '?' AND "age" > $1) AS "s" ON "s"."id" = "users"."id" AND "users"."age" IN ($2) AND s.name = $3`, []any{1, 7, "x"}},
		"a lateral join": {func() (string, []any, error) {
			return built(sel(pg).JoinLateral(LeftJoin, "s", sel(pg).Where("? = ?", id, id.Of("users")), "? = ?", id.Of("s"), id).core.buildSQL())
		}, ` AS "s" ON "s"."id" = "users"."id"`, nil},
		"a join after From": {func() (string, []any, error) {
			return built(sel(pg).InnerJoin("orders", "? = orders.user_id", id.Of("users")).From("old").core.buildSQL())
		}, ` FROM "old" INNER JOIN "orders" ON "old"."id" = orders.user_id`, nil},
		"an update": {func() (string, []any, error) {
			u := Update[tuser](pg).Set(age.To(1)).Where("? = ?", name, "a").Filter(RawPredicate("? > ?", id, 2))
			st, err := u.core.statement(pg.d, false)
			return stmt(st, err, pg.d)
		}, ` WHERE ("name" = $2) AND ("id" > $3)`, []any{1, "a", 2}},
		"an update from": {func() (string, []any, error) {
			u := Update[tuser](pg).Set(age.To(1)).From("orders AS o").Where("? = ?", id, id.Of("o"))
			st, err := u.core.statement(pg.d, false)
			return stmt(st, err, pg.d)
		}, ` WHERE "users"."id" = "o"."id"`, []any{1}},
		"a delete": {func() (string, []any, error) {
			st, err := Delete[tuser](pg).Where("? = ?", name, "a").core.statement(pg.d, false)
			return stmt(st, err, pg.d)
		}, ` WHERE "name" = $1`, []any{"a"}},
	} {
		q, args, err := c.build()
		if err != nil || !strings.HasSuffix(q, c.want) || len(args)+len(c.args) > 0 && !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s: %s with %#v, %v\nwant … %s with %#v", what, q, args, err, c.want, c.args)
		}
	}

	// What is wrong with a column fails the statement.
	for what, c := range map[string]struct {
		sql  string
		args []any
		want string
	}{
		"unknown":  {"? = 1", []any{Col[int]("nope")}, `unknown column "nope"`},
		"proposed": {"? = 1", []any{age.Proposed()}, "only the Set and the Filter of an upsert have"},
		"markers":  {"age = 1", []any{age}, "? markers"},
	} {
		_, _, whereErr := sel(pg).Where(c.sql, c.args...).core.buildSQL()
		_, _, predErr := sel(pg).Filter(RawPredicate(c.sql, c.args...)).core.buildSQL()
		_, _, joinErr := sel(pg).LeftJoin("orders", c.sql, c.args...).core.buildSQL()
		_, _, joinSubErr := sel(pg).JoinSubquery(InnerJoin, "s", sel(pg), c.sql, c.args...).core.buildSQL()
		_, _, havingErr := sel(pg).Project("name").GroupBy(name.Expr()).Having(c.sql, c.args...).core.buildSQL()
		_, _, subErr := sel(pg).Filter(Exists(sel(pg).Where(c.sql, c.args...))).core.buildSQL()
		_, upErr := Update[tuser](pg).Set(age.To(1)).Where(c.sql, c.args...).core.resolved()
		_, delErr := Delete[tuser](pg).Filter(RawPredicate(c.sql, c.args...)).core.resolved()
		for verb, err := range map[string]error{"where": whereErr, "predicate": predErr, "join": joinErr, "joined subquery": joinSubErr, "having": havingErr, "subquery": subErr, "update": upErr, "delete": delErr} {
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s, %s: %v; want %q", what, verb, err, c.want)
			}
		}
	}

	// A column given as an argument doesn't hide that the condition is true for every row.
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		s := mockSession{d: d}
		_, where := Update[tuser](s).Set(age.To(1)).Where("? NOT IN ?", age, []int{}).core.resolved()
		_, pred := Delete[tuser](s).Filter(RawPredicate("? NOT IN ?", age, []int{})).core.resolved()
		if !errors.Is(where, ErrUnfilteredWrite) || !errors.Is(pred, ErrUnfilteredWrite) {
			t.Errorf("%s: %v, %v; want ErrUnfilteredWrite", d.Name(), where, pred)
		}
	}
}
