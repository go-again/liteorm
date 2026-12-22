package orm

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type embeddedAddr struct {
	Street string
	City   string
}

type tagged struct {
	ID        int64
	Name      string `orm:"name,size:100"`
	Age       int    `orm:"age,check:age >= 0"`
	Secret    string `orm:"secret,writeonly"`
	Computed  string `orm:"computed,readonly"`
	CreatedAt time.Time
	UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
	Made      time.Time    `orm:"made,autocreatetime"`
	Addr      embeddedAddr `orm:"embedded,prefix:addr_"`
}

func TestTagGrammar(t *testing.T) {
	s, err := SchemaOf[tagged]()
	if err != nil {
		t.Fatal(err)
	}
	cols := map[string]*Field{}
	for _, f := range s.Fields {
		cols[f.Column] = f
	}
	want := []string{"id", "name", "age", "secret", "computed", "created_at", "updated_at", "made", "addr_street", "addr_city"}
	for _, c := range want {
		if cols[c] == nil {
			t.Fatalf("missing column %q (have %v)", c, keys(cols))
		}
	}
	if cols["name"].Size != 100 {
		t.Errorf("name size = %d, want 100", cols["name"].Size)
	}
	if cols["age"].Check != "age >= 0" {
		t.Errorf("age check = %q", cols["age"].Check)
	}
	if cols["secret"].Readable || !cols["secret"].Writable {
		t.Errorf("secret perms readable=%v writable=%v, want false,true", cols["secret"].Readable, cols["secret"].Writable)
	}
	if !cols["computed"].Readable || cols["computed"].Writable {
		t.Errorf("computed perms readable=%v writable=%v, want true,false", cols["computed"].Readable, cols["computed"].Writable)
	}
	if !cols["made"].AutoCreate {
		t.Error("made should be autoCreate")
	}
	if !cols["updated_at"].AutoUpdate {
		t.Error("updated_at should be autoUpdate")
	}
	// CreateColumns excludes auto-PK id and read-only computed, includes secret.
	wc := map[string]bool{}
	for _, c := range s.CreateColumns() {
		wc[c] = true
	}
	if wc["id"] || wc["computed"] || !wc["secret"] {
		t.Errorf("CreateColumns = %v", s.CreateColumns())
	}
}

func keys(m map[string]*Field) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestSchemaOfNonStructIsAnError: a non-struct model type is a schema error, not
// a panic.
func TestSchemaOfNonStructIsAnError(t *testing.T) {
	if _, err := SchemaOf[int](); err == nil || !strings.Contains(err.Error(), "not a struct") {
		t.Fatalf("SchemaOf[int]: %v", err)
	}
}

// TestCreateAndUpdateColumns: an insert writes a caller-assigned key and
// create-only fields; an update writes neither, and writes update-only fields an
// insert leaves out. Read-only fields are in neither.
func TestCreateAndUpdateColumns(t *testing.T) {
	type cuRow struct {
		Code  string `orm:"code,pk,noauto"`
		Name  string
		Born  string `gorm:"column:born;<-:create"`
		Edit  string `gorm:"column:edit;<-:update"`
		Views int    `orm:"views,readonly"`
	}
	s, err := SchemaOfType(reflect.TypeFor[cuRow]())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.CreateColumns(), []string{"code", "name", "born"}; !slices.Equal(got, want) {
		t.Errorf("CreateColumns = %v, want %v", got, want)
	}
	if got, want := s.UpdateColumns(), []string{"name", "edit"}; !slices.Equal(got, want) {
		t.Errorf("UpdateColumns = %v, want %v", got, want)
	}
}
