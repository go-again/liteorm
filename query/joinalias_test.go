package query

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestJoinOfTableWithAlias: a join of "orders o" that the condition shows to mean an alias is
// an error that names JoinAs, and a table whose name has a space is joined.
func TestJoinOfTableWithAlias(t *testing.T) {
	sel := func(d dialect.Dialect) *SelectBuilder[tuser] { return Select[tuser](mockSession{d: d}).Project("1") }
	for _, c := range []struct{ table, on, alias, name string }{
		{"orders o", "o.user_id = users.id", "o", "orders"},
		{"orders AS o", "users.id = o.user_id", "o", "orders"},
		{" orders  as O ", `users.id = "o"."user_id"`, "O", "orders"},
		{"old orders o", "(o.user_id=users.id)", "o", "old orders"},
	} {
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MSSQL} {
			_, _, err := sel(d).LeftJoin(c.table, c.on).buildSQL()
			if err == nil || !strings.HasPrefix(err.Error(), "query: LEFT JOIN of ") || !strings.Contains(err.Error(), `JoinAs with the alias "`+c.alias+`" and the table "`+c.name+`"`) {
				t.Errorf("%q ON %s = %v, want an error that names JoinAs", c.table, c.on, err)
			}
		}
	}
	for _, c := range []struct{ table, on string }{
		{"orders", "orders.user_id = users.id"},
		{"order details", `"order details".user_id = users.id`},
		{"order details", "user_id = users.id"},
		{"order details", "user_id = users.id AND users.details = 1"},
		{"order details", "user_id = xdetails.id"},
		{"all users", "user_id = users.id"},    // the query's own table
		{"new grants", "grant_id = grants.id"}, // joined before
	} {
		q, _, err := sel(sqlgen.SQLite).InnerJoin("grants", "grants.id = users.id").InnerJoin(c.table, c.on).buildSQL()
		if want := `INNER JOIN "` + c.table + `" ON ` + c.on; err != nil || !strings.HasSuffix(q, want) {
			t.Errorf("%q ON %s = %s, %v", c.table, c.on, q, err)
		}
	}
}

// TestColumnFollowsPastSubquery: a column of the model's table follows to the source, also
// when a joined subquery reads that table: its name isn't one of the query around it.
func TestColumnFollowsPastSubquery(t *testing.T) {
	mine := Col[int]("age").Of("users").Gt(1)
	from := func(d dialect.Dialect) *SelectBuilder[tuser] {
		return Select[tuser](mockSession{d: d}).Project("1").From("archive")
	}
	for name, c := range map[string]struct {
		b    *SelectBuilder[tuser]
		want string
	}{
		"JoinSubquery":             {from(sqlgen.Postgres).JoinSubquery(InnerJoin, "o", Select[tuser](mockSession{d: sqlgen.Postgres}).Project("id"), "o.id = archive.id"), `"archive"."age"`},
		"JoinLateral":              {from(sqlgen.Postgres).JoinLateral(InnerJoin, "o", Select[tuser](mockSession{d: sqlgen.Postgres}).Project("id"), "true"), `"archive"."age"`},
		"raw subquery":             {from(sqlgen.SQLite).Join("JOIN ( select id, ')' AS x from users) o ON o.id = archive.id"), `"archive"."age"`},
		"brackets":                 {from(sqlgen.MSSQL).Join("JOIN (SELECT id AS [)] FROM users) o ON o.[)] = archive.id"), `[archive].[age]`},
		"joined":                   {from(sqlgen.SQLite).InnerJoin("users", "users.id = archive.id"), `"users"."age"`},
		"joined in parentheses":    {from(sqlgen.SQLite).Join("LEFT JOIN (users JOIN teams ON teams.id = users.team_id) ON users.id = archive.id"), `"users"."age"`},
		"joined behind a subquery": {from(sqlgen.SQLite).Join("JOIN (SELECT 1 AS id) o ON o.id = archive.id JOIN users ON users.id = o.id"), `"users"."age"`},
	} {
		q, _, err := c.b.Filter(mine).buildSQL()
		if err != nil || !strings.Contains(q, " WHERE "+c.want+" > ") {
			t.Errorf("%s: %s, %v; want %s in the condition", name, q, err, c.want)
		}
	}
}
