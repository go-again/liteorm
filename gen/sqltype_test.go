package gen

import "testing"

func TestSQLToGoWholeTypeNames(t *testing.T) {
	cases := []struct{ sqlType, want string }{
		// Integer types keep int64, whatever the width, length or modifier.
		{"int", "int64"}, {"integer", "int64"}, {"bigint", "int64"}, {"smallint", "int64"},
		{"tinyint(1)", "int64"}, {"int unsigned", "int64"}, {"INT(11) UNSIGNED", "int64"},
		{"unsigned big int", "int64"}, {"int4", "int64"}, {"bigserial", "int64"},
		// Names that merely contain "int" (or "date", "bit") are not integers.
		{"interval", "string"}, {"interval day to second", "string"}, {"point", "string"},
		{"multipoint", "string"}, {"int4range", "string"}, {"int8range", "string"},
		{"daterange", "string"}, {"bit varying", "string"}, {"varbit", "string"},
		// Arrays, by suffix, keyword or Postgres element udt_name.
		{"integer[]", "string"}, {"double precision[]", "string"}, {"_int4", "string"},
		{"integer array", "string"},
		{"json", "string"}, {"jsonb", "string"}, {"uuid", "string"},
		// Lengths and precisions are dropped before matching.
		{"varchar(255)", "string"}, {"nvarchar(max)", "string"}, {"numeric(10,2)", "float64"},
		{"varbinary(max)", "[]byte"}, {"datetime2(7)", "time.Time"},
		{"timestamp(3) without time zone", "time.Time"}, {"bit(1)", "bool"},
		{"varchar(10) binary", "string"},
	}
	for _, c := range cases {
		if got := sqlToGo(c.sqlType); got != c.want {
			t.Errorf("sqlToGo(%q) = %q, want %q", c.sqlType, got, c.want)
		}
	}
}
