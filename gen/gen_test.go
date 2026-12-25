package gen

import (
	"bytes"
	"context"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type genOrder struct{ ID int64 }

type genUser struct {
	ID        int64
	Name      string
	Email     string `db:"email_addr"`
	Active    bool
	CreatedAt time.Time
	Orders    []genOrder // relation — skipped
	Ignore    string     `db:"-"`
}

func (genUser) TableName() string { return "users" }

func TestFromType(t *testing.T) {
	m := FromType[genUser]()
	if m.GoName != "genUser" || m.Table != "users" {
		t.Fatalf("model = %s/%s", m.GoName, m.Table)
	}
	want := []Field{
		{"ID", "id", "int64"},
		{"Name", "name", "string"},
		{"Email", "email_addr", "string"},
		{"Active", "active", "bool"},
		{"CreatedAt", "created_at", "time.Time"},
	}
	if len(m.Fields) != len(want) {
		t.Fatalf("fields = %+v", m.Fields)
	}
	for i, f := range m.Fields {
		if f != want[i] {
			t.Errorf("field %d = %+v, want %+v", i, f, want[i])
		}
	}
}

func TestWriteColumnsValidAndTyped(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteColumns(&buf, "models", FromType[genUser]()); err != nil {
		t.Fatalf("WriteColumns (also validates the Go is gofmt-parseable): %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"package models",
		`"liteorm.org/query"`,
		"genUserColumns = struct {",
		"query.Column[time.Time]",
		`query.Col[string]("email_addr")`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated code missing %q\n---\n%s", want, out)
		}
	}
}

func TestWriteModelsValid(t *testing.T) {
	m := Model{GoName: "Account", Table: "accounts", Fields: []Field{
		{"ID", "id", "int64"}, {"Name", "name", "string"},
	}}
	var buf bytes.Buffer
	if err := WriteModels(&buf, "models", m); err != nil {
		t.Fatalf("WriteModels: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"type Account struct {", "func (Account) TableName() string", "AccountColumns"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n---\n%s", want, out)
		}
	}
}

func TestGoName(t *testing.T) {
	cases := map[string]string{"user_id": "UserID", "created_at": "CreatedAt", "users": "Users", "id": "ID", "api_url": "APIURL"}
	for in, want := range cases {
		if got := GoName(in); got != want {
			t.Errorf("GoName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSQLToGo(t *testing.T) {
	cases := []struct{ sqlType, want string }{
		{"bigint", "int64"}, {"integer", "int64"}, {"character varying", "string"},
		{"text", "string"}, {"timestamp with time zone", "time.Time"}, {"datetime2", "time.Time"},
		{"bit", "bool"}, {"boolean", "bool"}, {"double precision", "float64"}, {"bytea", "[]byte"},
	}
	for _, c := range cases {
		if got := SQLToGo(c.sqlType, CoarseTypes); got != c.want {
			t.Errorf("SQLToGo(%q, CoarseTypes) = %q, want %q", c.sqlType, got, c.want)
		}
	}
}

// Distinct columns whose Go names coincide (user_id, user.id → UserID) get
// distinct fields, each keeping its own column; tables likewise get distinct
// model names, and the generated models compile.
func TestFromDBUniqueFieldNames(t *testing.T) {
	sess := &catalogSession{tables: map[string][][2]string{
		"accounts":      {{"id", "INTEGER"}, {"user_id", "INTEGER"}, {"user.id", "TEXT"}, {"_", "TEXT"}, {"col", "TEXT"}},
		"user_accounts": {{"id", "INTEGER"}},
		"user.accounts": {{"id", "INTEGER"}},
	}}
	models, err := FromDB(context.Background(), sess, "accounts")
	if err != nil {
		t.Fatal(err)
	}
	want := []Field{
		{"ID", "id", "int64"}, {"UserID", "user_id", "int64"}, {"UserID2", "user.id", "string"},
		{"Col", "_", "string"}, {"Col2", "col", "string"},
	}
	if !slices.Equal(models[0].Fields, want) {
		t.Errorf("fields = %+v, want %+v", models[0].Fields, want)
	}
	if models, err = FromDB(context.Background(), sess, "accounts", "user_accounts", "user.accounts"); err != nil {
		t.Fatal(err)
	}
	if got := []string{models[1].GoName, models[2].GoName}; !slices.Equal(got, []string{"UserAccounts", "UserAccounts2"}) {
		t.Errorf("model names = %q, want distinct names for user_accounts and user.accounts", got)
	}

	var buf bytes.Buffer
	if err := WriteModels(&buf, "models", models...); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"UserID  int64  `db:\"user_id\"`", "UserID2 string `db:\"user.id\"`"} {
		if !strings.Contains(buf.String(), w) {
			t.Errorf("generated source missing %s\n%s", w, buf.String())
		}
	}
	compiles(t, buf.Bytes())
}

// compiles builds src as the only file of a throwaway module that requires the
// liteorm root, failing t if it doesn't compile.
func compiles(t *testing.T, src []byte) {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	root, err := filepath.Abs(filepath.Join(filepath.Dir(thisFile), ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "models.go"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	gomod := "module gen_compile_test\n\ngo 1.26.0\n\nrequire liteorm.org v0.0.0\n\nreplace liteorm.org => " + root + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated code does not compile: %v\n%s\n--- source ---\n%s", err, out, src)
	}
}

type genAddr struct {
	Line string
	City string
}

type genCodecModel struct {
	ID     int64
	Attrs  map[string]any         `orm:"attrs,codec:json"`
	Tags   []string               `orm:"tags,codec:json"`
	Addr   genAddr                `orm:"addr,codec:json"`
	Home   *genAddr               `orm:"home,codec:json"`
	Link   url.URL                `orm:"link,codec:json"`
	Stamps map[string][]time.Time `gorm:"serializer:json"`
	Name   string
}

// A field of non-scalar type (a codec field) gets its Go type expression,
// qualified by package name. WriteColumns imports each package named, or drops
// the qualifier of the output package, so the columns it emits compile.
func TestFromTypeCodecFields(t *testing.T) {
	m := FromType[genCodecModel]()
	got := map[string]string{}
	for _, f := range m.Fields {
		got[f.GoName] = f.GoType
	}
	want := map[string]string{
		"ID": "int64", "Attrs": "map[string]any", "Tags": "[]string", "Addr": "gen.genAddr",
		"Home": "gen.genAddr", "Link": "url.URL", "Stamps": "map[string][]time.Time", "Name": "string",
	}
	if !maps.Equal(got, want) {
		t.Errorf("GoTypes = %v, want %v", got, want)
	}
	var buf bytes.Buffer
	if err := WriteColumns(&buf, "gen", m); err != nil {
		t.Fatal(err)
	}
	for _, imp := range []string{`"net/url"`, `"time"`} {
		if !strings.Contains(buf.String(), imp) {
			t.Errorf("generated source does not import %s:\n%s", imp, buf.String())
		}
	}
	compileModule(t, map[string]string{
		"columns.go": buf.String(),
		"model.go":   "package gen\n\ntype genAddr struct{ Line, City string }\n",
	})
}

type shadowBase struct {
	ID   int64
	Kind int
}

type shadowing struct {
	shadowBase
	Kind string
}

// A field that hides one of an embedded struct is the column, and gives it its type.
func TestFromTypeShadowedField(t *testing.T) {
	var got []string
	for _, f := range FromType[shadowing]().Fields {
		got = append(got, f.GoName+" "+f.Column+" "+f.GoType)
	}
	if want := []string{"ID id int64", "Kind kind string"}; !slices.Equal(got, want) {
		t.Errorf("fields %q, want %q", got, want)
	}
}
