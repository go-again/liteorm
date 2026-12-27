package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// TestUnsignedBigInt: a type is a 64-bit integer without a sign by any of the names MySQL
// has for it, and only MySQL has one.
func TestUnsignedBigInt(t *testing.T) {
	for sqlType, want := range map[string]bool{
		"bigint unsigned": true, "BIGINT(20) UNSIGNED": true, "bigint (20)  unsigned zerofill": true, "BIGINT ZEROFILL": true, "bigint(20) zerofill": true,
		"INT8 UNSIGNED": true, "serial": true, " Bigint\tUnsigned NOT NULL": true, "bigint signed zerofill": true,
		"": false, "bigint": false, "bigint(20)": false, "bigint(20": false, "BIGINT SIGNED": false, "int unsigned": false, "int(10) unsigned": false, "decimal(20,0) unsigned": false,
		"bigint COMMENT 'unsigned'": false, "bigint not null": false, "bigintunsigned": false, "unsigned bigint": false,
	} {
		if got := MySQL.(typedarg.UnsignedTyper).UnsignedBigInt(sqlType); got != want {
			t.Errorf("UnsignedBigInt(%q) = %v, want %v", sqlType, got, want)
		}
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		if _, ok := d.(typedarg.UnsignedTyper); ok != (d.Name() == "mysql") {
			t.Errorf("%s says it has unsigned types: %v", d.Name(), ok)
		}
	}
}
