package gen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"liteorm.org/orm"
)

func TestPortGormContent(t *testing.T) {
	cases := []struct {
		field, gorm string
		soft        bool
		want        string
	}{
		{"Email", "column:email;unique", false, "email,unique"},
		{"ID", "primaryKey;autoIncrement", false, "id,pk,autoincrement"},
		{"Name", "not null;size:255;default:anon", false, "name,notnull,size:255,default:anon"},
		{"Bio", "->:false", false, "bio,readonly"},
		{"Secret", "<-:false", false, "secret,writeonly"},
		{"Roles", "many2many:user_roles", false, "roles,m2m:user_roles"},
		{"Company", "foreignKey:CompanyID;references:ID", false, "company,fk:CompanyID,references:ID"},
		{"Slug", "uniqueIndex;index:idx_slug", false, "slug,unique,index:idx_slug"},
		{"FileType", "index:idx_cv_file", false, "file_type,index:idx_cv_file"},
		{"P1", "index:idx_prio,priority:2", false, "p1,index:idx_prio:2"},
		{"A", "uniqueIndex:idx_a_b", false, "a,uniqueindex:idx_a_b"},
		{"B", "uniqueIndex:idx_a_b,priority:1,sort:asc", false, "b,uniqueindex:idx_a_b:1"},
		{"Code", "index:,unique", false, "code,unique"},
		{"Owner", "index:idx_a;index:idx_b,class:UNIQUE", false, "owner,index:idx_a,uniqueindex:idx_b"},
		{"Ignore", "-", false, "-"},
		{"DeletedAt", "", true, "deleted_at,soft_delete"},
		// a field whose gorm tag reduces to just the default column → no tag.
		{"Title", "column:title", false, "title"},
	}
	for _, c := range cases {
		got, _ := portGormContent(c.field, c.gorm, c.soft)
		if got != c.want {
			t.Errorf("portGormContent(%q, %q, %v) = %q, want %q", c.field, c.gorm, c.soft, got, c.want)
		}
	}
}

func TestPortGormIndexDropsUnsupportedOptions(t *testing.T) {
	got, notes := portGormContent("Name", "index:idx_n,where:deleted_at IS NULL,length:10", false)
	if got != "name,index:idx_n" {
		t.Errorf("ported = %q", got)
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "where:deleted_at IS NULL") {
		t.Errorf("notes = %v, want one per dropped index option", notes)
	}
}

func TestPortGormContentNotes(t *testing.T) {
	_, notes := portGormContent("X", "column:x;serializer:json;comment:hi", false)
	if len(notes) != 2 {
		t.Fatalf("expected 2 notes for unsupported keys, got %v", notes)
	}
}

const gormSource = `package models

import (
	"time"

	"gorm.io/gorm"
)

type User struct {
	ID        uint   ` + "`gorm:\"primaryKey\"`" + `
	Email     string ` + "`gorm:\"column:email;unique;not null\" json:\"email\"`" + `
	Name      string ` + "`gorm:\"size:255\"`" + `
	CreatedAt time.Time
	DeletedAt gorm.DeletedAt ` + "`gorm:\"index\"`" + `
	Roles     []Role ` + "`gorm:\"many2many:user_roles\"`" + `
}
`

func TestPortSource(t *testing.T) {
	out, notes, err := PortSource([]byte(gormSource))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)

	// The rewritten source must still be valid Go.
	if _, perr := parser.ParseFile(token.NewFileSet(), "", out, parser.ParseComments); perr != nil {
		t.Fatalf("ported source is not valid Go: %v\n%s", perr, s)
	}

	wants := []string{
		"`orm:\"id,pk\"`", // uint id → pk (autoincrement is implicit for int pk)
		"`orm:\"email,unique,notnull\" json:\"email\"`", // gorm→orm, json preserved
		"`orm:\"name,size:255\"`",
		"DeletedAt sql.NullTime",               // type rewritten
		"orm:\"deleted_at,index,soft_delete\"", // tag gains soft_delete
		"`orm:\"roles,m2m:user_roles\"`",
	}
	for _, w := range wants {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, s)
		}
	}
	// gorm tags should be gone.
	if strings.Contains(s, "gorm:") {
		t.Errorf("ported source still contains a gorm tag:\n%s", s)
	}
	// a note about the DeletedAt type rewrite.
	foundNote := false
	for _, n := range notes {
		if strings.Contains(n.Message, "gorm.DeletedAt") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Errorf("expected a note about gorm.DeletedAt, got %+v", notes)
	}
}

