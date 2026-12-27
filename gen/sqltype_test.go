package gen

import (
	"strings"
	"testing"
)

func TestSQLToGoWholeTypeNames(t *testing.T) {
	cases := []struct{ sqlType, want string }{
		// Integer types keep int64, whatever the width, length or modifier.
		{"int", "int64"}, {"integer", "int64"}, {"bigint", "int64"}, {"smallint", "int64"},
		{"tinyint(1)", "int64"}, {"int unsigned", "int64"}, {"INT(11) UNSIGNED", "int64"},
		{"unsigned big int", "int64"}, {"int4", "int64"}, {"bigserial", "int64"},
		// Names that merely contain "int" (or "date", "bit") are not integers.
		{"interval", "string"}, {"interval day to second", "string"}, {"point", "string"},
		{"multipoint", "string"}, {"int4range", "string"}, {"int8range", "string"},
		{"daterange", "string"}, {"bit varying", "string"}, {"bit varying(5)", "string"}, {"varbit", "string"},
		// Arrays, by suffix, keyword or Postgres element udt_name.
		{"integer[]", "string"}, {"double precision[]", "string"}, {"_int4", "string"},
		{"integer array", "string"},
		{"json", "string"}, {"jsonb", "string"}, {"uuid", "string"},
		// Lengths and precisions are dropped before matching.
		{"varchar(255)", "string"}, {"nvarchar(max)", "string"}, {"numeric(10,2)", "string"}, {"DECIMAL(12, 4) unsigned", "string"},
		{"varbinary(max)", "[]byte"}, {"datetime2(7)", "time.Time"},
		{"timestamp(3) without time zone", "time.Time"}, {"bit(1)", "bool"},
		{"varchar(10) binary", "string"},
	}
	for _, c := range cases {
		if got := SQLToGo(c.sqlType, CoarseTypes); got != c.want {
			t.Errorf("SQLToGo(%q, CoarseTypes) = %q, want %q", c.sqlType, got, c.want)
		}
	}
}

// TestSQLToGoPolicies pins every type name in the table, plus the names known
// by their ending, under both policies.
func TestSQLToGoPolicies(t *testing.T) {
	names := map[string]bool{}
	for _, c := range []struct{ names, coarse, precise string }{
		{"tinyint smallint int2 smallserial serial2", "int64", "int16"},
		{"year", "string", "int16"},
		{"mediumint integer int int4 serial serial4", "int64", "int32"},
		{"bigint int8 bigserial serial8", "int64", "int64"},
		{"int1 int3 middleint", "int64", "any"},
		{"boolean bool", "bool", "bool"},
		{"bit", "bool", "any"},
		{"real float4 float", "float64", "float32"},
		{"double_precision double float8", "float64", "float64"},
		{"numeric decimal money", "string", "string"},
		{"text tinytext mediumtext longtext citext char varchar bpchar character character_varying uuid name enum", "string", "string"},
		{"bit_varying", "string", "any"},
		{"bytea binary varbinary blob tinyblob mediumblob longblob", "[]byte", "[]byte"},
		{"json jsonb", "string", "[]byte"},
		{"timetz time_with_time_zone", "string", "string"},
		{"date time timestamp timestamptz timestamp_with_time_zone timestamp_without_time_zone datetime", "time.Time", "time.Time"},
		{"datetime2 smalldatetime datetimeoffset", "time.Time", "any"},
		{"nvarchar nchar ntext clob nclob interval xml tsvector", "string", "any"},
	} {
		for name := range strings.FieldsSeq(c.names) {
			name = strings.ReplaceAll(name, "_", " ")
			names[name] = true
			for _, n := range []string{name, strings.ToUpper(name)} {
				if got := SQLToGo(n, CoarseTypes); got != c.coarse {
					t.Errorf("SQLToGo(%q, CoarseTypes) = %q, want %q", n, got, c.coarse)
				}
				if got := SQLToGo(n, PreciseTypes); got != c.precise {
					t.Errorf("SQLToGo(%q, PreciseTypes) = %q, want %q", n, got, c.precise)
				}
			}
		}
	}
	for name := range sqlTypes {
		if !names[name] {
			t.Errorf("type name %q is not pinned by this test", name)
		}
	}
	// Apart from a trailing length or precision, the whole name must match
	// under PreciseTypes.
	for _, n := range []string{"int unsigned", "integer[]", "varchar(10) binary", "nvarchar(max)", "datetime2(7)", ""} {
		if got := SQLToGo(n, PreciseTypes); got != "any" {
			t.Errorf("SQLToGo(%q, PreciseTypes) = %q, want any", n, got)
		}
	}
}

// Under PreciseTypes a length, precision or scale in parentheses does not
// change the Go type, except a float's precision, which picks its width; a
// multi-word name with its spaces removed maps as the spaced name does.
func TestSQLToGoPreciseModifiers(t *testing.T) {
	for n, want := range map[string]string{
		"varchar(255)": "string", "VARCHAR(255)": "string", "character varying(64)": "string",
		"char(36)": "string", "numeric(10,2)": "string", "decimal(12, 4)": "string",
		"varbinary(16)": "[]byte", "timestamp(3)": "time.Time", "int(11)": "int32",
		"tinyint(1)": "int16", "float(24)": "float32", "float(25)": "float64",
		"FLOAT(53)": "float64", "float(1)": "float32", "float(x)": "any",
		// sqlc's SQLite engine sends a multi-word name with its spaces removed.
		"doubleprecision": "float64", "charactervarying(10)": "string", "timestampwithtimezone": "time.Time",
		"unsignedbigint": "any", "varyingcharacter(10)": "any", "nativecharacter(70)": "any",
	} {
		if got := SQLToGo(n, PreciseTypes); got != want {
			t.Errorf("SQLToGo(%q, PreciseTypes) = %q, want %q", n, got, want)
		}
	}
}
