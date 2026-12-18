package gen

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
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

const gormAcronymSource = `package models

import (
	"time"

	"gorm.io/gorm"
)

type ALBSnippet struct {
	gorm.Model
	TLSMode string ` + "`gorm:\"not null\"`" + `
	Name    string ` + "`gorm:\"uniqueIndex\"`" + `
	Rules   []HAProxyHTTPSRule
}

type HAProxyHTTPSRule struct {
	ID           uint
	ALBSnippetID uint
	ALBSnippet   ALBSnippet
	APIKey       string ` + "`json:\"api_key\"`" + `
	LBPolicy     string
	Owner        Account
	SeenAt       time.Time
}

type Tag struct {
	ID   uint
	Name string
}

func (Tag) TableName() string { return "labels" }

type Options struct {
	TLSMode string
}
`

func TestPortSourceKeepsGormNames(t *testing.T) {
	out, notes, err := PortSource([]byte(gormAcronymSource))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ") // compare modulo gofmt alignment
	if _, perr := parser.ParseFile(token.NewFileSet(), "", out, parser.ParseComments); perr != nil {
		t.Fatalf("ported source is not valid Go: %v\n%s", perr, out)
	}
	for _, w := range []string{
		"TLSMode string `orm:\"tls_mode,notnull\"`",
		"Name string `orm:\"name,unique\"`",
		"ALBSnippetID uint `orm:\"alb_snippet_id\"`",
		"APIKey string `json:\"api_key\" orm:\"api_key\"`",
		"LBPolicy string `orm:\"lb_policy\"`",
		"func (ALBSnippet) TableName() string { return \"alb_snippets\" }",
		"func (HAProxyHTTPSRule) TableName() string { return \"ha_proxy_http_s_rules\" }",
		"ALBSnippet ALBSnippet `orm:\"fk:alb_snippet_id\"`",    // belongs-to keeps GORM's key
		"Rules []HAProxyHTTPSRule `orm:\"fk:alb_snippet_id\"`", // has-many keeps GORM's key
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, s)
		}
	}
	for _, unwanted := range []string{
		"SeenAt time.Time `", // same name under both namings
		"func (Tag) TableName() string { return \"tags\" }", // the file's own TableName wins
		"func (Options) TableName()",                        // not a model
		"Options struct { TLSMode string `",                 // untagged field of a non-model
	} {
		if strings.Contains(s, unwanted) {
			t.Errorf("ported source unexpectedly contains %q\n--- got ---\n%s", unwanted, s)
		}
	}
	var sawTable, sawUnknown bool
	for _, n := range notes {
		sawTable = sawTable || strings.Contains(n.Message, `ALBSnippet.TableName() returning GORM's table name "alb_snippets"`)
		sawUnknown = sawUnknown || strings.Contains(n.Message, "field Owner") // Account is declared elsewhere
	}
	if !sawTable {
		t.Errorf("expected a note about the added TableName, got %+v", notes)
	}
	if sawUnknown {
		t.Errorf("Owner's name is the same under both namings, so no note is needed: %+v", notes)
	}
}

func TestPortSourceReportsUnclassifiedField(t *testing.T) {
	src := "package m\n\nimport \"example.com/money\"\n\ntype Invoice struct {\n\tID uint\n\tUSDAmount money.Amount\n}\n"
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range notes {
		found = found || strings.Contains(n.Message, `field USDAmount: if it is a column, GORM named it "usd_amount"`)
	}
	if !found {
		t.Errorf("expected a note for the unclassified field, got %+v", notes)
	}
}

func TestPortGormContentAcronyms(t *testing.T) {
	for _, c := range []struct{ field, gorm, want string }{
		{"TLSMode", "not null", "tls_mode,notnull"},
		{"APIKey", "index", "api_key,index"},
		{"HTTPSPort", "", "http_s_port"}, // GORM's name differs, so it stays explicit
		{"Name", "", ""},                 // same under both namings: tag dropped
	} {
		if got, _ := portGormContent(c.field, c.gorm, false); got != c.want {
			t.Errorf("portGormContent(%q, %q) = %q, want %q", c.field, c.gorm, got, c.want)
		}
	}
}