// A field whose index carries an option the orm tag can't express keeps its
// gorm tag rather than being ported to a different (stricter) index.
func TestPortSourceKeepsGormTagForInexpressibleIndex(t *testing.T) {
	src := []byte("package m\n\ntype Account struct {\n" +
		"\tID    int64\n" +
		"\tEmail string `gorm:\"uniqueIndex:idx_live_email,where:deleted_at IS NULL\" json:\"email\"`\n" +
		"\tName  string `gorm:\"index\"`\n" +
		"}\n")
	out, notes, err := PortSource(src)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if !strings.Contains(got, "`gorm:\"uniqueIndex:idx_live_email,where:deleted_at IS NULL\" json:\"email\"`") {
		t.Errorf("the Email tag was rewritten:\n%s", got)
	}
	if !strings.Contains(got, "`orm:\"name,index\"`") {
		t.Errorf("the Name tag should still be ported:\n%s", got)
	}
	found := false
	for _, n := range notes {
		if strings.Contains(n.Message, "kept the gorm tag on Email") {
			found = true
		}
	}
	if !found {
		t.Errorf("notes = %+v, want one explaining the kept gorm tag", notes)
	}
}

// A gorm index option the orm package doesn't honour (length, type, sort:desc,
// class other than UNIQUE, expression) is dropped with a note, so the ported
// model still resolves; only a field whose sole unportable option is where:
// keeps its gorm tag.
func TestPortSourceDropsOptionsOrmRejects(t *testing.T) {
	src := []byte("package m\n\ntype Account struct {\n" +
		"\tID    int64\n" +
		"\tName  string `gorm:\"index:idx_name,length:10\"`\n" +
		"\tCode  string `gorm:\"uniqueIndex:idx_code,sort:desc\"`\n" +
		"\tKind  string `gorm:\"index:idx_kind,type:btree\"`\n" +
		"\tText  string `gorm:\"index:idx_text,class:FULLTEXT\"`\n" +
		"\tLow   string `gorm:\"index:idx_low,expression:lower(low)\"`\n" +
		"\tMixed string `gorm:\"uniqueIndex:idx_mixed,where:mixed <> '',length:5\"`\n" +
		"\tLive  string `gorm:\"uniqueIndex:idx_live,where:live <> ''\"`\n" +
		"}\n")
	out, notes, err := PortSource(src)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "m.go", out, 0)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var fields []reflect.StructField
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			st := spec.(*ast.TypeSpec).Type.(*ast.StructType)
			for _, fl := range st.Fields.List {
				sf := reflect.StructField{Name: fl.Names[0].Name, Type: reflect.TypeFor[string]()}
				if sf.Name == "ID" {
					sf.Type = reflect.TypeFor[int64]()
				}
				if fl.Tag != nil {
					raw, _ := strconv.Unquote(fl.Tag.Value)
					sf.Tag = reflect.StructTag(raw)
				}
				fields = append(fields, sf)
			}
		}
	}
	for _, sf := range fields {
		_, gorm := sf.Tag.Lookup("gorm")
		if want := sf.Name == "Live"; gorm != want {
			t.Errorf("field %s: gorm tag kept = %v, want %v (tag %q)", sf.Name, gorm, want, sf.Tag)
		}
	}
	if _, err := orm.SchemaOfType(reflect.StructOf(fields)); err != nil {
		t.Errorf("the ported model does not resolve: %v\n%s", err, out)
	}
	dropped := 0
	for _, n := range notes {
		if strings.Contains(n.Message, "dropped unsupported gorm index option") {
			dropped++
		}
	}
	if dropped != 7 { // length, sort:desc, type, class, expression, and Mixed's where + length
		t.Errorf("notes = %+v, want a dropped-option note for each unportable option", notes)
	}
}
