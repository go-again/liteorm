package orm

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type gtyModel struct {
	ID    int64
	Key   string `gorm:"type:bytes"`
	Key2  string `orm:"key2,type:Bytes"`
	Raw   []byte `gorm:"type:string;size:40"`
	Small int32  `gorm:"type:uint"`
	Big   int    `gorm:"type:uint"`
	Named string `gorm:"type:varchar(9)"`
}

// A generic type name is the dialect's own type for that kind of value, not SQL.
func TestGenericColumnTypes(t *testing.T) {
	s, err := SchemaOf[gtyModel]()
	if err != nil {
		t.Fatal(err)
	}
	for d, want := range map[dialect.Dialect][]string{
		sqlgen.SQLite:   {"BLOB", "BLOB", "TEXT", "INTEGER", "INTEGER", "varchar(9)"},
		sqlgen.Postgres: {"BYTEA", "BYTEA", "TEXT", "INTEGER", "BIGINT", "varchar(9)"},
		sqlgen.MySQL:    {"LONGBLOB", "LONGBLOB", "VARCHAR(40)", "INT", "BIGINT", "varchar(9)"},
		sqlgen.MSSQL:    {"VARBINARY(MAX)", "VARBINARY(MAX)", "NVARCHAR(40)", "INT", "BIGINT", "varchar(9)"},
	} {
		for i, w := range want {
			if f := s.Fields[i+1]; columnType(f, d) != w {
				t.Errorf("%s: %s is %s, want %s", d.Name(), f.GoName, columnType(f, d), w)
			}
		}
	}
}
