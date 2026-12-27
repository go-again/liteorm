package query

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type wtItem struct {
	ID    int64     `orm:"id,pk"`
	Owner int64     `orm:"owner_id"`
	N     int       `orm:"n"`
	At    time.Time `orm:"at,codec:unixtime"`
}

func (wtItem) TableName() string { return "items" }

// TestWriteTable: Update and Delete write the table named by Table, and a column qualified
// with the model's own table follows wherever it stands.
func TestWriteTable(t *testing.T) {
	id, owner, n, at := Col[int64]("id"), Col[int64]("owner_id"), Col[int]("n"), Col[time.Time]("at")
	own := func(c Column[int64]) Column[int64] { return c.Of("items") }
	when := time.Unix(1700000000, 0)
	const sub = `EXISTS (SELECT 1 FROM "users" WHERE "id" = "old_items"."owner_id")`
	for _, c := range []struct {
		what  string
		build func(d mockSession) writeBuilder
		pg    string
		args  []any
	}{
		{"update", func(s mockSession) writeBuilder {
			return &Update[wtItem](s).Set(n.Of("items").To(3)).Filter(own(id).Eq(7), n.Of("old_items").Gt(1)).Table("old_items").core
		}, `UPDATE "old_items" SET "n" = $1 WHERE "old_items"."id" = $2 AND "old_items"."n" > $3`, []any{3, int64(7), 1}},
		{"codec", func(s mockSession) writeBuilder {
			return &Update[wtItem](s).Table("old_items").Set(at.Of("items").To(when)).Filter(at.Of("items").Ne(when)).core
		}, `UPDATE "old_items" SET "at" = $1 WHERE "old_items"."at" <> $2`, []any{when.Unix(), when.Unix()}},
		{"expression", func(s mockSession) writeBuilder {
			return &Update[wtItem](s).Table("old_items").Set(n.ToRaw("? + ? + ?", own(id), n, 1), owner.Of("items").Inc(2)).Where("? = ?", own(id), 7).core
		}, `UPDATE "old_items" SET "n" = "old_items"."id" + "n" + $1, "owner_id" = "old_items"."owner_id" + $2 WHERE "old_items"."id" = $3`, []any{1, int64(2), 7}},
		{"from", func(s mockSession) writeBuilder {
			return &Update[wtItem](s).Table("old_items").Set(n.ToRaw("s.n")).From("src AS s").Where("? = s.id", id).Filter(own(owner).EqCol(owner.Of("s"))).core
		}, `UPDATE "old_items" SET "n" = s.n FROM src AS s WHERE ("old_items"."id" = s.id) AND "old_items"."owner_id" = "s"."owner_id"`, nil},
		{"delete", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(own(id).In(1, 2)).Where("? > 0", n).core
		}, `DELETE FROM "old_items" WHERE ("n" > 0) AND "old_items"."id" IN ($1, $2)`, []any{int64(1), int64(2)}},
		{"subquery", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(Exists(Select[tuser](s).Project("1").Filter(id.EqCol(own(owner))))).core
		}, `DELETE FROM "old_items" WHERE ` + sub, nil},
		{"nested subquery", func(s mockSession) writeBuilder {
			inner := Select[tuser](s).Project("1").Filter(id.EqCol(own(owner)))
			return &Delete[wtItem](s).Table("old_items").Filter(Not(id.InSubquery(Select[tdoc](s).Project("id").Filter(Exists(inner))))).core
		}, `DELETE FROM "old_items" WHERE NOT ("id" IN (SELECT id FROM "docs" WHERE ` + sub + `))`, nil},
		{"a longer name in a join", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(Exists(Select[tuser](s).Project("1").CrossJoin("items_tags").Filter(id.Of("users").EqCol(own(owner))))).core
		}, `DELETE FROM "old_items" WHERE EXISTS (SELECT 1 FROM "users" CROSS JOIN "items_tags" WHERE "users"."id" = "old_items"."owner_id")`, nil},
		// The subquery's own row has the name.
		{"the model's table in a subquery", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(id.InSubquery(Select[wtItem](s).Project("id").Filter(own(owner).Eq(5)))).core
		}, `DELETE FROM "old_items" WHERE "id" IN (SELECT id FROM "items" WHERE "items"."owner_id" = $1)`, []any{int64(5)}},
		{"the model's own table", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Table("items").Filter(own(id).Eq(1)).core
		}, `DELETE FROM "items" WHERE "items"."id" = $1`, []any{int64(1)}},
		// Sent as it is, for the server to refuse: "old_items" would be the inner row.
		{"the other table in a subquery", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(Exists(Select[wtItem](s).Project("1").From("old_items").Filter(own(owner).EqCol(id)))).core
		}, `DELETE FROM "old_items" WHERE EXISTS (SELECT 1 FROM "old_items" WHERE "items"."owner_id" = "id")`, nil},
		{"a name with a dot", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old.items").Filter(own(id).Eq(1)).core
		}, `DELETE FROM "old.items" WHERE "old.items"."id" = $1`, []any{int64(1)}},
	} {
		for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
			st, err := c.build(mockSession{d: d}).statement(d, false)
			if c.what == "from" && d == sqlgen.MySQL {
				if err == nil {
					t.Error("MySQL has no UPDATE … FROM")
				}
				continue
			}
			if err != nil {
				t.Errorf("%s, %s: %v", d.Name(), c.what, err)
				continue
			}
			q, args, err := st.Build(d)
			want := c.pg
			for i := range args {
				want = strings.Replace(want, fmt.Sprintf("$%d", i+1), string(d.AppendPlaceholder(nil, i+1)), 1)
			}
			switch d {
			case sqlgen.MySQL:
				want = strings.ReplaceAll(want, `"`, "`")
			case sqlgen.MSSQL:
				open := false
				want = strings.Map(func(r rune) rune {
					if r != '"' {
						return r
					}
					if open = !open; open {
						return '['
					}
					return ']'
				}, want)
			}
			if err != nil || q != want || len(args) != len(c.args) || len(args) > 0 && !reflect.DeepEqual(args, c.args) {
				t.Errorf("%s, %s:\n  got  %s %v %v\n  want %s %v", d.Name(), c.what, q, args, err, want, c.args)
			}
		}
	}
}

