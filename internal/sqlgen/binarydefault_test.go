package sqlgen

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
)

// Without FullBinaryDefaults, a BINARY or VARBINARY column's constant default is
// read from the table, and only that: an expression, a BLOB's default and an empty
// string stay as the catalog reports them.
func TestBinaryDefaultsReadFromTable(t *testing.T) {
	partial := MySQLFor(MySQLServer{NoFunctionalIndexes: true, SQLDefaults: true}).(dialect.ColumnDefaultReader)
	full := MySQLFor(MySQLServer{NoFunctionalIndexes: true, SQLDefaults: true, FullBinaryDefaults: true}).(dialect.ColumnDefaultReader)
	for _, c := range []struct {
		typ, dflt string
		lossy     bool
	}{
		{"varbinary(4)", "0xAB12", true},
		{"BINARY(4)", "0x", true},
		{"varbinary(16)", "unhex('AB')", false},
		{"varbinary(4)", "", false},
		{"blob", "0xff00", false},
		{"varchar(10)", "0x12", false},
	} {
		if got := partial.CatalogDefaultLossy(c.typ, c.dflt); got != c.lossy {
			t.Errorf("CatalogDefaultLossy(%q, %q) = %v, want %v", c.typ, c.dflt, got, c.lossy)
		}
		if full.CatalogDefaultLossy(c.typ, c.dflt) {
			t.Errorf("with FullBinaryDefaults, CatalogDefaultLossy(%q, %q) = true", c.typ, c.dflt)
		}
	}
	if !MySQL.(dialect.ColumnDefaultReader).CatalogDefaultLossy("varbinary(4)", "0xAB") {
		t.Error("MySQL's binary defaults should be read from the table")
	}
	want := "SELECT CONCAT('0x', UPPER(HEX(DEFAULT(t.`a``b`)))), CONCAT('0x', UPPER(HEX(DEFAULT(t.`c`)))) FROM (SELECT 1) AS one LEFT JOIN `my``t` AS t ON FALSE"
	if got := partial.ColumnDefaultsQuery("my`t", []string{"a`b", "c"}); got != want {
		t.Errorf("ColumnDefaultsQuery =\n%s\nwant\n%s", got, want)
	}
}

// A MariaDB server that writes a binary string default as text gets it in hex from
// the catalog query too; one that writes x'…' needs no such branch.
func TestBinaryTextDefaultInHex(t *testing.T) {
	const branch = "WHEN c.data_type IN ('binary', 'varbinary')"
	for _, c := range []struct {
		s    MySQLServer
		want bool
	}{
		{MySQLServer{NoFunctionalIndexes: true, SQLDefaults: true}, true},
		{MySQLServer{NoFunctionalIndexes: true, SQLDefaults: true, FullBinaryDefaults: true}, false},
		{MySQLServer{}, false},
	} {
		ci := MySQLFor(c.s).(dialect.ColumnIntrospector)
		if got := strings.Contains(ci.ColumnsFullQuery("t"), branch); got != c.want {
			t.Errorf("%+v: hex branch = %v, want %v", c.s, got, c.want)
		}
	}
}
