package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// TestDeclaredKind: a type is a 64-bit integer without a sign by any of the names MySQL
// has for it, one of bits or one of single-precision numbers, by the names MySQL has for them.
func TestDeclaredKind(t *testing.T) {
	for sqlType, want := range map[string]typedarg.Kind{
		"bigint unsigned": typedarg.Unsigned, "BIGINT(20) UNSIGNED": typedarg.Unsigned, "bigint (20)  unsigned zerofill": typedarg.Unsigned, "BIGINT ZEROFILL": typedarg.Unsigned, "bigint(20) zerofill": typedarg.Unsigned,
		"INT8 UNSIGNED": typedarg.Unsigned, "serial": typedarg.Unsigned, " Bigint\tUnsigned NOT NULL": typedarg.Unsigned, "bigint signed zerofill": typedarg.Unsigned,
		"": typedarg.None, "bigint": typedarg.None, "bigint(20)": typedarg.None, "bigint(20": typedarg.None, "BIGINT SIGNED": typedarg.None, "int unsigned": typedarg.None, "int(10) unsigned": typedarg.None, "decimal(20,0) unsigned": typedarg.None,
		"bigint COMMENT 'unsigned'": typedarg.None, "bigint not null": typedarg.None, "bigintunsigned": typedarg.None, "unsigned bigint": typedarg.None,
		"bit(12)": typedarg.Bits, "BIT (1)": typedarg.Bits, "bit": typedarg.None, "bit_count(1)": typedarg.None, "binary(8)": typedarg.None,
		"float": typedarg.Single, "FLOAT UNSIGNED": typedarg.Single, "float(7,2)": typedarg.Single, "float (24)": typedarg.Single, "float4": typedarg.Single,
		"json": typedarg.JSON, "JSON NOT NULL": typedarg.JSON, "jsonb": typedarg.None, "date": typedarg.None,
		"float(25)": typedarg.None, "FLOAT(53) NOT NULL": typedarg.None, "double": typedarg.None, "float8": typedarg.None,
	} {
		if got := MySQL.(typedarg.DeclaredTyper).DeclaredKind(sqlType); got != want {
			t.Errorf("DeclaredKind(%q) = %v, want %v", sqlType, got, want)
		}
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL, MSSQL} {
		if _, ok := d.(typedarg.DeclaredTyper); ok != (d.Name() == "mysql" || d.Name() == "sqlite") {
			t.Errorf("%s has kinds for declared types: %v", d.Name(), ok)
		}
	}
	if got := (mysqlDialect{NoJSONType: true}).DeclaredKind("json"); got != typedarg.None {
		t.Errorf("JSON where it is text: %v", got)
	}
	for sqlType, want := range map[string]typedarg.Kind{"date": typedarg.Date, " DATE ": typedarg.Date, "datetime": typedarg.None, "": typedarg.None, "bigint unsigned": typedarg.None, "json": typedarg.None} {
		if got := SQLite.(typedarg.DeclaredTyper).DeclaredKind(sqlType); got != want {
			t.Errorf("SQLite: DeclaredKind(%q) = %v, want %v", sqlType, got, want)
		}
	}
}
