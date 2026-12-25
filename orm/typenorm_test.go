package orm

import (
	"reflect"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// typeDialects maps the dialect names in the cases below to dialect values;
// "oracle" stands for a dialect without dialect.ColumnTypeCanonicalizer.
var typeDialects = map[string]dialect.Dialect{
	"postgres": sqlgen.Postgres, "mysql": sqlgen.MySQL, "mssql": sqlgen.MSSQL, "sqlite": sqlgen.SQLite,
	"oracle": struct{ dialect.Dialect }{},
}

// TestTypeNormalizerEquivalences: each pair is the emitted-DDL spelling vs the
// catalog spelling for the same logical type — they must NOT register as a change.
func TestTypeNormalizerEquivalences(t *testing.T) {
	cases := []struct{ dialect, emitted, introspected string }{
		// Postgres: serial introspects as its underlying int; tz/text spellings differ.
		{"postgres", "BIGSERIAL", "bigint"},
		{"postgres", "BIGINT", "bigint"},
		{"postgres", "TIMESTAMPTZ", "timestamp with time zone"},
		{"postgres", "DOUBLE PRECISION", "double precision"},
		{"postgres", "TEXT", "text"},
		{"postgres", "BYTEA", "bytea"},
		// MySQL: the catalog drops the display width.
		{"mysql", "BIGINT", "bigint"},
		{"mysql", "VARCHAR(255)", "varchar"},
		{"mysql", "TINYINT(1)", "tinyint"},
		{"mysql", "DATETIME", "datetime"},
		{"mysql", "DATETIME(6)", "datetime(6)"},
		{"mysql", "DATETIME(0)", "datetime"},
		{"mysql", "LONGBLOB", "longblob"},
		{"mysql", "MEDIUMTEXT", "longtext"},
		// MSSQL: (max)/width dropped.
		{"mssql", "NVARCHAR(255)", "nvarchar"},
		{"mssql", "VARBINARY(MAX)", "varbinary"},
		{"mssql", "BIGINT", "bigint"},
		{"mssql", "BIT", "bit"},
		// SQLite: declared types round-trip.
		{"sqlite", "INTEGER", "INTEGER"},
		{"sqlite", "TEXT", "TEXT"},
		{"sqlite", "TIMESTAMP", "TIMESTAMP"},
	}
	for _, c := range cases {
		if typeChanged(typeDialects[c.dialect], c.introspected, c.emitted) {
			t.Errorf("%s: %q vs %q wrongly flagged as a type change (false positive)", c.dialect, c.introspected, c.emitted)
		}
	}
}

// TestTypeNormalizerRealChanges: genuinely different types must register.
func TestTypeNormalizerRealChanges(t *testing.T) {
	cases := []struct{ dialect, from, to string }{
		{"postgres", "bigint", "TEXT"},
		{"postgres", "text", "BIGINT"},
		{"mysql", "bigint", "VARCHAR(255)"},
		{"mysql", "datetime", "DATETIME(6)"},
		{"mysql", "timestamp(3)", "TIMESTAMP(6)"},
		{"mysql", "blob", "LONGBLOB"},
		{"mysql", "mediumblob", "LONGBLOB"},
		{"mssql", "int", "NVARCHAR(255)"},
		{"sqlite", "INTEGER", "TEXT"},
	}
	for _, c := range cases {
		if !typeChanged(typeDialects[c.dialect], c.from, c.to) {
			t.Errorf("%s: %q -> %q should be a type change", c.dialect, c.from, c.to)
		}
	}
}

// TestTypeNormalizerConservative: an unrecognized type on either side yields no
// change (a missed change is safe; a false positive churns migrations).
func TestTypeNormalizerConservative(t *testing.T) {
	if typeChanged(typeDialects["postgres"], "some_custom_domain", "TEXT") {
		t.Error("an unknown DB type must be treated as no change")
	}
	if typeChanged(typeDialects["postgres"], "bigint", "CITEXT") {
		t.Error("an unknown model type must be treated as no change")
	}
	if typeChanged(typeDialects["oracle"], "NUMBER", "VARCHAR2") {
		t.Error("an unknown dialect must be treated as no change")
	}
}

// TestBinaryLengthIsNoChange: a binary column of another length is no change, though
// MySQL's type has another name without one. A BLOB type narrower than the field's is.
func TestBinaryLengthIsNoChange(t *testing.T) {
	type model struct {
		ID    int64
		Sized []byte `orm:"sized,size:16"`
		Large []byte `orm:"large,size:70000"`
		Free  []byte `orm:"free"`
		Typed []byte `orm:"typed,type:varbinary(16)"`
	}
	s, err := buildSchema(reflect.TypeFor[model]())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		dialect, column, live string
		want                  bool
	}{
		{"mysql", "sized", "varbinary(16)", false},
		{"mysql", "sized", "varbinary(8)", false},
		{"mysql", "sized", "longblob", false},
		{"mysql", "sized", "blob", true},
		{"mysql", "sized", "bigint", true},
		{"mysql", "large", "mediumblob", false},
		{"mysql", "large", "longblob", false},
		{"mysql", "large", "blob", true},
		{"mysql", "free", "longblob", false},
		{"mysql", "free", "varbinary(16)", false},
		{"mysql", "free", "blob", true},
		{"mysql", "typed", "varbinary(8)", false},
		{"mysql", "typed", "longblob", true},
		{"mssql", "sized", "varbinary", false},
		{"mssql", "sized", "bigint", true},
		{"postgres", "sized", "bytea", false},
		{"sqlite", "sized", "BLOB", false},
	} {
		if got := fieldTypeChanged(typeDialects[c.dialect], s.fieldByColumn(c.column), c.live); got != c.want {
			t.Errorf("%s: %s on a live %s: changed = %t, want %t", c.dialect, c.column, c.live, got, c.want)
		}
	}
}
