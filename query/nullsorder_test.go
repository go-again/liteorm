package query

import (
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type nullable struct {
	ID   int64
	Name string
	Nick *string
	At   time.Time
}

func (nullable) TableName() string { return "people" }

// TestTypedOrderNulls: a typed term orders NULLs first ascending and last
// descending on every dialect, spelled out only where the database's own order
// differs and the column can be NULL.
func TestTypedOrderNulls(t *testing.T) {
	nick := Col[string]("nick")
	const mysqlNull, mssqlNull = "CASE WHEN `nick` IS NULL THEN ", "CASE WHEN [nick] IS NULL THEN "
	for name, c := range map[string]struct {
		term                           OrderTerm
		sqlite, postgres, mysql, mssql string
	}{
		"asc":             {Asc(nick), `"nick" ASC`, `"nick" ASC NULLS FIRST`, "`nick` ASC", `[nick] ASC`},
		"desc":            {Desc(nick), `"nick" DESC`, `"nick" DESC NULLS LAST`, "`nick` DESC", `[nick] DESC`},
		"asc nulls first": {Asc(nick).NullsFirst(), `"nick" ASC`, `"nick" ASC NULLS FIRST`, "`nick` ASC", `[nick] ASC`},
		"asc nulls last": {Asc(nick).NullsLast(), `"nick" ASC NULLS LAST`, `"nick" ASC`,
			mysqlNull + "1 ELSE 0 END, `nick` ASC", mssqlNull + "1 ELSE 0 END, [nick] ASC"},
		"desc nulls first": {Desc(nick).NullsFirst(), `"nick" DESC NULLS FIRST`, `"nick" DESC`,
			mysqlNull + "0 ELSE 1 END, `nick` DESC", mssqlNull + "0 ELSE 1 END, [nick] DESC"},
		"primary key":          {Desc(Col[int64]("id")), `"id" DESC`, `"id" DESC`, "`id` DESC", `[id] DESC`},
		"field without a NULL": {Desc(Col[time.Time]("at")), `"at" DESC`, `"at" DESC`, "`at` DESC", `[at] DESC`},
		"own table":            {Asc(Col[string]("name").Of("people")), `"people"."name" ASC`, `"people"."name" ASC`, "`people`.`name` ASC", `[people].[name] ASC`},
		"other table":          {Asc(Col[string]("name").Of("boss")), `"boss"."name" ASC`, `"boss"."name" ASC NULLS FIRST`, "`boss`.`name` ASC", `[boss].[name] ASC`},
		"unvalidated":          {Asc(Col[int64]("rank").Unvalidated()), `"rank" ASC`, `"rank" ASC NULLS FIRST`, "`rank` ASC", `[rank] ASC`},
		"raw":                  {OrderExpr("nick DESC"), "nick DESC", "nick DESC", "nick DESC", "nick DESC"},
	} {
		for _, w := range []struct {
			d    dialect.Dialect
			want string
		}{{sqlgen.SQLite, c.sqlite}, {sqlgen.Postgres, c.postgres}, {sqlgen.MySQL, c.mysql}, {sqlgen.MSSQL, c.mssql}} {
			q, _, err := Select[nullable](mockSession{d: w.d}).OrderBy(c.term).buildSQL()
			if err != nil {
				t.Fatalf("%s on %s: %v", name, w.d.Name(), err)
			}
			if _, got, _ := strings.Cut(q, " ORDER BY "); got != w.want {
				t.Errorf("%s on %s: ORDER BY %s, want %s", name, w.d.Name(), got, w.want)
			}
		}
	}
}

// TestNullsOrderOnRawTerm: a placement on a raw term is refused, in a query and
// in a window.
func TestNullsOrderOnRawTerm(t *testing.T) {
	raw := OrderExpr("lower(nick)").NullsLast()
	if _, _, err := Select[nullable](mockSession{d: sqlgen.Postgres}).OrderBy(raw).buildSQL(); err == nil {
		t.Error("OrderBy(OrderExpr(…).NullsLast()): want an error")
	}
	if f := RowNumber().Over(NewWindow().OrderBy(raw), "rn"); f.err == nil {
		t.Error("a window ordered by OrderExpr(…).NullsLast(): want an error")
	}
}
