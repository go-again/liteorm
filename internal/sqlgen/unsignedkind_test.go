package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// TestUnsignedKind: a type is a 64-bit integer without a sign by any of the names MySQL
// has for it, or one of bits, and only MySQL has either.
func TestUnsignedKind(t *testing.T) {
	for sqlType, want := range map[string]typedarg.Kind{
		"bigint unsigned": typedarg.Unsigned, "BIGINT(20) UNSIGNED": typedarg.Unsigned, "bigint (20)  unsigned zerofill": typedarg.Unsigned, "BIGINT ZEROFILL": typedarg.Unsigned, "bigint(20) zerofill": typedarg.Unsigned,
		"INT8 UNSIGNED": typedarg.Unsigned, "serial": typedarg.Unsigned, " Bigint\tUnsigned NOT NULL": typedarg.Unsigned, "bigint signed zerofill": typedarg.Unsigned,
		"": typedarg.None, "bigint": typedarg.None, "bigint(20)": typedarg.None, "bigint(20": typedarg.None, "BIGINT SIGNED": typedarg.None, "int unsigned": typedarg.None, "int(10) unsigned": typedarg.None, "decimal(20,0) unsigned": typedarg.None,
		"bigint COMMENT 'unsigned'": typedarg.None, "bigint not null": typedarg.None, "bigintunsigned": typedarg.None, "unsigned bigint": typedarg.None,
		"bit(12)": typedarg.Bits, "BIT (1)": typedarg.Bits, "bit": typedarg.None, "bit_count(1)": typedarg.None, "binary(8)": typedarg.None,
	} {
		if got := MySQL.(typedarg.UnsignedTyper).UnsignedKind(sqlType); got != want {
			t.Errorf("UnsignedKind(%q) = %v, want %v", sqlType, got, want)
		}
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		if _, ok := d.(typedarg.UnsignedTyper); ok != (d.Name() == "mysql") {
			t.Errorf("%s says it has unsigned types: %v", d.Name(), ok)
		}
	}
}
