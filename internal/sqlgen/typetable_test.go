package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// TestTypeTablesComplete: every dialect's type table names a column type for
// every storage class: a fixed one, or a sized one with a default length. A sized type
// names an unbounded one, and holds the default length.
func TestTypeTablesComplete(t *testing.T) {
	for name, tt := range map[string]typeTable{
		"sqlite": sqliteTypes, "postgres": postgresTypes, "mysql": mysqlTypes, "mssql": mssqlTypes,
	} {
		for c := range goclass.Count {
			sized, ok := tt.sized[c]
			if (tt.classes[c] == "") != (sized.dflt > 0) {
				t.Errorf("%s: class %d has the fixed type %q and the default length %d, want one of them", name, c, tt.classes[c], sized.dflt)
			}
			if ok && (sized.name == "" || sized.unbounded == "" || sized.max < max(sized.dflt, 1)) {
				t.Errorf("%s: class %d has the incomplete sized type %+v", name, c, sized)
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

// TestBinarySizeLimits: a size makes a binary column a VARBINARY on MySQL and SQL Server,
// and past the longest one the type that holds it. Without a size, or with a negative one,
// it has no limit.
func TestBinarySizeLimits(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		size int
		want string
	}{
		{MSSQL, 0, "VARBINARY(MAX)"}, {MSSQL, -1, "VARBINARY(MAX)"}, {MSSQL, 1, "VARBINARY(1)"},
		{MSSQL, 8000, "VARBINARY(8000)"}, {MSSQL, 8001, "VARBINARY(MAX)"},
		{MySQL, 0, "LONGBLOB"}, {MySQL, -1, "LONGBLOB"}, {MySQL, 1, "VARBINARY(1)"},
		{MySQL, 65532, "VARBINARY(65532)"}, {MySQL, 65533, "BLOB"}, {MySQL, 65535, "BLOB"},
		{MySQL, 65536, "MEDIUMBLOB"}, {MySQL, 16777215, "MEDIUMBLOB"}, {MySQL, 16777216, "LONGBLOB"},
		{MySQLWithoutFunctionalIndexes, 16, "VARBINARY(16)"},
		{Postgres, 16, "BYTEA"}, {Postgres, -1, "BYTEA"}, {SQLite, 16, "BLOB"}, {SQLite, -1, "BLOB"},
	} {
		if got := c.d.ColumnType(&dialect.Field{GoType: "[]byte", Size: c.size}); got != c.want {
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