// TestWriteTableReturning: the rows read back are those of the other table.
func TestWriteTableReturning(t *testing.T) {
	for d, want := range map[dialect.Dialect]string{
		sqlgen.Postgres: `UPDATE "old_items" SET "n" = $1 WHERE "old_items"."id" = $2 RETURNING "id", "owner_id", "n", "at"`,
		sqlgen.SQLite:   `UPDATE "old_items" SET "n" = ? WHERE "old_items"."id" = ? RETURNING "id", "owner_id", "n", "at"`,
		sqlgen.MSSQL:    `UPDATE [old_items] SET [n] = @p1 OUTPUT INSERTED.[id], INSERTED.[owner_id], INSERTED.[n], INSERTED.[at] INTO @inserted WHERE [old_items].[id] = @p2`,
	} {
		st, err := Update[wtItem](mockSession{d: d}).Table("old_items").Set(Col[int]("n").To(1)).Filter(Col[int64]("id").Of("items").Eq(2)).core.statement(d, true)
		if err != nil {
			t.Fatal(err)
		}
		if q, _, err := st.Build(d); err != nil || !strings.Contains(q, want) {
			t.Errorf("%s: %s, %v; want %s", d.Name(), q, err, want)
		}
	}
}

func TestWriteTableErrors(t *testing.T) {
	s := mockSession{d: sqlgen.Postgres}
	id, n := Col[int64]("id"), Col[int]("n")
	for what, c := range map[string]struct {
		w    writeBuilder
		is   error
		says string
	}{
		"no name":              {&Delete[wtItem](s).Table("").Filter(id.Eq(1)).core, nil, "Table needs the name"},
		"no name, an update":   {&Update[wtItem](s).Table("").Set(n.To(1)).Filter(id.Eq(1)).core, nil, "Table needs the name"},
		"no condition":         {&Delete[wtItem](s).Table("old_items").core, ErrUnfilteredWrite, `DELETE on "old_items"`},
		"every row":            {&Update[wtItem](s).Table("old_items").Set(n.To(1)).Filter(id.NotIn()).core, ErrUnfilteredWrite, `UPDATE on "old_items"`},
		"an unknown column":    {&Delete[wtItem](s).Table("old_items").Filter(Col[int]("nope").Eq(1)).core, nil, `"nope"`},
		"a wrong type":         {&Delete[wtItem](s).Table("old_items").Filter(Col[string]("n").Of("items").Eq("1")).core, nil, "does not fit"},
		"a key":                {&Update[wtItem](s).Table("old_items").Set(id.Of("items").To(1)).Filter(id.Eq(1)).core, nil, "primary key"},
		"another table's":      {&Update[wtItem](s).Table("old_items").Set(n.Of("users").To(1)).Filter(id.Eq(1)).core, nil, `cannot assign column "n" of "users"`},
		"a proposed row":       {&Update[wtItem](s).Table("old_items").Set(n.To(1)).Filter(RawPredicate("? > 1", n.Proposed())).core, nil, "Proposed"},
		"one of an expression": {&Update[wtItem](s).Table("old_items").Set(n.ToRaw("?", n.Proposed())).Filter(id.Eq(1)).core, nil, "no proposed row"},
	} {
		st, err := c.w.statement(s.d, false)
		if err == nil {
			_, _, err = st.Build(s.d)
		}
		if err == nil || !strings.Contains(err.Error(), c.says) || c.is != nil && !errors.Is(err, c.is) {
			t.Errorf("%s: %v, want %q", what, err, c.says)
		}
	}
}

