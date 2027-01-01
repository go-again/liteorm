package gen

import (
	"fmt"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// TestDefaultOption: the default of a column is an option of the tag where it is a plain
// constant, and both kinds of tag read it back as the same value.
func TestDefaultOption(t *testing.T) {
	const none = "no option"
	for _, c := range []struct {
		d                dialect.Dialect
		goType, typ, def string
		value            bool
		want             string
	}{
		{d: sqlgen.Postgres, goType: "int64", typ: "bigint", def: "'-1'::integer", want: "-1"},
		{d: sqlgen.Postgres, goType: "int64", typ: "integer", def: "('1.7'::numeric)::integer", want: none},
		{d: sqlgen.Postgres, goType: "int64", typ: "integer", def: "(1 + 2)", want: none},
		{d: sqlgen.Postgres, goType: "int64", typ: "integer", def: "(1) + (2)", want: none},
		{d: sqlgen.Postgres, goType: "float64", typ: "double precision", def: "('-1'::integer)::double precision", want: "-1"},
		{d: sqlgen.Postgres, goType: "float64", typ: "double precision", def: "(0.1)::real", want: none},
		{d: sqlgen.Postgres, goType: "float64", typ: "double precision", def: "'NaN'::double precision", want: none},
		{d: sqlgen.Postgres, goType: "bool", typ: "boolean", def: "true", want: "true"},
		{d: sqlgen.Postgres, goType: "bool", typ: "boolean", def: "is_on()", want: none},
		{d: sqlgen.Postgres, goType: "string", typ: "varchar(20)", def: "'a'::character varying", want: "a"},
		{d: sqlgen.Postgres, goType: "string", typ: "text", def: "'abc'::character varying(2)", want: none},
		{d: sqlgen.Postgres, goType: "string", typ: "text", def: "('a'::text || 'b'::text)", want: none},
		{d: sqlgen.Postgres, goType: "string", typ: "text", def: `E'a\\b'::text`, want: none},
		{d: sqlgen.Postgres, goType: "string", typ: "text", def: "CURRENT_USER", want: none},
		{d: sqlgen.Postgres, goType: "string", typ: `"Mood"`, def: `'so so'::"Mood"`, want: "so so"},
		{d: sqlgen.Postgres, goType: "string", typ: "text", def: "'a\nb'::text", want: none},
		{d: sqlgen.Postgres, goType: "time.Time", typ: "timestamptz", def: "now()", want: none},
		{d: sqlgen.Postgres, goType: "time.Time", typ: "date", def: "'2024-01-01'::date", want: none},
		{d: sqlgen.Postgres, goType: "[]byte", typ: "bytea", def: `'\x01'::bytea`, want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "1.50", want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "007", want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "99999999999999999999", want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "decimal(9,2)", def: "1.50", want: "1.50"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: `"word"`, want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "x'41'", want: none},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "'((('", want: "'((('"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "''", want: "''"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "'NULL'", want: "'NULL'"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "'a;b:c'", want: "a;b:c"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "'a`b'", want: "a`b"},
		{d: sqlgen.SQLite, goType: "string", typ: "text", def: "'(it''s)'", want: "'(it''s)'"},
		{d: sqlgen.SQLite, goType: "bool", typ: "boolean", def: "'true'", want: none},
		{d: sqlgen.SQLite, goType: "bool", typ: "boolean", def: "2", want: none},
		{d: sqlgen.SQLite, goType: "int64", typ: "int", def: "0x10", want: none},
		{d: sqlgen.MSSQL, goType: "int64", typ: "int", def: "((-5))", want: "-5"},
		{d: sqlgen.MSSQL, goType: "float64", typ: "float", def: "((1.0000000000000000e+000))", want: "1.0000000000000000e+000"},
		{d: sqlgen.MSSQL, goType: "string", typ: "nvarchar(20)", def: "(N'é')", want: "é"},
		{d: sqlgen.MSSQL, goType: "string", typ: "nvarchar(20)", def: "('é')", want: none},
		{d: sqlgen.MSSQL, goType: "string", typ: "nvarchar(20)", def: "(N' é')", want: none},
		{d: sqlgen.MSSQL, goType: "string", typ: "nvarchar(20)", def: "(NULL)", want: none},
		{d: sqlgen.MySQL, goType: "string", typ: "varchar(20)", def: "uuid()", want: none},
		{d: sqlgen.MySQL, goType: "string", typ: "varchar(20)", def: "uuid()", value: true, want: "'uuid()'"},
		{d: sqlgen.MySQL, goType: "string", typ: "varchar(20)", def: "'a'", value: true, want: "'''a'''"},
		{d: sqlgen.MySQL, goType: "string", typ: "varchar(20)", def: "", value: true, want: "''"},
		{d: sqlgen.MySQL, goType: "string", typ: "set('a','b')", def: "a,b", value: true, want: none},
		{d: sqlgen.MySQL, goType: "string", typ: "varchar(20)", def: "\xff", value: true, want: none},
		{d: sqlgen.MySQL, goType: "bool", typ: "bit(1)", def: "b'0'", value: true, want: "false"},
		{d: sqlgen.MySQL, goType: "uint64", typ: "bigint unsigned", def: "18446744073709551615", value: true, want: "18446744073709551615"},
	} {
		name := fmt.Sprintf("DEFAULT %s of a %s", c.def, c.typ)
		f := Field{GoName: "F", Column: "f", GoType: c.goType}
		got, ok := defaultOption(c.d.(describer), f, c.typ, liveDefault{c.def, c.value})
		if !ok {
			got = none
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if !ok {
			continue
		}
		for _, typ := range []string{"", "t(1,2)"} { // which needs a gorm tag
			m := Model{GoName: "M", Table: "m", Fields: []Field{f}, sqlTypes: map[string]string{"f": typ}, defaults: map[string]string{"f": got}}
			st, err := m.structType()
			if err != nil {
				t.Fatal(err)
			}
			s, err := orm.SchemaOfType(st)
			if err != nil {
				t.Fatal(err)
			}
			if s.Fields[0].Default != got {
				t.Errorf("%s: %s reads back as %q", name, m.tag(f), s.Fields[0].Default)
			}
			if scan.HasZeroDefaults(st) {
				t.Errorf("%s: an insert of %s stores the default for a zero value", name, m.tag(f))
			}
		}
	}
}
