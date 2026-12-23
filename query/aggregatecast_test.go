package query

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestAggregateArgumentCast: where AVG and SUM compute in the column's type, the
// AVG of a number is taken as a float and the SUM of an integer in 64 bits; where
// the AVG of an integer is a rounded decimal, it is taken as a double. COUNT is
// the 64-bit count. Nothing else is cast, and other dialects cast nothing.
func TestAggregateArgumentCast(t *testing.T) {
	type decimal struct{}
	n, f, dec := Col[int32]("n"), Col[float64]("n"), Col[decimal]("n")
	w := NewWindow()
	for _, c := range []struct {
		e           Expr
		mssql, lite string
		mysql       string // "": the same as lite, in backticks
	}{
		{AvgAs(n, "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`, "AVG(`n` + 0E0) AS `x`"},
		{AvgAs(Col[*int64]("n").Of("t"), "x"), `AVG(CAST([t].[n] AS FLOAT)) AS [x]`, `AVG("t"."n") AS "x"`, "AVG(`t`.`n` + 0E0) AS `x`"},
		{AvgAs(Col[sql.NullInt32]("n"), "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`, "AVG(`n` + 0E0) AS `x`"},
		{AvgAs(f, "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`, ""},
		{AvgAs(dec, "x"), `AVG([n]) AS [x]`, `AVG("n") AS "x"`, ""},
		{SumAs(n, "x"), `SUM(CAST([n] AS BIGINT)) AS [x]`, `SUM("n") AS "x"`, ""},
		{SumAs(f, "x"), `SUM([n]) AS [x]`, `SUM("n") AS "x"`, ""},
		{SumAs(dec, "x"), `SUM([n]) AS [x]`, `SUM("n") AS "x"`, ""},
		{MinAs(n, "x"), `MIN([n]) AS [x]`, `MIN("n") AS "x"`, ""},
		{CountAs(n, "x"), `COUNT_BIG([n]) AS [x]`, `COUNT("n") AS "x"`, ""},
		{WindowAvg(n).Over(w, "x"), `AVG(CAST([n] AS FLOAT)) OVER () AS [x]`, `AVG("n") OVER () AS "x"`, "AVG(`n` + 0E0) OVER () AS `x`"},
		{WindowCount(n).Over(w, "x"), `COUNT_BIG([n]) OVER () AS [x]`, `COUNT("n") OVER () AS "x"`, ""},
		{WindowSum(n).Over(w, "x"), `SUM(CAST([n] AS BIGINT)) OVER () AS [x]`, `SUM("n") OVER () AS "x"`, ""},
	} {
		if got, _ := c.e.render(sqlgen.MSSQL); got != c.mssql {
			t.Errorf("mssql: %s, want %s", got, c.mssql)
		}
		if got, _ := c.e.render(sqlgen.SQLite); got != c.lite {
			t.Errorf("sqlite: %s, want %s", got, c.lite)
		}
		if got, _ := c.e.render(sqlgen.Postgres); got != c.lite {
			t.Errorf("postgres: %s, want %s", got, c.lite)
		}
		if c.mysql == "" {
			c.mysql = strings.ReplaceAll(c.lite, `"`, "`")
		}
		for _, d := range []dialect.Dialect{sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes} {
			if got, _ := c.e.render(d); got != c.mysql {
				t.Errorf("mysql: %s, want %s", got, c.mysql)
			}
		}
	}
}

// TestRowCountIs64Bit: Count, on a plain query and over a derived table, and
// CountCol render the dialect's 64-bit count.
func TestRowCountIs64Bit(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		d         dialect.Dialect
		rows, col string
	}{
		{sqlgen.SQLite, "SELECT count(*) FROM ", `SELECT COUNT("age") FROM `},
		{sqlgen.Postgres, "SELECT count(*) FROM ", `SELECT COUNT("age") FROM `},
		{sqlgen.MySQL, "SELECT count(*) FROM ", "SELECT COUNT(`age`) FROM "},
		{sqlgen.MSSQL, "SELECT COUNT_BIG(*) FROM ", "SELECT COUNT_BIG([age]) FROM "},
	} {
		f := &fakeSession{d: c.d, result: func(string, []any) *fakeRows { return keyRows("n", 1<<40) }}
		n, err := Select[tuser](f).Count(ctx)
		if err != nil || n != 1<<40 {
			t.Errorf("%s: Count = %d, %v", c.d.Name(), n, err)
		}
		if _, err := Select[tuser](f).Distinct().Count(ctx); err != nil {
			t.Errorf("%s: Count of a DISTINCT: %v", c.d.Name(), err)
		}
		if _, err := CountCol(ctx, Select[tuser](f), Col[int]("age")); err != nil {
			t.Errorf("%s: CountCol: %v", c.d.Name(), err)
		}
		for i, want := range []string{c.rows, c.rows + "(SELECT DISTINCT ", c.col} {
			if !strings.HasPrefix(f.queries[i], want) {
				t.Errorf("%s: ran %s, want it to start with %s", c.d.Name(), f.queries[i], want)
			}
		}
	}
}
