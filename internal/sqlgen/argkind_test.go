package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

func TestArgKind(t *testing.T) {
	d, ok := MSSQL.(typedarg.Typer)
	if !ok {
		t.Fatal("the SQL Server dialect is not a typedarg.Typer")
	}
	for raw, want := range map[string]typedarg.Kind{
		"datetime": typedarg.DateTime, " DATETIME ": typedarg.DateTime, "smalldatetime": typedarg.DateTime,
		"varchar(20)": typedarg.VarChar, "VARCHAR (max)": typedarg.VarChar, "char(2)": typedarg.VarChar, "text": typedarg.VarChar,
		"character varying(9)": typedarg.VarChar, "varchar(20) COLLATE Latin1_General_BIN": typedarg.VarChar,
		"datetime2": typedarg.None, "datetime2(3)": typedarg.None,
		"date": typedarg.Date, "time": typedarg.TimeOfDay, "TIME(3)": typedarg.TimeOfDay, "datetimeoffset(2)": typedarg.Instant,
		"varbinary(max)": typedarg.Binary, "BINARY (4)": typedarg.Binary, "image": typedarg.Binary, "rowversion": typedarg.Binary, "timestamp": typedarg.Binary,
		"nvarchar(20)": typedarg.NVarChar, "nchar(2)": typedarg.NVarChar, "uniqueidentifier": typedarg.None, "": typedarg.None,
	} {
		if got := d.ArgKind(raw); got != want {
			t.Errorf("ArgKind(%q) = %v, want %v", raw, got, want)
		}
	}
	for _, d := range []dialect.Dialect{SQLite, Postgres, MySQL} {
		if _, ok := d.(typedarg.Typer); ok {
			t.Errorf("%s marks arguments its backend would only unwrap", d.Name())
		}
	}
}
