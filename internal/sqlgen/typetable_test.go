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
				if tt.maxSized < 255 {
					t.Errorf("%s: sized text holds at most %d characters, less than the default 255", name, tt.maxSized)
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

// TestTextSizeLimits: a size past the longest sized text the dialect can store
// renders the text type that holds it: past 4000 characters NVARCHAR(MAX) on SQL
// Server; on MySQL past 16383 characters (a utf8mb4 VARCHAR's limit)
// MEDIUMTEXT, and past 4194303 (16 MiB of utf8mb4) LONGTEXT.
func TestTextSizeLimits(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		size int
		want string
	}{
		{MSSQL, 0, "NVARCHAR(255)"}, {MSSQL, 4000, "NVARCHAR(4000)"}, {MSSQL, 4001, "NVARCHAR(MAX)"}, {MSSQL, 5000, "NVARCHAR(MAX)"},
		{MySQL, 0, "VARCHAR(255)"}, {MySQL, 16383, "VARCHAR(16383)"}, {MySQL, 16384, "MEDIUMTEXT"},
		{MySQL, 65536, "MEDIUMTEXT"}, {MySQL, 4194303, "MEDIUMTEXT"}, {MySQL, 4194304, "LONGTEXT"},
		{MySQLWithoutFunctionalIndexes, 20000, "MEDIUMTEXT"},
		{Postgres, 5000, "TEXT"}, {SQLite, 5000, "TEXT"},
	} {
		if got := c.d.ColumnType(&dialect.Field{GoType: "string", Size: c.size}); got != c.want {
			t.Errorf("%s: size %d = %q, want %q", c.d.Name(), c.size, got, c.want)
		}
	}
}

// TestNoZoneType: a time column that must have no zone is a TIMESTAMP on
// Postgres, whose usual type has one; the other dialects' usual type has none,
// and the option changes no column of another class.
func TestNoZoneType(t *testing.T) {
	for d, want := range map[dialect.Dialect][2]string{
		Postgres: {"TIMESTAMPTZ", "TIMESTAMP"}, SQLite: {"TIMESTAMP", "TIMESTAMP"},
		MySQL: {"DATETIME(6)", "DATETIME(6)"}, MSSQL: {"DATETIME2", "DATETIME2"},
	} {
		got := [2]string{d.ColumnType(&dialect.Field{GoType: "time.Time"}), d.ColumnType(&dialect.Field{GoType: "time.Time", NoZone: true})}
		if got != want {
			t.Errorf("%s: a time column is %q, want %q", d.Name(), got, want)
		}
		if typ := d.ColumnType(&dialect.Field{GoType: "int64", NoZone: true}); typ != d.ColumnType(&dialect.Field{GoType: "int64"}) {
			t.Errorf("%s: int64 without a zone = %q", d.Name(), typ)
		}
	}
}
