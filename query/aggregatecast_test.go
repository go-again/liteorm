package query

import (
	"database/sql"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestAggregateArgumentCast: where AVG and SUM compute in the column's type, the
// AVG of a number is taken as a float and the SUM of an integer in 64 bits;
// nothing else is cast, and other dialects cast nothing.
func TestAggregateArgumentCast(t *testing.T) {
	type decimal struct{ s string }
	n, f, dec := Col[int32]("n"), Col[float64]("n"), Col[decimal]("n")
	w := NewWindow()
	for _, c := range []struct {
		e           Expr
		mssql, lite string
	}{
		{AvgAs(n, "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`},
		{AvgAs(Col[*int64]("n").Of("t"), "x"), `AVG(CAST([t].[n] AS FLOAT)) AS [x]`, `AVG("t"."n") AS "x"`},
		{AvgAs(Col[sql.NullInt32]("n"), "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`},
		{AvgAs(f, "x"), `AVG(CAST([n] AS FLOAT)) AS [x]`, `AVG("n") AS "x"`},
		{AvgAs(dec, "x"), `AVG([n]) AS [x]`, `AVG("n") AS "x"`},
		{SumAs(n, "x"), `SUM(CAST([n] AS BIGINT)) AS [x]`, `SUM("n") AS "x"`},
		{SumAs(f, "x"), `SUM([n]) AS [x]`, `SUM("n") AS "x"`},
		{SumAs(dec, "x"), `SUM([n]) AS [x]`, `SUM("n") AS "x"`},
		{MinAs(n, "x"), `MIN([n]) AS [x]`, `MIN("n") AS "x"`},
		{CountAs(n, "x"), `COUNT([n]) AS [x]`, `COUNT("n") AS "x"`},
		{WindowAvg(n).Over(w, "x"), `AVG(CAST([n] AS FLOAT)) OVER () AS [x]`, `AVG("n") OVER () AS "x"`},
		{WindowSum(n).Over(w, "x"), `SUM(CAST([n] AS BIGINT)) OVER () AS [x]`, `SUM("n") OVER () AS "x"`},
	} {
		if got, _ := c.e.render(sqlgen.MSSQL); got != c.mssql {
			t.Errorf("mssql: %s, want %s", got, c.mssql)
		}
		if got, _ := c.e.render(sqlgen.SQLite); got != c.lite {
			t.Errorf("sqlite: %s, want %s", got, c.lite)
		}
	}
}
