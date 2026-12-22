package gen

import (
	"bytes"
	"context"
	"database/sql"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

type genPostal struct {
	City string
	Zip  string
}

type genBase struct {
	ID      int64
	Created int64
}

type genContact struct {
	genBase
	Name string
	Home genPostal `gorm:"embedded;embeddedPrefix:home_"`
	Work genPostal `orm:",embedded,embeddedprefix:work_"`
	Zip  string    `db:"zip"`
}

// Fields reached through two embeds of one struct type get the Go path of the
// embed (HomeCity, WorkCity), a field that clashes with one of them too, and
// the generated columns compile.
func TestWriteColumnsRepeatedEmbeds(t *testing.T) {
	m := FromType[genContact]()
	var got []string
	for _, f := range m.Fields {
		got = append(got, f.GoName+"="+f.Column)
	}
	want := []string{"ID=id", "Created=created", "Name=name", "HomeCity=home_city", "HomeZip=home_zip", "WorkCity=work_city", "WorkZip=work_zip", "Zip=zip"}
	if !slices.Equal(got, want) {
		t.Errorf("fields = %q\nwant     %q", got, want)
	}
	var buf bytes.Buffer
	if err := WriteColumns(&buf, "gen", m); err != nil {
		t.Fatal(err)
	}
	compileModule(t, map[string]string{"columns.go": buf.String()})
}

type genClash struct {
	A     struct{ X int64 } `orm:",embedded,embeddedprefix:a_"`
	B     genPostal         `orm:",embedded,embeddedprefix:b_"`
	C     genPostal         `orm:",embedded,embeddedprefix:c_"`
	BCity string            `db:"bcity"`
}

// A field whose Go path still clashes takes a numeric suffix; the names stay
// unique.
func TestFromTypeUniqueNames(t *testing.T) {
	m := FromType[genClash]()
	var names []string
	for _, f := range m.Fields {
		names = append(names, f.GoName)
	}
	if want := []string{"X", "BCity", "BZip", "CCity", "CZip", "BCity2"}; !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}
}

// fullCatalog is a catalogSession that also answers the rich column query with
// each column's nullability and primary-key position.
type fullCatalog struct {
	catalogSession
	meta map[string]map[string][2]int64 // table → column → (notnull, pk position)
}

func (s *fullCatalog) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	ci := sqlgen.SQLite.(dialect.ColumnIntrospector)
	for table, cols := range s.tables {
		if query == ci.ColumnsFullQuery(table) {
			rows := &fullRows{}
			for _, c := range cols {
				m := s.meta[table][c[0]]
				rows.rows = append(rows.rows, []any{c[0], c[1], m[0], sql.NullString{}, m[1]})
			}
			return rows, nil
		}
	}
	return s.catalogSession.QueryContext(ctx, query, args...)
}

type fullRows struct {
	rows [][]any
	i    int
}

func (r *fullRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *fullRows) Scan(dest ...any) error {
	for k, d := range dest {
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(r.rows[r.i-1][k]))
	}
	return nil
}
func (r *fullRows) Columns() ([]string, error) { return nil, nil }
func (r *fullRows) Close() error               { return nil }
func (r *fullRows) Err() error                 { return nil }
func (r *fullRows) Values() ([]any, error)     { return r.rows[r.i-1], nil }

// WriteModels keeps a column named table_name apart from the TableName method,
// maps a nullable column to a pointer, tags the primary-key columns, and the
// output compiles and declares the key orm reads.
func TestWriteModelsKeysNullabilityAndTableName(t *testing.T) {
	sess := &fullCatalog{
		catalogSession: catalogSession{tables: map[string][][2]string{
			"catalog_entries": {{"schema_name", "TEXT"}, {"table_name", "TEXT"}, {"rows", "INTEGER"}, {"note", "TEXT"}, {"seen", "DATETIME"}, {"blob", "BLOB"}},
			"plain":           {{"id", "INTEGER"}, {"name", "TEXT"}},
		}},
		meta: map[string]map[string][2]int64{
			"catalog_entries": {"schema_name": {1, 1}, "table_name": {1, 2}, "rows": {1, 0}, "note": {0, 0}, "seen": {0, 0}, "blob": {0, 0}},
			"plain":           {"id": {0, 1}, "name": {1, 0}},
		},
	}
	models, err := FromDB(context.Background(), sess, "catalog_entries", "plain")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteModels(&buf, "models", models...); err != nil {
		t.Fatal(err)
	}
	src := buf.String()
	for _, want := range []string{
		"SchemaName string     `db:\"schema_name,pk\"`",
		"TableName2 string     `db:\"table_name,pk\"`",
		"Rows       int64      `db:\"rows\"`",
		"Note       *string    `db:\"note\"`",
		"Seen       *time.Time `db:\"seen\"`",
		"Blob       []byte     `db:\"blob\"`",
		"TableName2 query.Column[string]",
		"Note       query.Column[string]",
		"ID   int64  `db:\"id,pk\"`", // a key column is never a pointer, though SQLite reports it nullable
		"func (CatalogEntries) TableName() string",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated source missing %s\n%s", want, src)
		}
	}
	compileModule(t, map[string]string{"models.go": src})

	// The key orm reads from the generated tags is the table's.
	fields := []reflect.StructField{}
	for _, f := range models[0].Fields {
		typ := map[string]reflect.Type{"string": reflect.TypeFor[string](), "*string": reflect.TypeFor[*string](), "int64": reflect.TypeFor[int64](),
			"*time.Time": reflect.TypeFor[*int64](), "[]byte": reflect.TypeFor[[]byte]()}[f.GoType]
		fields = append(fields, reflect.StructField{Name: f.GoName, Type: typ, Tag: reflect.StructTag(`db:"` + models[0].dbTag(f) + `"`)})
	}
	s, err := orm.SchemaOfType(reflect.StructOf(fields))
	if err != nil {
		t.Fatal(err)
	}
	var pks []string
	for _, f := range s.PKs {
		pks = append(pks, f.Column)
	}
	if !slices.Equal(pks, []string{"schema_name", "table_name"}) {
		t.Errorf("orm key = %q, want schema_name, table_name", pks)
	}
}

