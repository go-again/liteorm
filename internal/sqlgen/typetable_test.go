package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// TestTypeTablesComplete: every dialect's type table names a column type for
// every storage class. A dialect that sizes text names an unbounded text type
// instead of a fixed one.
func TestTypeTablesComplete(t *testing.T) {
	for name, tt := range map[string]typeTable{
		"sqlite": sqliteTypes, "postgres": postgresTypes, "mysql": mysqlTypes, "mssql": mssqlTypes,
	} {
		for c := range goclass.Count {
			if c == goclass.Text && tt.sizedText != "" {
				if tt.classes[c] != "" {
					t.Errorf("%s: text has both a fixed type and a sized type", name)
				}
				if tt.unboundedText == "" {
					t.Errorf("%s: sized text has no unbounded type", name)
				}
				continue
			}
			if tt.classes[c] == "" {
				t.Errorf("%s: no column type for class %d", name, c)
			}
		}
	}
}

// TestUnboundedTextType: a negative size is text without a length limit; it
// changes no other class.
func TestUnboundedTextType(t *testing.T) {
	for d, want := range map[dialect.Dialect]string{
		SQLite: "TEXT", Postgres: "TEXT", MySQL: "LONGTEXT", MSSQL: "NVARCHAR(MAX)",
	} {
		if got := d.ColumnType(&dialect.Field{GoType: "string", Size: -1}); got != want {
			t.Errorf("%s: unbounded text = %q, want %q", d.Name(), got, want)
		}
		plain, sized := d.ColumnType(&dialect.Field{GoType: "int64"}), d.ColumnType(&dialect.Field{GoType: "int64", Size: -1})
		if plain != sized {
			t.Errorf("%s: int64 with a negative size = %q, want %q", d.Name(), sized, plain)
		}
	}
}