func TestHasWord(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{
		{"JOIN items ON items.id = 1", "items", true},
		{`JOIN "ITEMS" AS i`, "items", true},
		{"JOIN items_tags ON old_items.id = 1", "items", false},
		{"JOIN xitems, items", "items", true},
		{"JOIN ééé.é", "é", true},
		{"JOIN aaa", "aa", false},
		{"", "items", false},
	} {
		if got := hasWord(c.text, c.word); got != c.want {
			t.Errorf("hasWord(%q, %q) = %v", c.text, c.word, got)
		}
	}
}

// TestFromFollows: a column qualified with the model's own table is one of the table that
// From names, in every clause, unless a query around it or a join has that table itself.
func TestFromFollows(t *testing.T) {
	s := mockSession{d: sqlgen.Postgres}
	id, owner, n, at := Col[int64]("id"), Col[int64]("owner_id"), Col[int]("n"), Col[time.Time]("at")
	when := time.Unix(1700000000, 0)
	old := func() *SelectBuilder[wtItem] { return Select[wtItem](s).From("old_items").Project("1") }
	inner := func() *SelectBuilder[wtItem] { return Select[wtItem](s).From("other").Project("1") }
	const eq = `"id" = "items"."owner_id"`
	for what, c := range map[string]struct {
		b    *SelectBuilder[wtItem]
		want string // after SELECT 1 FROM "old_items"
		args []any
	}{
		"filter and codec": {old().Filter(id.Of("items").Eq(1), at.Of("items").Eq(when)), ` WHERE "old_items"."id" = $1 AND "old_items"."at" = $2`, []any{int64(1), when.Unix()}},
		"where":            {old().Where("? > ?", n.Of("items"), 1), ` WHERE "old_items"."n" > $1`, []any{1}},
		"order and group": {old().GroupBy(owner.Of("items").Expr()).OrderBy(Asc(owner.Of("items"))),
			` GROUP BY "old_items"."owner_id" ORDER BY "old_items"."owner_id" ASC`, nil},
		"another table's": {old().Filter(id.EqCol(owner.Of("users"))), ` WHERE "id" = "users"."owner_id"`, nil},
		"a join": {old().InnerJoin("users", "users.id = old_items.owner_id").Filter(id.Of("items").Eq(1)),
			` INNER JOIN "users" ON users.id = old_items.owner_id WHERE "old_items"."id" = $1`, []any{int64(1)}},
		"a join of the own table": {old().InnerJoin("items", "items.id = old_items.owner_id").Filter(id.Of("items").Eq(1)),
			` INNER JOIN "items" ON items.id = old_items.owner_id WHERE "items"."id" = $1`, []any{int64(1)}},
		"a subquery": {old().Filter(Exists(Select[tuser](s).Project("1").Filter(id.EqCol(owner.Of("items"))))),
			` WHERE EXISTS (SELECT 1 FROM "users" WHERE "id" = "old_items"."owner_id")`, nil},
		"a subquery on the own table": {old().Filter(Exists(Select[wtItem](s).Project("1").Filter(id.EqCol(owner.Of("items"))))),
			` WHERE EXISTS (SELECT 1 FROM "items" WHERE ` + eq + `)`, nil},
		// Either could be meant, so the server has to refuse it.
		"a subquery with a From": {old().Filter(Exists(inner().Filter(id.EqCol(owner.Of("items"))))),
			` WHERE EXISTS (SELECT 1 FROM "other" WHERE ` + eq + `)`, nil},
	} {
		q, args, err := c.b.core.buildSQL()
		if want := `SELECT 1 FROM "old_items"` + c.want; err != nil || q != want || len(args) != len(c.args) || len(args) > 0 && !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s:\n  got  %s %v %v\n  want %s %v", what, q, args, err, want, c.args)
		}
	}
	for what, c := range map[string]struct {
		b    *SelectBuilder[wtItem]
		want string
	}{
		// The query around it reads the table, so the column is one of its row, as in SQL.
		"around it": {Select[wtItem](s).Project("1").Filter(Exists(inner().Filter(id.EqCol(owner.Of("items"))))),
			`SELECT 1 FROM "items" WHERE EXISTS (SELECT 1 FROM "other" WHERE ` + eq + `)`},
		"joined around it": {FromSubquery[wtItem](s, "x", Select[tuser](s).Project("1")).Project("1").InnerJoin("items", "true").Filter(Exists(inner().Filter(id.EqCol(owner.Of("items"))))),
			`SELECT 1 FROM (SELECT 1 FROM "users") AS "x" INNER JOIN "items" ON true WHERE EXISTS (SELECT 1 FROM "other" WHERE ` + eq + `)`},
		"in a derived table": {FromSubquery[wtItem](s, "x", inner().Filter(id.EqCol(owner.Of("items")))).Project("1"),
			`SELECT 1 FROM (SELECT 1 FROM "other" WHERE ` + eq + `) AS "x"`},
		"inside another model": {}, // set below
	} {
		if c.b == nil {
			q, _, err := Select[tuser](s).Project("1").Filter(Exists(inner().Filter(id.EqCol(owner.Of("items"))))).core.buildSQL()
			if want := `SELECT 1 FROM "users" WHERE EXISTS (SELECT 1 FROM "other" WHERE "id" = "other"."owner_id")`; err != nil || q != want {
				t.Errorf("%s: %s, %v; want %s", what, q, err, want)
			}
			continue
		}
		if q, _, err := c.b.core.buildSQL(); err != nil || q != c.want {
			t.Errorf("%s:\n  got  %s %v\n  want %s", what, q, err, c.want)
		}
	}
}

// TestWriteTableFrom: a write that has the model's own table in its FROM means that one.
func TestWriteTableFrom(t *testing.T) {
	s := mockSession{d: sqlgen.Postgres}
	id, n := Col[int64]("id"), Col[int]("n")
	st, err := Update[wtItem](s).Table("old_items").Set(n.ToRaw("?", n.Of("items"))).From("items").Filter(id.Of("old_items").EqCol(id.Of("items"))).core.statement(s.d, false)
	if err != nil {
		t.Fatal(err)
	}
	const want = `UPDATE "old_items" SET "n" = "items"."n" FROM items WHERE "old_items"."id" = "items"."id"`
	if q, _, err := st.Build(s.d); err != nil || q != want {
		t.Errorf("%s, %v; want %s", q, err, want)
	}
	if _, err := Update[wtItem](s).Table("old_items").Set(n.Of("items").To(1)).From("items").Filter(id.Eq(1)).core.statement(s.d, false); err == nil {
		t.Error("an assignment to the table of the FROM must be refused")
	}
}
