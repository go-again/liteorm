package scan

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// gormGolden is testdata/gorm_naming.json, written by tools/gormgolden from
// GORM's own default naming strategy.
type gormGolden struct {
	GormVersion string `json:"gorm_version"`
	Names       []struct {
		In     string `json:"in"`
		Column string `json:"column"`
		Table  string `json:"table"`
	} `json:"names"`
	Indexes []struct {
		Table  string `json:"table"`
		Column string `json:"column"`
		Name   string `json:"name"`
	} `json:"indexes"`
}

func loadGormGolden(t *testing.T) gormGolden {
	t.Helper()
	b, err := os.ReadFile("testdata/gorm_naming.json")
	if err != nil {
		t.Fatal(err)
	}
	var g gormGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if g.GormVersion == "" || len(g.Names) == 0 {
		t.Fatalf("golden file is incomplete: version %q, %d names", g.GormVersion, len(g.Names))
	}
	return g
}

func TestGormNamingMatchesGolden(t *testing.T) {
	g := loadGormGolden(t)
	for _, n := range g.Names {
		if got := GormNaming.Column(n.In); got != n.Column {
			t.Errorf("GormNaming.Column(%q) = %q, GORM %s gives %q", n.In, got, g.GormVersion, n.Column)
		}
		if got := GormNaming.Table(n.In); got != n.Table {
			t.Errorf("GormNaming.Table(%q) = %q, GORM %s gives %q", n.In, got, g.GormVersion, n.Table)
		}
	}
}

// TestGormGoldenCoversInitialisms guards the golden list itself: every GORM
// initialism appears alone, as a prefix, as a suffix and next to another one.
func TestGormGoldenCoversInitialisms(t *testing.T) {
	g := loadGormGolden(t)
	in := map[string]bool{}
	for _, n := range g.Names {
		in[n.In] = true
	}
	for _, a := range gormInitialisms {
		for _, want := range []string{a, a + "Name", "User" + a, a + "ID"} {
			if !in[want] {
				t.Errorf("golden list lacks %q", want)
			}
		}
	}
	for _, w := range []string{"TLSMode", "LBPolicy", "APIKey", "HTTPSPort", "HAProxyHTTPSRule", "ID", "UserID", "URL", "OAuth2Token", "X509Cert", "IPv6Addr", "ChatMsg", "ALBSnippet", "CreatedAt", "Name", "Person", "Child", "Status", "Data", "Equipment", "Information", "Address", "Category", "Quiz", "Index", "Matrix", "Analysis", "Series"} {
		if !in[w] {
			t.Errorf("golden list lacks %q", w)
		}
	}
	long := false
	for _, ix := range g.Indexes {
		if len("idx_"+ix.Table+"_"+GormNaming.Column(ix.Column)) > 64 {
			long = true
		}
	}
	if !long {
		t.Error("golden index list has no name past GORM's 64-character limit")
	}
}

