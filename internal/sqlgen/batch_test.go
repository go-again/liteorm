package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// unlimited is a dialect that states no insert limit.
type unlimited struct{ dialect.Dialect }

// TestRowsPerInsert: a batch is as large as asked for, within the dialect's cap
// on bind arguments and, on SQL Server, on the rows of a VALUES list.
func TestRowsPerInsert(t *testing.T) {
	for _, c := range []struct {
		name                   string
		d                      dialect.Dialect
		requested, total, cols int
		want                   int
	}{
		{"sqlite", SQLite, 0, 100000, 10, 90},
		{"sqlite, more asked for than fits", SQLite, 1000, 1000, 10, 90},
		{"sqlite, no columns", SQLite, 0, 1000, 0, 900},
		{"no stated limit", unlimited{Postgres}, 0, 100000, 10, 90},
		{"postgres", Postgres, 0, 100000, 10, 1000},
		{"postgres, one column", Postgres, 0, 100000, 1, 10000},
		{"mysql", MySQL, 0, 100000, 10, 1000},
		{"mariadb", MySQLWithoutFunctionalIndexes, 0, 100000, 10, 1000},
		{"mssql, bound by arguments", MSSQL, 0, 100000, 10, 200},
		{"mssql, bound by rows", MSSQL, 0, 100000, 1, 1000},
		{"mssql, more asked for than fits", MSSQL, 5000, 5000, 2, 1000},
		{"the size asked for", Postgres, 50, 1000, 10, 50},
		{"all rows fit", MSSQL, 0, 20, 10, 20},
		{"negative size", MySQL, -1, 20, 10, 20},
		{"a row wider than the cap", SQLite, 0, 5, 2000, 1},
		{"no rows", Postgres, 0, 0, 3, 1},
	} {
		if got := RowsPerInsert(c.d, c.requested, c.total, c.cols); got != c.want {
			t.Errorf("%s: RowsPerInsert(%d, %d, %d) = %d, want %d", c.name, c.requested, c.total, c.cols, got, c.want)
		}
	}
}

// TestInsertLimitsUnderServerLimits: a stated cap lies below what the server
// takes in one statement.
func TestInsertLimitsUnderServerLimits(t *testing.T) {
	for _, c := range []struct {
		d      dialect.Dialect
		server int
	}{{Postgres, 65535}, {MySQL, 65535}, {MSSQL, 2098}} {
		if got := c.d.(dialect.InsertLimiter).MaxInsertArgs(); got <= 0 || got >= c.server {
			t.Errorf("%s: MaxInsertArgs = %d, want it below %d", c.d.Name(), got, c.server)
		}
	}
}