// A hand-built model with a field named TableName is an error for WriteModels,
// not source that fails to build.
func TestWriteModelsRejectsTableNameField(t *testing.T) {
	m := Model{GoName: "T", Table: "t", Fields: []Field{{"TableName", "table_name", "string"}}}
	var buf bytes.Buffer
	err := WriteModels(&buf, "models", m)
	if err == nil || !strings.Contains(err.Error(), "TableName") || buf.Len() != 0 {
		t.Fatalf("WriteModels = %v (wrote %d bytes), want an error naming TableName and nothing written", err, buf.Len())
	}
}

func TestGoNameIdentifiers(t *testing.T) {
	cases := map[string]string{
		"user_id": "UserID", "created_at": "CreatedAt", "api_url": "APIURL",
		"2fa": "Col2fa", "1st_col": "Col1stCol", "first-name": "FirstName", "a$b": "AB", "a/b": "AB",
		"éclat": "Éclat", "über_größe": "ÜberGröße", "日本": "Col日本", "": "Col", "_": "Col", "--": "Col",
		"Ab C.d": "AbCD", "x\xffy": "XY",
	}
	for in, want := range cases {
		got := GoName(in)
		if got != want {
			t.Errorf("GoName(%q) = %q, want %q", in, got, want)
		}
		if !token.IsIdentifier(got) || !token.IsExported(got) {
			t.Errorf("GoName(%q) = %q is not an exported Go identifier", in, got)
		}
	}
}

// Odd column and table names still give a model that compiles; names that
// coincide after conversion stay distinct.
func TestWriteModelsOddNames(t *testing.T) {
	sess := &catalogSession{tables: map[string][][2]string{
		"2fa-codes": {{"2fa", "TEXT"}, {"first-name", "TEXT"}, {"first_name", "TEXT"}, {"éclat", "TEXT"}, {"日本", "TEXT"}, {"a/b", "TEXT"}},
	}}
	models, err := FromDB(context.Background(), sess, "2fa-codes")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range models[0].Fields {
		names = append(names, f.GoName)
	}
	if want := []string{"Col2fa", "FirstName", "FirstName2", "Éclat", "Col日本", "AB"}; models[0].GoName != "Col2faCodes" || !slices.Equal(names, want) {
		t.Errorf("model %s fields %q, want Col2faCodes %q", models[0].GoName, names, want)
	}
	var buf bytes.Buffer
	if err := WriteModels(&buf, "models", models...); err != nil {
		t.Fatal(err)
	}
	compileModule(t, map[string]string{"models.go": buf.String()})
}

// Two models of one Go name would declare the same identifiers twice: an error,
// not a file that fails to build.
func TestWriteColumnsRejectsDuplicateDeclarations(t *testing.T) {
	m := Model{GoName: "A", Table: "a", Fields: []Field{{"X", "x", "int64"}}}
	for name, models := range map[string][]Model{
		"two models":   {m, m},
		"two fields":   {{GoName: "B", Table: "b", Fields: []Field{{"X", "x", "int64"}, {"X", "x2", "int64"}}}},
		"invalid name": {{GoName: "C", Table: "c", Fields: []Field{{"2x", "x", "int64"}}}},
	} {
		var buf bytes.Buffer
		if err := WriteColumns(&buf, "models", models...); err == nil || buf.Len() != 0 {
			t.Errorf("%s: WriteColumns = %v (wrote %d bytes), want an error and nothing written", name, err, buf.Len())
		}
	}
}

// A column a db tag can't name is an error for WriteModels, never a tag that
// names another column or adds an option. WriteColumns has no tags and takes it.
func TestWriteModelsRejectsUntaggableColumns(t *testing.T) {
	for _, col := range []string{"x,pk", "a`b", " a", "-", ""} {
		m := Model{GoName: "Odd", Table: "odd", Fields: []Field{{GoName: "X", Column: col, GoType: "string"}}}
		var buf bytes.Buffer
		err := WriteModels(&buf, "models", m)
		if err == nil || !strings.Contains(err.Error(), strconv.Quote(col)) || buf.Len() != 0 {
			t.Errorf("WriteModels with column %q = %v (wrote %d bytes), want an error naming it", col, err, buf.Len())
		}
		if err := WriteColumns(&buf, "models", m); err != nil {
			t.Errorf("WriteColumns with column %q = %v", col, err)
		}
	}
}