func TestNativeNamingUnchanged(t *testing.T) {
	cases := map[string]string{
		"UserID": "user_id", "CreatedAt": "created_at", "ID": "id", "Name": "name",
		"TLSMode": "tlsmode", "APIKey": "apikey", "HAProxyHTTPSRule": "haproxy_httpsrule",
	}
	for in, want := range cases {
		if got := NativeNaming.Column(in); got != want {
			t.Errorf("NativeNaming.Column(%q) = %q, want %q", in, got, want)
		}
	}
	if got := NativeNaming.Table("ALBSnippet"); got != "albsnippet" {
		t.Errorf("NativeNaming.Table(ALBSnippet) = %q", got)
	}
	SetPluralTableNames(true)
	defer SetPluralTableNames(false)
	for in, want := range map[string]string{"ALBSnippet": "albsnippets", "ChatMsg": "chat_msgs", "Category": "categories", "Person": "people", "HAProxyHTTPSRule": "haproxy_httpsrules"} {
		if got := NativeNaming.Table(in); got != want {
			t.Errorf("plural NativeNaming.Table(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGormPluralRegistered(t *testing.T) {
	RegisterPlural("cactus", "cacti")
	defer func() {
		registeredMu.Lock()
		registeredPlurals = registeredPlurals[:0]
		registeredMu.Unlock()
		irregularPlurals.Delete("cactus")
	}()
	if got := GormNaming.Table("GardenCactus"); got != "garden_cacti" {
		t.Errorf("GormNaming.Table(GardenCactus) = %q, want garden_cacti", got)
	}
	if got := GormNaming.Table("Person"); got != "people" { // built-ins still first
		t.Errorf("GormNaming.Table(Person) = %q", got)
	}
}

type nativeModel struct {
	ID      int64
	TLSMode string
}

type gormTaggedModel struct {
	ID           int64
	TLSMode      string `gorm:"not null"`
	ALBSnippetID int64  // untagged, but the model is GORM-tagged
}

type GormBase struct {
	ID        uint `gorm:"primarykey"`
	DeletedAt *int64
}

type embedsGormBase struct {
	GormBase
	APIKey string
}

type taggedOrmGorm struct {
	TLSMode string `orm:"tlsmode" gorm:"column:tls_mode"` // orm wins over gorm
	LBMode  string `db:"lbmode"`
}

func TestModelNamingFollowsGormTags(t *testing.T) {
	if NamingOf(reflect.TypeFor[nativeModel]()) != NativeNaming {
		t.Error("untagged model should use native naming")
	}
	if !IsGormTagged(reflect.TypeFor[embedsGormBase]()) {
		t.Error("a model embedding a gorm-tagged struct is GORM-tagged")
	}
	if got := Columns[nativeModel](false); !reflect.DeepEqual(got, []string{"id", "tlsmode"}) {
		t.Errorf("native columns = %v", got)
	}
	if got := Columns[gormTaggedModel](false); !reflect.DeepEqual(got, []string{"id", "tls_mode", "alb_snippet_id"}) {
		t.Errorf("gorm-tagged columns = %v", got)
	}
	if got := Columns[embedsGormBase](false); !reflect.DeepEqual(got, []string{"id", "deleted_at", "api_key"}) {
		t.Errorf("embedded gorm base columns = %v", got)
	}
	if got := Columns[taggedOrmGorm](false); !reflect.DeepEqual(got, []string{"tlsmode", "lbmode"}) {
		t.Errorf("explicit names = %v", got)
	}
}

func TestResolveColumnGormFieldIgnoresNaming(t *testing.T) {
	sf, _ := reflect.TypeFor[gormTaggedModel]().FieldByName("TLSMode")
	ci, err := ResolveColumn(sf, NativeNaming)
	if err != nil || ci.Name != "tls_mode" {
		t.Errorf("gorm-tagged field under NativeNaming = %q, %v; want tls_mode", ci.Name, err)
	}
}

type badFlagFirst struct {
	ID   uint   `orm:"pk,autoincrement"`
	Name string `orm:"name"`
}

type badValueFirst struct {
	ID   int64
	Body string `orm:"type:text"`
}

type typeColumn struct {
	ID   int64
	Type string `orm:"type"`
	Size int    `orm:"size,notnull"`
}

type escapedColumns struct {
	ID    int64  `orm:"id,pk,autoincrement"`
	Index int    `orm:"column:index"`
	PK    string `orm:",column:pk,notnull"`
}

func TestTagShapeValidation(t *testing.T) {
	err := ModelError[badFlagFirst]()
	want := `liteorm: model badFlagFirst: field ID: the first orm tag token is the column name; did you mean orm:"id,pk,autoincrement"? (for a column named "pk", write orm:"column:pk,autoincrement")`
	if err == nil || err.Error() != want {
		t.Errorf("flag first:\n got %v\nwant %s", err, want)
	}
	err = ModelError[badValueFirst]()
	want = `liteorm: model badValueFirst: field Body: the first orm tag token is the column name; did you mean orm:"body,type:text"?`
	if err == nil || err.Error() != want {
		t.Errorf("value first:\n got %v\nwant %s", err, want)
	}
	if _, err := All[badFlagFirst](noRows{}); err == nil {
		t.Error("All over a misshaped model should fail before reading rows")
	}
	if err := ModelError[typeColumn](); err != nil {
		t.Fatal(err)
	}
	if got := Columns[typeColumn](false); !reflect.DeepEqual(got, []string{"id", "type", "size"}) {
		t.Errorf("value-option names as columns = %v", got)
	}
	if err := ModelError[escapedColumns](); err != nil {
		t.Fatal(err)
	}
	if got := Columns[escapedColumns](false); !reflect.DeepEqual(got, []string{"id", "index", "pk"}) {
		t.Errorf("escaped columns = %v", got)
	}
	if pk, ok := PrimaryKey[escapedColumns](); !ok || pk != "id" {
		t.Errorf("escaped PK = %q, %v", pk, ok)
	}
}

func TestTagShapeColumnTwice(t *testing.T) {
	type twice struct {
		A string `orm:"a,column:b"`
	}
	sf, _ := reflect.TypeFor[twice]().FieldByName("A")
	if _, err := ResolveColumn(sf, NativeNaming); err == nil {
		t.Error("a positional name plus column: should be rejected")
	}
}

type noRows struct{}

func (noRows) Next() bool                 { return false }
func (noRows) Scan(...any) error          { return nil }
func (noRows) Columns() ([]string, error) { return nil, nil }
func (noRows) Close() error               { return nil }
func (noRows) Err() error                 { return nil }
