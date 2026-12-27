package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

func TestStripComments(t *testing.T) {
	for _, c := range []struct {
		expr string
		d    dialect.Dialect
		want string
	}{
		{"a = 1", SQLite, "a = 1"},
		{"a = 1 -- one", SQLite, "a = 1"},
		{"a = 1 -- one\n AND b = 2", Postgres, "a = 1   AND b = 2"},
		{"a/* x */= /* y */1", MSSQL, "a =  1"},
		{"a = '-- /* no */' AND \"--\" = 1", Postgres, "a = '-- /* no */' AND \"--\" = 1"},
		{"a = 1 /* a /* b */ c */", Postgres, "a = 1"},
		{"a = 1 /* a /* b */ + c", SQLite, "a = 1   + c"},
		{"[a--b] = 1 --c", MSSQL, "[a--b] = 1"},
		{"a--1", MySQL, "a--1"},
		{"a = 1 # one", MySQL, "a = 1"},
		{"a # 1 = 2", Postgres, "a # 1 = 2"},
		{"-- alone", SQLite, "-- alone"},
		{"", SQLite, ""},
	} {
		if got := StripComments(c.expr, c.d.Features()); got != c.want {
			t.Errorf("%s: StripComments(%q) = %q, want %q", c.d.Name(), c.expr, got, c.want)
		}
	}
}
