package gen

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestColumnGoType: the types whose Go type depends on the database.
func TestColumnGoType(t *testing.T) {
	for _, c := range []struct {
		sqlType                         string
		sqlite, postgres, mysql, server string
	}{
		{"bigint unsigned", "uint64", "uint64", "uint64", "uint64"},
		{"bigint(20) unsigned", "uint64", "uint64", "uint64", "uint64"},
		{"year", "string", "string", "int64", "string"},
		{"timestamp", "time.Time", "time.Time", "time.Time", "[]byte"},
		{"image", "string", "string", "string", "[]byte"},
		{"hierarchyid", "string", "string", "string", "[]byte"},
		{"geometry", "string", "string", "string", "[]byte"},
		{"geography", "string", "string", "string", "[]byte"},
		{"varbinary(max)", "[]byte", "[]byte", "[]byte", "[]byte"},
		{"bit", "bool", "string", "bool", "bool"},
		{"bit(4)", "[]byte", "[]byte", "[]byte", "[]byte"},
	} {
		for d, want := range map[dialect.Dialect]string{sqlgen.SQLite: c.sqlite, sqlgen.Postgres: c.postgres, sqlgen.MySQL: c.mysql, sqlgen.MSSQL: c.server} {
			if got := columnGoType(d, c.sqlType); got != want {
				t.Errorf("%s on %s: %s, want %s", c.sqlType, d.Name(), got, want)
			}
		}
	}
}