const gormMixinSource = `package models

type Audit struct {
	CreatedBy string ` + "`gorm:\"not null\"`" + `
	ID        uint
	IPAddr    string
}

type Preferences struct {
	ID       uint
	UITheme  string
}

type Settings struct {
	Audit
	Key   string ` + "`gorm:\"uniqueIndex\"`" + `
	Prefs Preferences ` + "`gorm:\"serializer:json\"`" + `
}
`

// TestPortSourceSkipsMixinsAndSerializedStructs: an embedded mixin must not get
// a TableName (it would be promoted to the outer model and rename its table),
// and a struct stored through a serializer is a value, not a model.
func TestPortSourceSkipsMixinsAndSerializedStructs(t *testing.T) {
	out, _, err := PortSource([]byte(gormMixinSource))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, unwanted := range []string{
		"func (Audit) TableName()",
		"func (Preferences) TableName()",
		"UITheme string `", // a serialized struct's fields are not columns
	} {
		if strings.Contains(s, unwanted) {
			t.Errorf("ported source contains %q\n--- got ---\n%s", unwanted, out)
		}
	}
	// The mixin's columns still keep GORM's names; Settings is the model.
	for _, w := range []string{
		"IPAddr string `orm:\"ip_addr\"`",
		"Key string `orm:\"key,unique\"`",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
}

const gormEmbedMatrixSource = `package models

type Base struct {
	ID        uint ` + "`gorm:\"primaryKey\"`" + `
	CreatedAt time.Time
}

type APIUser struct {
	Base
	APIKey string
}

type Address struct {
	ID      uint
	IPRange string
}

type Order struct {
	ID        uint
	Home      Address ` + "`gorm:\"embedded;embeddedPrefix:home_\"`" + `
	AddressID uint
	Address   Address
}

type APIToken struct {
	ID        uint
	AccountID uint
}

type Account struct {
	APIToken
	Tokens []APIToken
}

type Stamps struct {
	UpdatedAt time.Time
	IPAddr    string
}

type Visit struct {
	Stamps
	ID uint
}
`

// TestPortSourceEmbedMatrix: only an anonymous embed promotes methods, so only
// it can keep a struct from getting a TableName; a named `embedded` field does
// not. A struct that embeds a model-like struct anonymously is a model itself.
func TestPortSourceEmbedMatrix(t *testing.T) {
	out, notes, err := PortSource([]byte(gormEmbedMatrixSource))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, w := range []string{
		// APIUser is a model through its embedded Base.
		"func (APIUser) TableName() string { return \"api_users\" }",
		"APIKey string `orm:\"api_key\"`",
		// Address is flattened into Order by a named field and is also the
		// belongs-to target Order.Address: it is a table and gets one.
		"func (Address) TableName() string { return \"addresses\" }",
		"IPRange string `orm:\"ip_range\"`",
		"func (Order) TableName() string { return \"orders\" }",
		"func (Account) TableName() string { return \"accounts\" }",
		// A pure mixin's columns keep GORM's names; its embedder is a model.
		"IPAddr string `orm:\"ip_addr\"`",
		"func (Visit) TableName() string { return \"visits\" }",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
	for _, unwanted := range []string{
		"func (Base) TableName()",
		"func (APIToken) TableName()",
		"func (Stamps) TableName()",
	} {
		if strings.Contains(s, unwanted) {
			t.Errorf("ported source contains %q (it would be promoted into the embedding struct)\n--- got ---\n%s", unwanted, out)
		}
	}

	noteFor := func(name string) string {
		for _, n := range notes {
			if strings.HasPrefix(n.Message, name+" ") {
				return n.Message
			}
		}
		return ""
	}
	if m := noteFor("APIToken"); !strings.Contains(m, "relation target") || !strings.Contains(m, `"api_tokens"`) || !strings.Contains(m, "Account") {
		t.Errorf("APIToken note = %q; want it reported as an embedded table named api_tokens", m)
	}
	if m := noteFor("Base"); !strings.Contains(m, "APIUser") || !strings.Contains(m, `"bases"`) {
		t.Errorf("Base note = %q; want it reported as embedded in APIUser", m)
	}
	for _, name := range []string{"Stamps", "Address"} {
		if m := noteFor(name); m != "" {
			t.Errorf("unexpected note for %s: %q", name, m)
		}
	}
}
