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
			return &Update[wtItem](s).Table("old_items").Set(n.ToExpr("? + ? + ?", own(id), n, 1), owner.Of("items").Inc(2)).Where("? = ?", own(id), 7).core
		}, `UPDATE "old_items" SET "n" = "old_items"."id" + "n" + $1, "owner_id" = "old_items"."owner_id" + $2 WHERE "old_items"."id" = $3`, []any{1, int64(2), 7}},
		{"from", func(s mockSession) writeBuilder {
			return &Update[wtItem](s).Table("old_items").Set(n.ToExpr("s.n")).From("src AS s").Where("? = s.id", id).Filter(own(owner).EqCol(owner.Of("s"))).core
		}, `UPDATE "old_items" SET "n" = s.n FROM src AS s WHERE ("old_items"."id" = s.id) AND "old_items"."owner_id" = "s"."owner_id"`, nil},
		{"delete", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(own(id).In(1, 2)).Where("? > 0", n).core
		}, `DELETE FROM "old_items" WHERE ("n" > 0) AND "old_items"."id" IN ($1, $2)`, []any{int64(1), int64(2)}},
		{"subquery", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(Exists(Select[tuser](s).Project("1").Filter(id.EqCol(own(owner))))).core
		}, `DELETE FROM "old_items" WHERE ` + sub, nil},
		{"nested subquery", func(s mockSession) writeBuilder {
			inner := Select[tuser](s).Project("1").Filter(id.EqCol(own(owner)))
			return &Delete[wtItem](s).Table("old_items").Filter(Not(id.InQuery(Select[tdoc](s).Project("id").Filter(Exists(inner))))).core
		}, `DELETE FROM "old_items" WHERE NOT ("id" IN (SELECT id FROM "docs" WHERE ` + sub + `))`, nil},
		{"a longer name in a join", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(Exists(Select[tuser](s).Project("1").CrossJoin("items_tags").Filter(id.Of("users").EqCol(own(owner))))).core
		}, `DELETE FROM "old_items" WHERE EXISTS (SELECT 1 FROM "users" CROSS JOIN "items_tags" WHERE "users"."id" = "old_items"."owner_id")`, nil},
		// The subquery's own row has the name.
		{"the model's table in a subquery", func(s mockSession) writeBuilder {
			return &Delete[wtItem](s).Table("old_items").Filter(id.InQuery(Select[wtItem](s).Project("id").Filter(own(owner).Eq(5)))).core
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
		"one of an expression": {&Update[wtItem](s).Table("old_items").Set(n.ToExpr("?", n.Proposed())).Filter(id.Eq(1)).core, nil, "no proposed row"},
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
