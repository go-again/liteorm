package sqlite

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
)

func TestViolationOf(t *testing.T) {
	const unique, notNull, check = sqliteConstraintUnique, sqliteConstraintNotNull, sqliteConstraintCheck
	for _, c := range []struct {
		code int
		msg  string
		want liteorm.Violation
	}{
		{unique, "constraint failed: UNIQUE constraint failed: users.email (2067)", liteorm.Violation{Table: "users", Columns: []string{"email"}}},
		{unique, "UNIQUE constraint failed: users.first name, users.last'name", liteorm.Violation{Table: "users", Columns: []string{"first name", "last'name"}}},
		{sqliteConstraintPrimaryKey, "constraint failed: UNIQUE constraint failed: users.id (1555)", liteorm.Violation{Table: "users", Columns: []string{"id"}}},
		{sqliteConstraintRowid, "constraint failed: UNIQUE constraint failed: t.rowid (2579)", liteorm.Violation{Table: "t", Columns: []string{"rowid"}}},
		{unique, "constraint failed: UNIQUE constraint failed: index 'users_lower' (2067)", liteorm.Violation{Constraint: "users_lower"}},
		{unique, "constraint failed: UNIQUE constraint failed: index 'user''s, a.b' (2067)", liteorm.Violation{Constraint: "user's, a.b"}},
		{unique, "UNIQUE constraint failed: index 'user's'", liteorm.Violation{}},
		{unique, "UNIQUE constraint failed: app.users.email", liteorm.Violation{}},
		{unique, "UNIQUE constraint failed: users.price, net", liteorm.Violation{}},
		{unique, "UNIQUE constraint failed: users.a, posts.b", liteorm.Violation{}},
		{unique, "UNIQUE constraint failed: ", liteorm.Violation{}},
		{unique, "constraint failed (2067)", liteorm.Violation{}},
		{unique, "UNIQUE constraint failed on docs primary key", liteorm.Violation{}},
		{notNull, "constraint failed: NOT NULL constraint failed: items.price, net (1299)", liteorm.Violation{Table: "items", Columns: []string{"price, net"}}},
		{notNull, "NOT NULL constraint failed: app.items.price", liteorm.Violation{}},
		{check, "constraint failed: CHECK constraint failed: positive_1 (275)", liteorm.Violation{Constraint: "positive_1"}},
		{check, "constraint failed: CHECK constraint failed: quantity > 0 (275)", liteorm.Violation{}},
		{check, "constraint failed: CHECK constraint failed: 1 (275)", liteorm.Violation{}},
		{sqliteConstraintForeignKey, "constraint failed: FOREIGN KEY constraint failed (787)", liteorm.Violation{}},
	} {
		if got := violationOf(c.code, c.msg); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%d %s: %+v, want %+v", c.code, c.msg, got, c.want)
		}
	}
}

// FuzzViolationOf: the names of a message are read as they are, or left out.
func FuzzViolationOf(f *testing.F) {
	f.Add("users", "email", "name")
	f.Add("app.users", "e'mail", "a, b")
	f.Add("index 'x", "y'", "")
	f.Fuzz(func(t *testing.T, table, a, b string) {
		// A list of columns has nothing that tells these apart from two names.
		listed := func(s string) bool { return strings.Contains(s, ", ") && strings.Contains(s, ".") }
		if strings.HasPrefix(table, "index '") || listed(table) || listed(a) || listed(b) || listed(table+"."+a) {
			t.Skip()
		}
		check := func(code int, names string, want liteorm.Violation) {
			t.Helper()
			for _, msg := range []string{names, fmt.Sprintf("constraint failed: %s (%d)", names, code)} {
				got := violationOf(code, msg)
				if got.Table != "" && got.Table != want.Table || got.Constraint != "" && got.Constraint != want.Constraint ||
					got.Columns != nil && !slices.Equal(got.Columns, want.Columns) {
					t.Errorf("%d %q: %+v, want %+v or less", code, msg, got, want)
				}
			}
		}
		check(sqliteConstraintUnique, "UNIQUE constraint failed: "+table+"."+a, liteorm.Violation{Table: table, Columns: []string{a}})
		check(sqliteConstraintUnique, "UNIQUE constraint failed: "+table+"."+a+", "+table+"."+b, liteorm.Violation{Table: table, Columns: []string{a, b}})
		check(sqliteConstraintUnique, "UNIQUE constraint failed: index '"+strings.ReplaceAll(a, "'", "''")+"'", liteorm.Violation{Constraint: a})
		check(sqliteConstraintNotNull, "NOT NULL constraint failed: "+table+"."+a, liteorm.Violation{Table: table, Columns: []string{a}})
		check(sqliteConstraintCheck, "CHECK constraint failed: "+a, liteorm.Violation{Constraint: a})
		violationOf(sqliteConstraintUnique, a)
	})
}
