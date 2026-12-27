package gen

import (
	"bytes"
	"maps"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// declaredColumns are columns with the types SQL Server reports for them.
var declaredColumns = [][2]string{
	{"code", "varchar(20)"}, {"at", "datetime"}, {"small", "smalldatetime"}, {"fixed", "char(6)"},
	{"body", "varchar(max)"}, {"unique", "varchar(5)"}, {"a:b", "char(1)"}, {"first name", "varchar(9)"},
	{"at2", "datetime2"}, {"atz", "datetimeoffset"}, {"day", "date"}, {"clock", "time"}, {"wide", "nvarchar"}, {"old", "text"}, {"n", "int"}, {"bare", "varchar"},
}

func declaredModel(t *testing.T, d dialect.Dialect) Model {
	t.Helper()
	m := Model{GoName: "Row", Table: "rows"}
	for _, c := range declaredColumns {
		m.Fields = append(m.Fields, Field{GoName: GoName(c[0]), Column: c[0], GoType: GoType(c[1], CoarseTypes)})
		if typ := declaredType(d, c[1]); typ != "" {
			if m.sqlTypes == nil {
				m.sqlTypes = map[string]string{}
			}
			m.sqlTypes[c[0]] = typ
		}
	}
	m.keys = map[string]bool{"code": true}
	return m
}

// TestWriteModelsDeclaresTypes: the field of a SQL Server column a value is not
// sent to in its own type declares that type, every tag names its column, and
// the same types on another dialect give plain db tags.
func TestWriteModelsDeclaresTypes(t *testing.T) {
	m := declaredModel(t, sqlgen.MSSQL)
	var buf bytes.Buffer
	if err := WriteModels(&buf, "models", m); err != nil {
		t.Fatal(err)
	}
	src := buf.String()
	for _, want := range []string{
		"`orm:\"code,pk,type:varchar(20)\"`", "`orm:\"at,type:datetime\"`", "`orm:\"small,type:smalldatetime\"`", "`orm:\"fixed,type:char(6)\"`",
		"`orm:\"body,type:varchar(max)\"`", "`orm:\"column:unique,type:varchar(5)\"`", "`orm:\"column:a:b,type:char(1)\"`", "`orm:\"first name,type:varchar(9)\"`",
		"`db:\"at2\"`", "`orm:\"atz,type:datetimeoffset\"`", "`orm:\"day,type:date\"`", "`orm:\"clock,type:time\"`", "`db:\"wide\"`", "`db:\"old\"`", "`db:\"n\"`", "`db:\"bare\"`",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("output has no %s:\n%s", want, src)
		}
	}
	compileModule(t, map[string]string{"models.go": src})

	for i, f := range m.Fields {
		sf := reflect.StructField{Name: f.GoName, Type: reflect.TypeFor[string](), Tag: reflect.StructTag(m.tag(f))}
		ci, err := scan.ResolveColumn(sf)
		if err != nil || ci.Name != declaredColumns[i][0] {
			t.Errorf("%s names column %q, %v; want %q", sf.Tag, ci.Name, err, declaredColumns[i][0])
		}
	}

	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.MySQL} {
		if got := declaredModel(t, d).sqlTypes; got != nil {
			t.Errorf("%s declares %v", d.Name(), got)
		}
	}
	if got := declaredModel(t, sqlgen.SQLite).sqlTypes; !maps.Equal(got, map[string]string{"day": "date"}) {
		t.Errorf("sqlite declares %v, want the date", got)
	}
}
