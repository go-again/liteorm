package sqlgen_test

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// typeDescriber is what gen asks every dialect of LiteORM's for.
type typeDescriber interface {
	DeclaredTypesQuery(table string) string
	SpellType(sqlType string) string
}

// TestSpellType: what the catalog calls a type and what ColumnType does have one spelling, and
// two different types have two.
func TestSpellType(t *testing.T) {
	for _, c := range []struct {
		d     dialect.Dialect
		types map[string]string
	}{
		{sqlgen.SQLite, map[string]string{"INTEGER": "integer", "unsigned  big\tint": "unsigned big int", "VARCHAR(20)": "varchar(20)", "": ""}},
		{sqlgen.Postgres, map[string]string{
			"character varying(30)": "varchar(30)", "character varying": "varchar", "character(3)": "char(3)", "bit varying(7)": "varbit(7)", "character varying(5)[]": "varchar(5)[]",
			"timestamp(3) with time zone": "timestamptz(3)", "timestamp without time zone": "timestamp", "TIMESTAMPTZ": "timestamptz", "time with time zone": "timetz", "time(0) without time zone[]": "time(0)[]",
			"numeric(8,0)": "numeric(8)", "numeric(10,2)": "numeric(10,2)", "BIGINT": "bigint", `"char"`: `"char"`, `"Character Varying"`: `"Character Varying"`, "double precision": "double precision",
		}},
		{sqlgen.MySQL, map[string]string{
			"int(11)": "int", "int(10) unsigned": "int unsigned", "int(7)": "int(7)", "int(10) unsigned zerofill": "int(10) unsigned zerofill", "bigint(20) unsigned": "bigint unsigned", "TINYINT(1)": "tinyint(1)", "tinyint(4)": "tinyint",
			"decimal(18,0)": "decimal(18)", "decimal(6,0) unsigned": "decimal(6) unsigned", "decimal(6,2) unsigned": "decimal(6,2) unsigned", "year(4)": "year", "enum('A','b, C')": "enum('A','b, C')", "DATETIME(6)": "datetime(6)", "text /*M!100301 COMPRESSED*/": "text /*M!100301 COMPRESSED*/",
		}},
		{sqlgen.MSSQL, map[string]string{"NVARCHAR(MAX)": "nvarchar(max)", "[dbo].[Code]": "[dbo].[Code]", "datetime2(0)": "datetime2(0)", "BIGINT": "bigint"}},
	} {
		for in, want := range c.types {
			if got := c.d.(typeDescriber).SpellType(in); got != want {
				t.Errorf("%s: %q is spelled %q, want %q", c.d.Name(), in, got, want)
			}
		}
	}
}
