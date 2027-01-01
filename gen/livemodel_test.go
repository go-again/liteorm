package gen

import (
	"bytes"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/livetable"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// liveColumn is a column of a table in a test: its name, the Go type of its field, the type
// that the database has for it, " numbered" and " DEFAULT …" after it (" DEFAULT value …" where the
// catalog has the value of the constant), and the one that LiteORM
// gives the field without a tag.
type liveColumn struct{ name, goType, live, plain string }

// liveModel returns the model of a table "items" with the columns and indexes on d, whose key
// is its first column, as FromDB makes it but for the comparison with the table.
func liveModel(d dialect.Dialect, columns []liveColumn, live ...livetable.Index) Model {
	m := Model{GoName: "Item", Table: "items", keys: map[string]bool{columns[0].name: true}}
	var names Idents
	info, types, defaults := map[string]orm.ColumnInfo{}, map[string]liveType{}, map[string]liveDefault{}
	fit := livetable.Fit{Columns: map[string]livetable.Column{}}
	for i, c := range columns {
		typ, def, hasDefault := strings.Cut(c.live, " DEFAULT ")
		typ, generates := strings.CutSuffix(typ, " numbered")
		column := orm.ColumnInfo{NotNull: !strings.HasPrefix(c.goType, "*")}
		if value, isValue := strings.CutPrefix(def, "value "); hasDefault {
			defaults[c.name] = liveDefault{value, isValue}
		}
		m.Fields = append(m.Fields, Field{GoName: names.Unique(GoName(c.name)), Column: c.name, GoType: c.goType})
		info[c.name] = column
		types[c.name] = liveType{d.(describer).SpellType(typ), generates}
		fit.Columns[c.name] = livetable.Column{Type: c.plain, AutoIncrement: i == 0 && c.goType == "int64" && generates}
	}
	m.addColumns(d, types, info, defaults)
	m.addIndexes(d, live, info)
	m.addTypes(d, types, fit)
	return m
}

func liveIndex(name string, unique bool, columns ...string) livetable.Index {
	ix := livetable.Index{Name: name, Unique: unique, Desc: make([]bool, len(columns)), Prefix: make([]int, len(columns))}
	for i, c := range columns {
		c, ix.Desc[i] = strings.CutSuffix(c, " desc")
		ix.Columns = append(ix.Columns, c)
	}
	return ix
}

func with(ix livetable.Index, change func(*livetable.Index)) livetable.Index {
	change(&ix)
	return ix
}

// TestLiveModelGolden pins the tags and the comments of a model on each dialect.
func TestLiveModelGolden(t *testing.T) {
	where := func(s string) func(*livetable.Index) { return func(ix *livetable.Index) { ix.Where = s } }
	nulls := func(opts ...scan.IndexOptKey) func(*livetable.Index) {
		return func(ix *livetable.Index) { ix.Nulls = opts }
	}
	constraint := func(ix *livetable.Index) { ix.Constraint = true }
	for _, c := range []struct {
		d       dialect.Dialect
		columns []liveColumn
		indexes []livetable.Index
	}{
		{sqlgen.SQLite, []liveColumn{
			{"id", "int64", "INTEGER numbered", "INTEGER"}, {"name", "string", "VARCHAR(20) DEFAULT 'a, `b`'", "TEXT"}, {"price", "*float64", "DECIMAL( 10, 2 )", "REAL"}, {"note", "*string", "TEXT", "TEXT"},
			{"any", "*string", "", "TEXT"}, {"odd", "*string", `my"type DEFAULT 'x'`, "TEXT"}, {"generic", "*string", "string", "TEXT"},
		}, []livetable.Index{
			with(liveIndex("sqlite_autoindex_items_1", true, "name", "price"), constraint), liveIndex("ux_items_name", true, "name"),
			with(liveIndex("sqlite_autoindex_items_2", true, "name"), constraint), with(liveIndex("some", false, "note desc"), where("price > 0 AND note <> 'a;b,c'")),
			with(liveIndex("keyed", false, "id"), where("price > 0")), liveIndex("key, name", false, "id", "name"),
		}},
		{sqlgen.Postgres, []liveColumn{
			{"id", "int64", "integer numbered", "BIGSERIAL"}, {"name", "string", "character varying(20)", "TEXT"}, {"price", "*string", "numeric(10,2)", "TEXT"}, {"at", "time.Time", "timestamp(3) with time zone", "TIMESTAMPTZ"},
			{"raw", "[]byte", "bytea", "BYTEA"}, {"mood", "string", `"Mood"`, "TEXT"}, {"type", "string", "text DEFAULT 'a;b'::text", "TEXT"}, {"note", "*string", "text", "TEXT"}, {"due", "*time.Time", "timestamp with time zone DEFAULT now()", "TIMESTAMPTZ"},
		}, []livetable.Index{
			liveIndex("ix_raw", false, "raw"), liveIndex("ix_pair", false, "type", "name desc"), liveIndex("UX_Pair", true, "name", "at"), liveIndex("ux_pair", true, "name"),
			with(liveIndex("lowered", false, "(lower(name))"), func(ix *livetable.Index) {
				ix.Unlike = "it has an expression in its key: lower(name)\n\x01"
			}),
			liveIndex("desc", false, "name"), liveIndex("odd, na`me:x;y", false, "type"), liveIndex(`back\`, false, "type"), liveIndex(" space", false, "type"), liveIndex("length=3", false, "mood"), liveIndex(`a\,b`, false, "mood"),
			with(liveIndex("back", false, "mood"), where(`mood <> '\,'`)),
			with(liveIndex("ix_nulls", false, "note", "due desc", "raw"), nulls(scan.IndexOptNullsLast, scan.IndexOptNullsFirst, scan.IndexOptNullsLast)),
			with(liveIndex("ix_own", false, "note", "due desc", "name desc"), nulls(scan.IndexOptNullsFirst, scan.IndexOptNullsLast, scan.IndexOptNullsFirst)),
			with(liveIndex("ix_some", false, "due desc", "type"), func(ix *livetable.Index) {
				ix.Where, ix.Nulls = "note IS NULL", []scan.IndexOptKey{scan.IndexOptNullsFirst, scan.IndexOptNullsFirst}
			}),
		}},
		{sqlgen.MySQL, []liveColumn{
			{"id", "int64", "bigint(20) DEFAULT 0", "BIGINT"}, {"name", "string", "varchar(255)", "VARCHAR(255)"}, {"kind", "*string", "enum('a','it''s, B')", "VARCHAR(255)"}, {"body", "*string", "longtext", "LONGTEXT"}, {"on", "*bool", "tinyint(1) DEFAULT value 1", "TINYINT(1)"}, {"n", "int64", "int(10) unsigned", "BIGINT"},
		}, []livetable.Index{
			with(liveIndex("keyed, too", false, "id", "n"), func(*livetable.Index) {}), with(liveIndex("ix_body", false, "body", "name desc"), func(ix *livetable.Index) { ix.Prefix[0] = 20 }), liveIndex("a,b", true, "kind"),
		}},
		{sqlgen.MSSQL, []liveColumn{
			{"id", "int64", "int DEFAULT (NEXT VALUE FOR [ids])", "BIGINT"}, {"name", "string", "varchar(20)", "NVARCHAR(255)"}, {"note", "*string", "nvarchar(max) DEFAULT (N'(none)')", "NVARCHAR(MAX)"}, {"email", "*string", "nvarchar(255)", "NVARCHAR(255)"}, {"code", "string", "[dbo].[code]", "NVARCHAR(255)"}, {"qty", "*int64", "bigint DEFAULT ((1))", "BIGINT"}, {"version", "[]byte", "timestamp", "VARBINARY(MAX)"},
		}, []livetable.Index{
			with(liveIndex("live", true, "email", "name"), where("([email] IS NOT NULL)")), with(liveIndex("one", true, "email"), where("([email] IS NOT NULL)")), liveIndex("plain", false, "email"), with(liveIndex("other", true, "qty"), where("([qty] IS NOT NULL)")),
		}},
	} {
		m := liveModel(c.d, c.columns, c.indexes...)
		var b, again bytes.Buffer
		if err := WriteModels(&b, "db", m); err != nil {
			t.Fatal(err)
		}
		checkGolden(t, "live_"+c.d.Name()+".golden", b.Bytes())
		if _, err := parser.ParseFile(token.NewFileSet(), "", b.Bytes(), 0); err != nil {
			t.Error(err)
		}
		if err := WriteModels(&again, "db", liveModel(c.d, c.columns, c.indexes...)); err != nil || again.String() != b.String() {
			t.Errorf("%s: a second run wrote something else: %v", c.d.Name(), err)
		}

		// The tags read back as the indexes and the types they are made of.
		typ, err := m.structType()
		if err != nil {
			t.Fatal(err)
		}
		s, err := orm.SchemaOfType(typ)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range m.Fields {
			if _, got, ok := scan.StorageTypeOf(c.d, typ, f.Column); !ok || got != m.sqlTypes[f.Column] {
				t.Errorf("%s: the field on %s declares the type %q, want %q", c.d.Name(), f.Column, got, m.sqlTypes[f.Column])
			}
		}
		if len(s.Indexes) != len(m.indexes) {
			t.Errorf("%s: the tags declare %d indexes, want %d", c.d.Name(), len(s.Indexes), len(m.indexes))
		}
		for _, want := range m.indexes {
			i := slices.IndexFunc(s.Indexes, func(ix orm.Index) bool { return ix.Name == want.name })
			if i < 0 {
				t.Errorf("%s: the tags declare no index %q", c.d.Name(), want.name)
				continue
			}
			ix := s.Indexes[i]
			desc, prefix := ix.Desc, ix.PrefixLengths
			if desc == nil {
				desc = make([]bool, len(ix.Columns))
			}
			if prefix == nil {
				prefix = make([]int, len(ix.Columns))
			}
			if !slices.Equal(ix.Columns, want.Columns) || !slices.Equal(desc, want.Desc) || !slices.Equal(prefix, want.Prefix) || ix.Unique != want.Unique || ix.Where != want.Where {
				t.Errorf("%s: the tags declare %+v, want %+v", c.d.Name(), ix, want)
			}
		}
	}
}

// TestLiveModelWithoutField: an index of a column whose field a program took out of the model
// leaves no tag, which would declare an index of the other columns, but a comment.
func TestLiveModelWithoutField(t *testing.T) {
	m := liveModel(sqlgen.Postgres, []liveColumn{{"id", "int64", "bigint numbered", "BIGSERIAL"}, {"a", "int64", "bigint", "BIGINT"}, {"b", "int64", "bigint", "BIGINT"}}, liveIndex("pair", true, "a", "b"), liveIndex("one", false, "a"))
	m.Fields = slices.Delete(m.Fields, 2, 3)
	var b bytes.Buffer
	if err := WriteModels(&b, "db", m); err != nil {
		t.Fatal(err)
	}
	if src := b.String(); !strings.Contains(src, "//   - index pair: the model has no field for its column b\n") || !strings.Contains(src, "`orm:\"a,notnull,index:one\"`") {
		t.Error(src)
	}
}

// TestLiveModelForgets: a model that can't say what its table has keeps the types that its
// fields need to bind their values, and says so.
func TestLiveModelForgets(t *testing.T) {
	m := liveModel(sqlgen.MSSQL, []liveColumn{{"id", "int64", "int numbered", "BIGINT"}, {"code", "string", "char(3)", "NVARCHAR(255)"}}, liveIndex("one", true, "code"))
	bound := map[string]string{"code": "char(3)"}
	m.forget(bound)
	m.problem = "orm: it won't do"
	if !maps.Equal(m.sqlTypes, bound) || m.tag(m.Fields[0]) != `db:"id,pk"` || m.tag(m.Fields[1]) != `orm:"code,type:char(3),notnull"` || !slices.Equal(m.notes(), []string{"its types and indexes: orm: it won't do"}) {
		t.Errorf("%q, %q, %q", m.tag(m.Fields[0]), m.tag(m.Fields[1]), m.notes())
	}
}
