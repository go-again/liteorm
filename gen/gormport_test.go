package gen

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
		{"ID", "primaryKey;autoIncrement:false", false, "id,pk,noauto"},
		{"ID", "autoIncrement:false;primaryKey", false, "id,pk,noauto"},
		{"ID", "autoIncrement:FALSE", false, "id,noauto"},
		{"ID", "primaryKey:false", false, "id,pk:false"},
		{"Ref", "column:id;autoIncrement:false", false, "id,noauto"},
		{"Num", "primaryKey:false;autoIncrement:false;not null:false;unique:false", false, ""},
		{"Made", "autoCreateTime:false;autoUpdateTime:milli", false, "made,autoupdatetime:milli"},
		{"Part", "embedded:false", false, "part,embedded"},
		{"Name", "not null;size:255;default:anon", false, "name,notnull,size:255,default:anon,omitzero"},
		{"Name", "default:anon;size:9;omitzero:false", false, "name,default:anon,size:9"},
		{"Name", "omitzero;default:null", false, "name,default:null,omitzero"},
		{"Name", "default:;omitzero", false, "name,default:"},
		{"Key", "default:gen_random_uuid()", false, "key,default:(gen_random_uuid()),omitzero"},
		{"Key", "default:'f(x)'", false, "key,default:'f(x)',omitzero"},
		{"Secret", "->:false;<-", false, "secret,writeonly"},
		{"Token", "->:false;<-:create", false, "token,writeonly"},
		{"Bio", "<-:false", false, "bio,readonly"},
		{"Total", "->", false, "total,readonly"},
		{"Hidden", "->:false", false, "hidden,readonly,writeonly"},
		{"Note", "->;<-:update", false, ""},
		{"Code", "<-", false, ""},
		{"Roles", "many2many:user_roles", false, "roles,m2m:user_roles"},
		{"Company", "foreignKey:CompanyID;references:ID", false, "company,fk:CompanyID,references:ID"},
		{"Slug", "uniqueIndex;index:idx_slug", false, "slug,unique,index:idx_slug"},
		{"FileType", "index:idx_cv_file", false, "file_type,index:idx_cv_file"},
		{"P1", "index:idx_prio,priority:2", false, "p1,index:idx_prio:2"},
		{"A", "uniqueIndex:idx_a_b", false, "a,uniqueindex:idx_a_b"},
		{"B", "uniqueIndex:idx_a_b,priority:1,sort:asc", false, "b,uniqueindex:idx_a_b:1"},
		{"Due", "index:idx_due,priority:2,sort:desc", false, "due,index:idx_due:2:desc"},
		{"Code", "index:,unique", false, "code,unique"},
		{"Owner", "index:idx_a;index:idx_b,class:UNIQUE", false, "owner,index:idx_a,uniqueindex:idx_b"},
		{"Ignore", "-", false, "-"},
		{"Ignore", "-:all", false, "-"},
		{"Cache", "-:migration", false, "cache,nomigrate"},
		{"CacheKey", "-:migration;size:64", false, "cache_key,nomigrate,size:64"},
		{"DeletedAt", "", true, "deleted_at,soft_delete"},
		// a field whose gorm tag reduces to just the default column → no tag.
		{"Title", "column:title", false, "title"},
		{"Tags", "column:tags;serializer:json", false, "tags,codec:json"},
		{"Seen", "serializer:unixtime", false, "seen,codec:unixtime"},
		{"Starts", "column:starts;type:datetime;tz:Europe/Berlin", false, "starts,type:datetime,tz:Europe/Berlin"},
		{"Sep", `default:'a\;b'`, false, "sep,default:'a;b',omitzero"},
		{"Rule", `column:rule;check:rule <> 'x\;y';not null`, false, "rule,check:rule <> 'x;y',notnull"},
		// A repeated option takes its last value, as gorm reads it; a serializer
		// beats a codec; every index entry is an index of its own.
		{"Num", "primaryKey;primaryKey:false", false, ""},
		{"Num", "not null;not null:false;unique;unique:false", false, ""},
		{"Name", "size:10;size:20;default:a;default:b", false, "name,size:20,default:b,omitzero"},
		{"Tags", "serializer:json;codec:gob", false, "tags,codec:json"},
		{"Tags", "codec:gob;serializer:json;serializer:gob", false, "tags,codec:gob"},
		{"Idx", "index:a;index:b", false, "idx,index:a,index:b"},
	}
	for _, c := range cases {
		got, _ := portGormContent(c.field, c.gorm, c.soft)
		if got != c.want {
			t.Errorf("portGormContent(%q, %q, %v) = %q, want %q", c.field, c.gorm, c.soft, got, c.want)
		}
	}
}

// A ported model resolves like the gorm-tagged original: an escaped ';' in a
// value, -:migration as nomigrate, a named check's expression, and flags turned
// off.
func TestPortSourceResolvesLikeOriginal(t *testing.T) {
	src := []byte("package m\n\ntype Account struct {\n" +
		"\tID    int64 `gorm:\"primaryKey;autoIncrement:false\"`\n" +
		"\tSep   string `gorm:\"default:'a\\\\;b';not null\"`\n" +
		"\tCache string `gorm:\"-:migration\"`\n" +
		"\tPrice int64  `gorm:\"check:positive_price,price > 0\"`\n" +
		"\tNum   int64  `gorm:\"primaryKey:false;not null:false\"`\n" +
		"}\n")
	out, _, err := PortSource(src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "gorm:") {
		t.Fatalf("a gorm tag was kept:\n%s", out)
	}
	resolve := func(src []byte) *orm.Schema {
		s, err := orm.SchemaOfType(reflect.StructOf(structsOf(t, src)["Account"]))
		if err != nil {
			t.Fatalf("%v\n%s", err, src)
		}
		return s
	}
	orig, ported := resolve(src), resolve(out)
	for i, o := range orig.Fields {
		p := ported.Fields[i]
		if o.PrimaryKey != p.PrimaryKey || o.AutoIncrement != p.AutoIncrement || o.Column != p.Column || o.Default != p.Default || o.NotNull != p.NotNull || o.NoMigrate != p.NoMigrate || o.Check != p.Check {
			t.Errorf("field %s: original %+v, ported %+v\n%s", o.GoName, *o, *p, out)
		}
	}
	for name, ok := range map[string]bool{
		"ID":    ported.Fields[0].PrimaryKey && !ported.Fields[0].AutoIncrement,
		"Num":   !ported.Fields[4].PrimaryKey && !ported.Fields[4].NotNull,
		"Sep":   ported.Fields[1].Default == "'a;b'",
		"Cache": ported.Fields[2].NoMigrate,
		"Price": ported.Fields[3].Check == "price > 0",
	} {
		if !ok {
			t.Errorf("ported field %s resolves wrongly: %+v\n%s", name, ported.Fields, out)
		}
	}
}

func TestPortGormIndexDropsUnsupportedOptions(t *testing.T) {
	got, notes := portGormContent("Name", "index:idx_n,where:deleted_at IS NULL,collate:nocase", false)
	if got != "name,index:idx_n" {
		t.Errorf("ported = %q", got)
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "where:deleted_at IS NULL") {
		t.Errorf("notes = %v, want one per dropped index option", notes)
	}
}

func TestPortGormContentNotes(t *testing.T) {
	got, notes := portGormContent("X", "column:x;serializer:json;comment:hi;embeddedPrefix_x", false)
	if got != "x,codec:json" || len(notes) != 2 {
		t.Fatalf("got %q with notes %v, want \"x,codec:json\" and 2 notes for unsupported keys", got, notes)
	}
}

const gormSource = `package models

import (
	"fmt"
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
		"`orm:\"id,pk,omitzero\"`", // uint id → pk (autoincrement is implicit for int pk)
		"`orm:\"email,uniqueindex::includedeleted,notnull\" json:\"email\"`", // gorm→orm, json preserved
		"`orm:\"name,size:255\"`",
		"DeletedAt *time.Time",                 // type rewritten
		"orm:\"deleted_at,index,soft_delete\"", // tag gains soft_delete
		"`orm:\"m2m:user_roles\"`",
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
	"fmt"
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
		"Name string `orm:\"name,uniqueindex::includedeleted\"`",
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
		// APIToken is embedded in Account, which declares its own TableName,
		// so APIToken can have one without renaming Account.
		"func (APIToken) TableName() string { return \"api_tokens\" }",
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
	if m := noteFor("Base"); !strings.Contains(m, "APIUser") || !strings.Contains(m, `"bases"`) {
		t.Errorf("Base note = %q; want it reported as embedded in APIUser", m)
	}
	for _, name := range []string{"Stamps", "Address", "APIToken"} {
		if m := noteFor(name); m != "" {
			t.Errorf("unexpected note for %s: %q", name, m)
		}
	}
}

const gormInheritedTableNameSource = `package models

type Base struct {
	ID uint ` + "`gorm:\"primaryKey\"`" + `
}

func (Base) TableName() string { return "x" }

type APIUser struct {
	Base
	APIKey string
}

type Mid struct {
	Base
}

type DeepUser struct {
	Mid
	TLSMode string
}

type User struct {
	ID   uint
	Name string
}

func (User) TableName() string { return "users" }

type UserWithRole struct {
	User
	Role string
}
`

// TestPortSourceKeepsInheritedTableName: a struct that inherits TableName
// through an anonymous embed, at any depth, uses that table under GORM, so the
// porter must not add a TableName that would shadow it.
func TestPortSourceKeepsInheritedTableName(t *testing.T) {
	out, notes, err := PortSource([]byte(gormInheritedTableNameSource))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, unwanted := range []string{
		"func (APIUser) TableName()",
		"func (Mid) TableName()",
		"func (DeepUser) TableName()",
		"func (UserWithRole) TableName()",
	} {
		if strings.Contains(s, unwanted) {
			t.Errorf("ported source contains %q, shadowing the inherited TableName\n--- got ---\n%s", unwanted, out)
		}
	}
	for _, w := range []string{
		"APIKey string `orm:\"api_key\"`",
		"TLSMode string `orm:\"tls_mode\"`",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
	for name, src := range map[string]string{"APIUser": "Base", "DeepUser": "Base", "UserWithRole": "User"} {
		found := false
		for _, n := range notes {
			if strings.HasPrefix(n.Message, name+" inherits TableName() from the embedded "+src) {
				found = true
			}
		}
		if !found {
			t.Errorf("no note that %s inherits its table name from %s; notes: %v", name, src, notes)
		}
	}
}

const gormEmbeddedModelSource = `package models

type Team struct {
	ID      uint
	Members []Member
}

type Member struct {
	ID     uint
	TeamID uint
}

type MemberWithRole struct {
	Member
	Role string
}

type Animal struct {
	ID     uint
	FarmID uint
}

type Sheep struct {
	Animal
	Wool int
}

type Farm struct {
	ID      uint
	Animals []Animal
}
`

// TestPortSourceEmbeddedModelTableName: an embedded model gets its own
// TableName when every struct embedding it gets one too (theirs shadows the
// promoted method); otherwise it is reported instead.
func TestPortSourceEmbeddedModelTableName(t *testing.T) {
	out, notes, err := PortSource([]byte(gormEmbeddedModelSource))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, w := range []string{
		"func (Member) TableName() string { return \"members\" }",
		"func (MemberWithRole) TableName() string { return \"member_with_roles\" }",
		"func (Farm) TableName() string { return \"farms\" }",
		"func (Team) TableName() string { return \"teams\" }",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
	// Sheep's table is "sheep" under either naming, so it gets no TableName and
	// would inherit one added to Animal.
	for _, unwanted := range []string{"func (Animal) TableName()", "func (Sheep) TableName()"} {
		if strings.Contains(s, unwanted) {
			t.Errorf("ported source contains %q\n--- got ---\n%s", unwanted, out)
		}
	}
	found := false
	for _, n := range notes {
		if strings.HasPrefix(n.Message, "Animal is a table (a relation target) and is also embedded anonymously in Sheep") && strings.Contains(n.Message, `"animals"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("no note reporting Animal as an embedded table; notes: %v", notes)
	}
}

// TestPortPackageResolvesBaseInAnotherFile: ported together, a base struct in
// its own file makes the embedding struct a model, and a TableName on the base
// is inherited across files.
func TestPortPackageResolvesBaseInAnotherFile(t *testing.T) {
	base := "package models\n\ntype Base struct {\n\tID uint `gorm:\"primaryKey\"`\n}\n"
	user := "package models\n\ntype APIUser struct {\n\tBase\n\tAPIKey string\n}\n"

	out, notes, err := PortPackage(map[string][]byte{"base.go": []byte(base), "user.go": []byte(user)})
	if err != nil {
		t.Fatal(err)
	}
	u := strings.Join(strings.Fields(string(out["user.go"])), " ")
	for _, w := range []string{
		"APIKey string `orm:\"api_key\"`",
		"func (APIUser) TableName() string { return \"api_users\" }",
	} {
		if !strings.Contains(u, w) {
			t.Errorf("user.go missing %q\n--- got ---\n%s", w, out["user.go"])
		}
	}
	if b := string(out["base.go"]); !strings.Contains(b, "`orm:\"id,pk,omitzero\"`") || strings.Contains(b, "TableName") {
		t.Errorf("base.go not ported as a mixin:\n%s", b)
	}
	for _, n := range notes {
		if strings.Contains(n.Message, "not among the ported files") {
			t.Errorf("unexpected unseen-embed note: %+v", n)
		}
		if !strings.HasPrefix(n.Pos, "base.go:") && !strings.HasPrefix(n.Pos, "user.go:") {
			t.Errorf("note position %q does not name its file", n.Pos)
		}
	}

	withMethod := base + "\nfunc (Base) TableName() string { return \"x\" }\n"
	out, notes, err = PortPackage(map[string][]byte{"base.go": []byte(withMethod), "user.go": []byte(user)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out["user.go"]), "TableName") {
		t.Errorf("user.go shadows the TableName inherited from base.go:\n%s", out["user.go"])
	}
	found := false
	for _, n := range notes {
		found = found || (strings.HasPrefix(n.Pos, "user.go:") && strings.HasPrefix(n.Message, "APIUser inherits TableName() from the embedded Base"))
	}
	if !found {
		t.Errorf("no inherited-TableName note for APIUser; notes: %v", notes)
	}
}

// TestPortSourceReportsUnseenEmbed: an anonymous embed of a type declared
// outside the ported source is reported, since it may make the embedding
// struct a model or give it a TableName.
func TestPortSourceReportsUnseenEmbed(t *testing.T) {
	src := `package models

type APIUser struct {
	Base
	APIKey string
}

type Order struct {
	common.Base
	ID uint
}
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"APIUser embeds Base, which is not among the ported files":      {"is a model", `"api_users"`, "PortPackage"},
		"Order embeds common.Base, which is not among the ported files": {"remove the TableName() added for Order"},
	}
	for prefix, parts := range want {
		found := false
		for _, n := range notes {
			if strings.HasPrefix(n.Message, prefix) {
				found = true
				for _, p := range parts {
					if !strings.Contains(n.Message, p) {
						t.Errorf("note %q lacks %q", n.Message, p)
					}
				}
			}
		}
		if !found {
			t.Errorf("no note starting %q; notes: %v", prefix, notes)
		}
	}
}

// noteWith returns the first note whose message starts with prefix.
func noteWith(notes []Note, prefix string) (Note, bool) {
	for _, n := range notes {
		if strings.HasPrefix(n.Message, prefix) {
			return n, true
		}
	}
	return Note{}, false
}

// TestPortSourceWarnsAboutUnseenEmbedders: a TableName added for an embedded
// model is inherited by embedders the porter can't see, and an embedder of an
// unseen type is told the TableName question is about the GORM original.
func TestPortSourceWarnsAboutUnseenEmbedders(t *testing.T) {
	a := `package models

type APIToken struct {
	ID    uint
	Value string
}

type Account struct {
	ID       uint
	APIToken
	Tokens   []APIToken
}
`
	_, notes, err := PortSource([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "added APIToken.TableName()"); !ok || !strings.Contains(n.Message, "outside the ported files inherits this method") {
		t.Errorf("APIToken TableName note = %q; want a warning about embedders outside the ported files", n.Message)
	}

	b := "package models\n\ntype Session struct {\n\tAPIToken\n\tExpiresAt int64\n}\n"
	_, notes, err = PortSource([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "Session embeds APIToken"); !ok || !strings.Contains(n.Message, `returning "sessions" unless APIToken declared one under GORM`) {
		t.Errorf("Session note = %q", n.Message)
	}
}

// TestPortSourceAmbiguousInheritedTableName: two TableName methods at the same
// embedding depth are ambiguous, so Go promotes neither and GORM used the
// default table name; the porter writes that one out.
func TestPortSourceAmbiguousInheritedTableName(t *testing.T) {
	src := `package models

type A struct{ ID uint }

func (A) TableName() string { return "a" }

type B struct{ Name string }

func (B) TableName() string { return "b" }

type Both struct {
	A
	B
	APIKey string
}
`
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `func (Both) TableName() string { return "boths" }`) {
		t.Errorf("Both should get GORM's default table name:\n%s", out)
	}
	if n, ok := noteWith(notes, "Both inherits TableName()"); ok {
		t.Errorf("unexpected inherited-TableName note: %q", n.Message)
	}
}

// TestPortSourceSkipsStdlibEmbeds: an embedded standard-library type is never
// a model, so it isn't reported as an unseen embed; a third-party one is.
func TestPortSourceSkipsStdlibEmbeds(t *testing.T) {
	src := `package models

import (
	"fmt"
	"net/http"
	"sync"

	"example.com/common"
)

type Cache struct {
	sync.Mutex
	*http.Client
	common.Base
	ID uint
}
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, std := range []string{"Cache embeds sync.Mutex", "Cache embeds *http.Client"} {
		if n, ok := noteWith(notes, std); ok {
			t.Errorf("unexpected note for a standard-library embed: %q", n.Message)
		}
	}
	if _, ok := noteWith(notes, "Cache embeds common.Base"); !ok {
		t.Errorf("no note for the third-party embed; notes: %v", notes)
	}
}

// TestPortImportsNoteNamesFiles: the goimports reminder names the files whose
// gorm.DeletedAt field was rewritten.
func TestPortImportsNoteNamesFiles(t *testing.T) {
	a := "package models\n\ntype A struct {\n\tID        uint\n\tDeletedAt gorm.DeletedAt\n}\n"
	b := "package models\n\ntype B struct{ ID uint }\n"
	_, notes, err := PortPackage(map[string][]byte{"a.go": []byte(a), "b.go": []byte(b)})
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "run `goimports -w` on a.go:"); !ok || n.Pos != "imports" {
		t.Errorf("imports note = %+v; want it to name a.go only; notes: %v", n, notes)
	}
	_, notes, err = PortSource([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := noteWith(notes, "run `goimports -w` on the result:"); !ok {
		t.Errorf("single-file imports note changed; notes: %v", notes)
	}
}

// TestPortSourceReportsDotlessModuleEmbed: a module path needs no dot
// ("myapp/common"), so an embed from one is reported like any unseen type.
func TestPortSourceReportsDotlessModuleEmbed(t *testing.T) {
	src := `package models

import "myapp/common"

type User struct {
	common.Base
	APIKey string
}
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := noteWith(notes, "User embeds common.Base, which is not among the ported files"); !ok {
		t.Errorf("no note for an embed from a dotless module path; notes: %v", notes)
	}
}

// TestStdlibRootsCoverGOROOT: every importable top-level directory of the
// toolchain's standard library is in stdlibRoots.
func TestStdlibRootsCoverGOROOT(t *testing.T) {
	root := build.Default.GOROOT
	entries, err := os.ReadDir(filepath.Join(root, "src"))
	if root == "" || err != nil {
		t.Skipf("no GOROOT source to compare against: %v", err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case !e.IsDir(), name == "cmd", name == "internal", name == "vendor", name == "testdata":
		case !stdlibRoots[name]:
			t.Errorf("standard-library root %q is missing from stdlibRoots", name)
		}
	}
}

// TestPortSourceResolvesAliasEmbeds: an embed through a type alias promotes the
// aliased struct's fields and methods, so it is classified as that struct.
func TestPortSourceResolvesAliasEmbeds(t *testing.T) {
	src := `package models

type Base struct {
	ID uint ` + "`gorm:\"primaryKey\"`" + `
}

type Alias = Base

type APIUser struct {
	Alias
	APIKey string
}
`
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, w := range []string{
		"APIKey string `orm:\"api_key\"`",
		"func (APIUser) TableName() string { return \"api_users\" }",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
	if strings.Contains(s, "func (Base) TableName()") {
		t.Errorf("Base got a TableName that APIUser would inherit through the alias:\n%s", out)
	}
	if _, ok := noteWith(notes, "Base is embedded anonymously in APIUser"); !ok {
		t.Errorf("no note for Base embedded through the alias; notes: %v", notes)
	}

	// A TableName declared through the alias is Base's, and APIUser inherits it.
	withMethod := src + "\nfunc (Alias) TableName() string { return \"x\" }\n"
	out, notes, err = PortSource([]byte(withMethod))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "func (APIUser) TableName()") {
		t.Errorf("APIUser shadows the TableName it inherits through the alias:\n%s", out)
	}
	if _, ok := noteWith(notes, "APIUser inherits TableName() from the embedded Base"); !ok {
		t.Errorf("no inherited-TableName note; notes: %v", notes)
	}
}

// TestPortSourceFollowsGormAliases: a local alias of gorm.Model or
// gorm.DeletedAt ports like the gorm type itself — the embed is reported with
// the suggested fields (not as an unseen embed) and makes the struct a model,
// and the soft-delete field is rewritten.
func TestPortSourceFollowsGormAliases(t *testing.T) {
	src := `package models

import "gorm.io/gorm"

type M = gorm.Model

type DA = gorm.DeletedAt

type Widget struct {
	M
	Name string
}

type Gadget struct {
	Label  string
	Gone   DA
}
`
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Join(strings.Fields(string(out)), " ")
	for _, w := range []string{
		"Gone *time.Time `orm:\"gone,soft_delete\"`",
		"func (Widget) TableName() string { return \"widgets\" }",
	} {
		if !strings.Contains(s, w) {
			t.Errorf("ported source missing %q\n--- got ---\n%s", w, out)
		}
	}
	if _, ok := noteWith(notes, "replace embedded gorm.Model with a struct of your own"); !ok {
		t.Errorf("no gorm.Model note for the alias embed; notes: %v", notes)
	}
	if n, ok := noteWith(notes, "Widget embeds M"); ok {
		t.Errorf("alias of gorm.Model reported as an unseen embed: %q", n.Message)
	}
	if _, ok := noteWith(notes, "field type DA (= gorm.DeletedAt) rewritten to *time.Time"); !ok {
		t.Errorf("no rewrite note for the DeletedAt alias; notes: %v", notes)
	}
}

// TestPortSourceGormModel: the struct that the note on an embedded gorm.Model gives
// works in its place: it is valid Go that the porter leaves alone, the ported model
// resolves with gorm's columns and key type, and code naming Model's fields still fits.
func TestPortSourceGormModel(t *testing.T) {
	src := "package m\n\nimport \"gorm.io/gorm\"\n\ntype Flag struct {\n\tgorm.Model\n\tKey string `gorm:\"size:64\"`\n}\n"
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	n, ok := noteWith(notes, "replace embedded gorm.Model with a struct of your own")
	if !ok || !strings.Contains(n.Message, baseModel) {
		t.Fatalf("notes = %+v, want one with the struct %s", notes, baseModel)
	}
	edited := strings.Replace(string(out), "\tgorm.Model\n", "\tModel\n", 1)
	edited = strings.Replace(edited, "\"gorm.io/gorm\"", "\"time\"", 1) + "\n" + baseModel + "\n"
	again, _, err := PortSource([]byte(edited))
	if err != nil {
		t.Fatalf("%v\n%s", err, edited)
	}
	if want, err := format.Source([]byte(edited)); err != nil || string(again) != string(want) {
		t.Errorf("a second port changes the file, %v\n%s", err, again)
	}

	base := reflect.StructOf(structsOf(t, []byte("package m\n\nimport \"time\"\n\n"+baseModel+"\n"))["Model"])
	model := reflect.StructOf([]reflect.StructField{
		{Name: "Model", Type: base, Anonymous: true},
		{Name: "Key", Type: reflect.TypeFor[string](), Tag: `orm:"key,size:64"`},
	})
	s, err := orm.SchemaOfType(model)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range s.Fields {
		got = append(got, f.Column+" "+model.FieldByIndex(f.Index).Type.String())
	}
	if want := []string{"id uint", "created_at time.Time", "updated_at time.Time", "deleted_at *time.Time", "key string"}; !slices.Equal(got, want) {
		t.Errorf("columns %q, want %q", got, want)
	}
	if !s.PK.AutoIncrement || !s.PK.OmitZero || s.SoftDelete == nil || !s.Fields[1].AutoCreate || !s.Fields[2].AutoUpdate {
		t.Errorf("key %+v, soft delete %+v, times %+v %+v", s.PK, s.SoftDelete, s.Fields[1], s.Fields[2])
	}
}

// TestPortSourceReportsAliasToUnseenType: an alias of a type outside the ported
// source is reported like a direct embed of it.
func TestPortSourceReportsAliasToUnseenType(t *testing.T) {
	src := `package models

import "example.com/common"

type Alias = common.Base

type APIUser struct {
	Alias
	APIKey string
}
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "APIUser embeds Alias (= common.Base), which is not among the ported files"); !ok || !strings.Contains(n.Message, `"api_users"`) {
		t.Errorf("alias-to-unseen note = %q; notes: %v", n.Message, notes)
	}
}

// TestPortPackageReportsDuplicateTypes: a type declared in two files (build-
// tagged variants) is ported by its later declaration, and the note names both
// files.
func TestPortPackageReportsDuplicateTypes(t *testing.T) {
	a := "//go:build linux\n\npackage models\n\ntype Host struct {\n\tID      uint\n\tTLSMode string\n}\n"
	b := "//go:build !linux\n\npackage models\n\ntype Host struct {\n\tID      uint\n\tTLSMode string\n}\n"
	_, notes, err := PortPackage(map[string][]byte{"host_linux.go": []byte(a), "host_other.go": []byte(b)})
	if err != nil {
		t.Fatal(err)
	}
	n, ok := noteWith(notes, "type Host is declared in both host_linux.go and host_other.go")
	if !ok || !strings.HasPrefix(n.Pos, "host_linux.go:") || !strings.Contains(n.Message, "left the one in host_linux.go unported") {
		t.Errorf("duplicate-type note = %+v; notes: %v", n, notes)
	}
}

// TestPortSourceWarnsOnEveryAddedTableName: any struct that gets a TableName
// may be embedded by a struct outside the ported source, so every added
// TableName carries the warning, not only those of visibly embedded structs.
func TestPortSourceWarnsOnEveryAddedTableName(t *testing.T) {
	_, notes, err := PortSource([]byte("package models\n\ntype APIToken struct {\n\tID    uint\n\tValue string\n}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "added APIToken.TableName()"); !ok || !strings.Contains(n.Message, "a struct embedding APIToken anonymously outside the ported files inherits this method") {
		t.Errorf("TableName note = %q; notes: %v", n.Message, notes)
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

// A gorm index option the orm package doesn't honor (collate, type, another sort,
// class other than UNIQUE, expression) is dropped with a note, so the ported
// model still resolves; only a field whose sole unportable option is where:
// keeps its gorm tag.
func TestPortSourceDropsOptionsOrmRejects(t *testing.T) {
	src := []byte("package m\n\ntype Account struct {\n" +
		"\tID    int64\n" +
		"\tName  string `gorm:\"index:idx_name,collate:nocase\"`\n" +
		"\tCode  string `gorm:\"uniqueIndex:idx_code,sort:random\"`\n" +
		"\tKind  string `gorm:\"index:idx_kind,type:btree\"`\n" +
		"\tText  string `gorm:\"index:idx_text,class:FULLTEXT\"`\n" +
		"\tLow   string `gorm:\"index:idx_low,expression:lower(low)\"`\n" +
		"\tMixed string `gorm:\"uniqueIndex:idx_mixed,where:mixed <> '',collate:nocase\"`\n" +
		"\tLive  string `gorm:\"uniqueIndex:idx_live,where:live <> ''\"`\n" +
		"}\n")
	out, notes, err := PortSource(src)
	if err != nil {
		t.Fatal(err)
	}
	fields := structsOf(t, out)["Account"]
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
	if dropped != 7 { // collate, sort:random, type, class, expression, and Mixed's where + collate
		t.Errorf("notes = %+v, want a dropped-option note for each unportable option", notes)
	}
}

// schemaField resolves fields as a model and returns the field named goName.
func schemaField(t *testing.T, fields []reflect.StructField, goName string) *orm.Field {
	t.Helper()
	s, err := orm.SchemaOfType(reflect.StructOf(fields))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range s.Fields {
		if f.GoName == goName {
			return f
		}
	}
	t.Fatalf("no field %s in %+v", goName, fields)
	return nil
}

// Ported read and write permissions follow gorm's: -> makes a field read-only
// and ->:false unreadable, each unless <- grants writing back, and <-:<v>
// grants only those of create and update that v names. The ported model and
// the gorm-tagged original resolve alike for every form; a create-only or
// update-only field keeps its gorm tag, since the orm tag has no such form.
func TestPortSourcePermissions(t *testing.T) {
	cases := []struct {
		gorm                 string
		read, create, update bool // as gorm treats the field
		keepsGorm            bool
	}{
		{"->:false;<-", false, true, true, false},
		{"->:false;<-:create", false, true, false, true},
		{"<-:false", true, false, false, false},
		{"<-", true, true, true, false},
		{"<-:create", true, true, false, true},
		{"<-:update", true, false, true, true},
		{"<-:create,update", true, true, true, false},
		{"<-:true", true, false, false, false},
		{"->;<-:update", true, false, true, true},
		{"->", true, false, false, false},
		{"->:true", true, false, false, false},
		{"->:false", false, false, false, false},
	}
	access := func(t *testing.T, fields []reflect.StructField) (read, create, update bool) {
		t.Helper()
		s, err := orm.SchemaOfType(reflect.StructOf(fields))
		if err != nil {
			t.Fatal(err)
		}
		f := schemaField(t, fields, "F")
		return f.Readable, slices.Contains(s.CreateColumns(), f.Column), slices.Contains(s.UpdateColumns(), f.Column)
	}
	for _, c := range cases {
		t.Run(c.gorm, func(t *testing.T) {
			src := []byte("package m\n\ntype Account struct {\n\tID int64\n\tF  string `gorm:\"" + c.gorm + "\"`\n}\n")
			out, _, err := PortSource(src)
			if err != nil {
				t.Fatal(err)
			}
			if kept := strings.Contains(string(out), "gorm:"); kept != c.keepsGorm {
				t.Fatalf("gorm tag kept = %v, want %v:\n%s", kept, c.keepsGorm, out)
			}
			r, cr, up := access(t, structsOf(t, out)["Account"])
			if r != c.read || cr != c.create || up != c.update {
				t.Errorf("ported (read, create, update) = (%v, %v, %v), want (%v, %v, %v)\n%s", r, cr, up, c.read, c.create, c.update, out)
			}
			r, cr, up = access(t, structsOf(t, src)["Account"])
			if r != c.read || cr != c.create || up != c.update {
				t.Errorf("original (read, create, update) = (%v, %v, %v), want (%v, %v, %v)", r, cr, up, c.read, c.create, c.update)
			}
		})
	}
}

// A permission the orm tag can't express exactly is reported: gorm's
// create-only and update-only writes, and a field gorm neither reads nor
// writes.
func TestPortGormContentPermissionNotes(t *testing.T) {
	cases := []struct{ gorm, note string }{
		{"<-:create", "written on create only"},
		{"->:false;<-:create", "written on create only"},
		{"<-:update", "written on update only"},
		{"->:false", "neither reads nor writes"},
	}
	for _, c := range cases {
		_, notes := portGormContent("F", c.gorm, false)
		if len(notes) != 1 || !strings.Contains(notes[0], c.note) {
			t.Errorf("portGormContent(%q) notes = %q, want one containing %q", c.gorm, notes, c.note)
		}
	}
	for _, g := range []string{"<-", "<-:false", "->", "->:false;<-", "<-:create,update"} {
		if _, notes := portGormContent("F", g, false); len(notes) != 0 {
			t.Errorf("portGormContent(%q) notes = %q, want none", g, notes)
		}
	}
}

// gorm's -:migration keeps a field readable and writable and only keeps
// AutoMigrate from creating its column; an unknown -:<value> is ignored by
// gorm and dropped with a note.
func TestPortGormContentSkipForms(t *testing.T) {
	got, notes := portGormContent("Cache", "-:migration", false)
	if got != "cache,nomigrate" || len(notes) != 0 {
		t.Errorf("-:migration ported to %q with notes %q, want \"cache,nomigrate\"", got, notes)
	}
	got, notes = portGormContent("Cache", "-:sometimes;size:8", false)
	if got != "cache,size:8" || len(notes) != 1 || !strings.Contains(notes[0], `"-:sometimes"`) {
		t.Errorf("-:sometimes ported to %q with notes %q, want \"cache,size:8\" and a note", got, notes)
	}
}

// A type, default or check value containing a comma can't go into the
// comma-separated orm tag, so the field keeps its gorm tag, which the orm
// package reads whole.
func TestPortSourceKeepsGormTagForCommaValues(t *testing.T) {
	src := []byte("package m\n\ntype Item struct {\n" +
		"\tID    int64\n" +
		"\tPrice float64 `gorm:\"type:decimal(10,2);default:'a,b'\" json:\"price\"`\n" +
		"\tKind  string  `gorm:\"check:kind IN ('a','b')\"`\n" +
		"\tName  string  `gorm:\"size:40\"`\n" +
		"\tAge   int64   `gorm:\"check:age_range,age > 0\"`\n" +
		"\tTotal float64 `gorm:\"type:decimal(10,2);index:idx_total,collate:nocase\"`\n" +
		"}\n")
	out, notes, err := PortSource(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		"`gorm:\"type:decimal(10,2);default:'a,b'\" json:\"price\"`",
		"`gorm:\"check:kind IN ('a','b')\"`",
		"`orm:\"name,size:40\"`",
		"`orm:\"age,check:age > 0\"`",     // gorm's named check ports its expression
		"`orm:\"total,index:idx_total\"`", // collate: rules out keeping the tag; the type is dropped
	} {
		if !strings.Contains(string(out), w) {
			t.Errorf("ported source missing %s\n%s", w, out)
		}
	}
	for field, reason := range map[string]string{"Price": "its type:, default: values contain commas", "Kind": "its check: value contains a comma"} {
		if n, ok := noteWith(notes, "kept the gorm tag on "+field); !ok || !strings.Contains(n.Message, reason) {
			t.Errorf("notes = %+v, want one explaining the kept gorm tag on %s (%s)", notes, field, reason)
		}
	}

	fields := structsOf(t, out)["Item"]
	price := schemaField(t, fields, "Price")
	if !price.HasDefault || price.Default != "'a,b'" {
		t.Errorf("Price default = %q (set %v), want 'a,b'", price.Default, price.HasDefault)
	}
	if kind := schemaField(t, fields, "Kind"); kind.Check != "kind IN ('a','b')" {
		t.Errorf("Kind check = %q", kind.Check)
	}
	sess := &catalogSession{}
	type Item struct { // Price as ported; a type made from fields has no name for its table
		ID    int64
		Price float64 `gorm:"type:decimal(10,2);default:'a,b'" json:"price"`
	}
	if err := orm.AutoMigrate[Item](context.Background(), sess); err != nil {
		t.Fatal(err)
	}
	if len(sess.execs) == 0 || !strings.Contains(sess.execs[0], "decimal(10,2)") {
		t.Errorf("DDL = %q, want the price column typed decimal(10,2)", sess.execs)
	}
}

// When a field must be ported although a value holds a comma (an index option
// the orm package rejects in either tag rules out keeping the gorm tag), that
// value is dropped with a note rather than split. gorm's named check
// (check:<name>,<expr>) ports its expression; the orm tag has no constraint
// name.
func TestPortGormContentCommaValues(t *testing.T) {
	got, notes := portGormContent("Price", "type:decimal(10,2);index:idx_p,collate:nocase", false)
	if got != "price,index:idx_p" || len(notes) != 2 {
		t.Errorf("ported %q with notes %q, want \"price,index:idx_p\" and notes for the type and the collate option", got, notes)
	}
	got, notes = portGormContent("Age", "check:age_range,age > 0", false)
	if got != "age,check:age > 0" || len(notes) != 1 || !strings.Contains(notes[0], "age_range") {
		t.Errorf("ported %q with notes %q, want \"age,check:age > 0\" and a note naming age_range", got, notes)
	}
}

// A field keeps its gorm tag for a setting only the gorm tag carries: a named
// check whose expression has a comma, and a create-only or update-only write.
func TestGormTagKeptForms(t *testing.T) {
	for gorm, reason := range map[string]string{
		"check:kind_ok,kind IN ('a','b')": "its check: value contains a comma",
		"<-:create":                       "create-only write permission",
		"->:false;<-:create":              "create-only write permission",
		"<-:update;size:10":               "update-only write permission",
		"<-:create;index:idx_x,collate:c": "",
		"<-:create,update":                "",
		"check:,a > 0":                    "",
	} {
		got := gormTagKept(gorm)
		if reason == "" && got != "" || !strings.Contains(got, reason) {
			t.Errorf("gormTagKept(%q) = %q, want a reason containing %q", gorm, got, reason)
		}
	}
}

// portedTags ports src and returns the raw struct tag of each field of the
// struct typ in the result, by field name.
func portedTags(t *testing.T, src string, typ string) (map[string]string, string) {
	t.Helper()
	out, _, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "m.go", out, 0)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tags := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != typ {
			return true
		}
		for _, fl := range ts.Type.(*ast.StructType).Fields.List {
			if len(fl.Names) == 0 || fl.Tag == nil {
				continue
			}
			raw, _ := strconv.Unquote(fl.Tag.Value)
			tags[fl.Names[0].Name] = raw
		}
		return false
	})
	return tags, string(out)
}

// A field carrying both a gorm and an orm tag ports to a single orm key: the
// gorm options merged into the orm tag, whose own options win on a conflict.
func TestPortSourceMergesExistingOrmTag(t *testing.T) {
	src := "package m\n\ntype Account struct {\n" +
		"\tID    int64\n" +
		"\tName  string `gorm:\"size:64;not null\" orm:\"name,size:32\" json:\"name\"`\n" +
		"\tEmail string `json:\"email\" orm:\",unique\" gorm:\"column:mail;index\"`\n" +
		"\tNote  string `gorm:\"-\" orm:\"note\"`\n" +
		"\tSkip  string `gorm:\"size:9\" orm:\"-\"`\n" +
		"\tAuto  int64  `gorm:\"autoIncrement\" orm:\"auto_n,noauto\"`\n" +
		"}\n"
	tags, out := portedTags(t, src, "Account")
	want := map[string]string{
		"Name":  `orm:"name,notnull,size:32" json:"name"`,
		"Email": `json:"email" orm:"mail,index,unique"`,
		"Note":  `orm:"note"`,
		"Skip":  `orm:"-"`,
		"Auto":  `orm:"auto_n,noauto"`,
	}
	for field, w := range want {
		if got := tags[field]; got != w {
			t.Errorf("field %s: tag %s, want %s\n%s", field, got, w, out)
		}
	}
}

type portAddr struct{ City string }

type portMeta struct{ K string }

type portCompany struct {
	ID   int64
	Name string
}

// A ported embedded, serialized or relation field gets no foreign key it does
// not need, and an embedded or relation field no column name, which the orm tag
// rejects there; the ported model builds a schema.
func TestPortSourceNonColumnFields(t *testing.T) {
	src := "package m\n\ntype Addr struct{ City string }\ntype Meta struct{ K string }\n" +
		"type Company struct{ ID int64; Name string }\n\n" +
		"type APIUser struct {\n" +
		"\tID        int64\n" +
		"\tHome      Addr `gorm:\"embedded;embeddedPrefix:home_\"`\n" +
		"\tInfo      Meta `gorm:\"serializer:json\"`\n" +
		"\tCompanyID int64\n" +
		"\tCompany   Company `gorm:\"foreignKey:CompanyID;references:ID\"`\n" +
		"\tEmployer  Company `gorm:\"constraint:OnDelete:CASCADE\"`\n" +
		"}\n"
	tags, out := portedTags(t, src, "APIUser")
	want := map[string]string{
		"Home":     `orm:"embedded,embeddedprefix:home_"`,
		"Info":     `orm:"info,codec:json"`,
		"Company":  `orm:"fk:CompanyID,references:ID"`,
		"Employer": `orm:"onDelete:cascade,fk:api_user_id"`,
	}
	for field, w := range want {
		if got := tags[field]; got != w {
			t.Errorf("field %s: tag %s, want %s\n%s", field, got, w, out)
		}
	}
	types := map[string]reflect.Type{
		"ID": reflect.TypeFor[int64](), "CompanyID": reflect.TypeFor[int64](),
		"Home": reflect.TypeFor[portAddr](), "Info": reflect.TypeFor[portMeta](),
		"Company": reflect.TypeFor[portCompany](),
	}
	var fields []reflect.StructField
	for _, name := range []string{"ID", "Home", "Info", "CompanyID", "Company"} {
		fields = append(fields, reflect.StructField{Name: name, Type: types[name], Tag: reflect.StructTag(tags[name])})
	}
	s, err := orm.SchemaOfType(reflect.StructOf(fields))
	if err != nil {
		t.Fatalf("ported model: %v\n%s", err, out)
	}
	var cols []string
	for _, f := range s.Fields {
		cols = append(cols, f.Column)
	}
	if w := []string{"id", "home_city", "info", "company_id"}; !slices.Equal(cols, w) {
		t.Errorf("columns %v, want %v", cols, w)
	}
}

// An id field that gorm leaves out of the key, beside a field that is a key
// through a gorm primaryKey, ports with pk:false, so the orm tag reads the same
// key; an embedded id field the porter can't tag is reported.
func TestPortSourceIDBesideGormKey(t *testing.T) {
	src := "package m\n\ntype Item struct {\n" +
		"\tID   int64\n" +
		"\tCode string `gorm:\"primaryKey\"`\n" +
		"\tName string\n" +
		"}\n\ntype Tagged struct {\n" +
		"\tID   int64  `gorm:\"column:id;not null\"`\n" +
		"\tCode string `gorm:\"primaryKey\"`\n" +
		"}\n\ntype Both struct {\n" +
		"\tID   int64  `gorm:\"primaryKey\"`\n" +
		"\tCode string `gorm:\"primaryKey\"`\n" +
		"}\n\ntype Keyed struct{ Code string `gorm:\"primaryKey\"` }\n\n" +
		"type Inherits struct {\n\tKeyed\n\tID int64\n}\n\n" +
		"type Base struct{ ID int64 }\n\n" +
		"type Outer struct {\n\tBase\n\tCode string `gorm:\"primaryKey\"`\n}\n"
	for typ, want := range map[string]map[string]string{
		"Item":     {"ID": `orm:"id,pk:false"`, "Code": `orm:"code,pk"`},
		"Tagged":   {"ID": `orm:"id,notnull,pk:false"`},
		"Both":     {"ID": `orm:"id,pk"`},
		"Inherits": {"ID": `orm:"id,pk:false"`},
	} {
		tags, out := portedTags(t, src, typ)
		for field, w := range want {
			if got := tags[field]; got != w {
				t.Errorf("%s.%s: tag %s, want %s\n%s", typ, field, got, w, out)
			}
		}
	}
	// The original and the ported Item resolve to the same key.
	tags, _ := portedTags(t, src, "Item")
	keys := func(idTag, codeTag string) []string {
		s, err := orm.SchemaOfType(reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64](), Tag: reflect.StructTag(idTag)},
			{Name: "Code", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(codeTag)},
		}))
		if err != nil {
			t.Fatal(err)
		}
		var cols []string
		for _, f := range s.PKs {
			cols = append(cols, f.Column)
		}
		return cols
	}
	if orig, ported := keys("", `gorm:"primaryKey"`), keys(tags["ID"], tags["Code"]); !slices.Equal(orig, []string{"code"}) || !slices.Equal(ported, orig) {
		t.Errorf("keys: original %v, ported %v; want [code] for both", orig, ported)
	}

	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := noteWith(notes, "Outer: its id column (Base.ID) is no key in gorm"); !ok {
		t.Errorf("no note for the embedded id column; notes: %v", notes)
	}
}

// The key gorm leaves to the database only when it is zero, a model's single integer
// key, ports with omitzero, by its tag or by its name and also in a struct the model
// embeds. Any other key does not.
func TestPortSourceGeneratedKey(t *testing.T) {
	src := "package m\n\nimport \"example.com/uuid\"\n\n" +
		"type UserID uint\n\ntype IDs []UserID\n\n" +
		"type Named struct{ ID uint }\n\n" +
		"type JSON struct {\n\tID uint `json:\"id\"`\n\tN int `gorm:\"index\"`\n}\n\n" +
		"type Defined struct{ ID UserID `gorm:\"primaryKey\"` }\n\n" +
		"type Pointer struct{ ID *int64 `gorm:\"primaryKey\"` }\n\n" +
		"type Other struct {\n\tCode int `gorm:\"primaryKey\"`\n\tName string\n}\n\n" +
		"type Assigned struct{ ID uint `gorm:\"primaryKey;autoIncrement:false\"` }\n\n" +
		"type Off struct{ ID uint `gorm:\"primaryKey;omitzero:false\"` }\n\n" +
		"type Default struct{ ID uint `gorm:\"primaryKey;default:7\"` }\n\n" +
		"type Text struct{ ID string `gorm:\"primaryKey\"` }\n\n" +
		"type UUID struct{ ID uuid.UUID `gorm:\"primaryKey\"` }\n\n" +
		"type List struct {\n\tID IDs `gorm:\"primaryKey;type:text\"`\n}\n\n" +
		"type Two struct {\n\tA uint `gorm:\"primaryKey\"`\n\tB uint `gorm:\"primaryKey\"`\n}\n\n" +
		"type Orm struct {\n\tID uint `gorm:\"primaryKey\" orm:\"id\"`\n\tN int `gorm:\"index\"`\n}\n\n" +
		"type Base struct{ ID uint `gorm:\"primaryKey\"` }\n\ntype Outer struct {\n\tBase\n\tN int\n}\n\n" +
		"type Part struct{ PID uint `gorm:\"primaryKey\"` }\n\ntype Pair struct {\n\tPart Part `gorm:\"embedded\"`\n\tQID uint `gorm:\"primaryKey\"`\n}\n" +
		"\ntype Counted struct {\n\tA uint `gorm:\"primaryKey;autoIncrement:true\"`\n\tB uint `gorm:\"primaryKey\"`\n}\n"
	for typ, want := range map[string]map[string]string{
		"Named":    {"ID": `orm:"id,omitzero"`},
		"JSON":     {"ID": `json:"id" orm:"id,omitzero"`},
		"Defined":  {"ID": `orm:"id,pk,omitzero"`},
		"Pointer":  {"ID": `orm:"id,pk,omitzero"`},
		"Other":    {"Code": `orm:"code,pk,omitzero"`},
		"Assigned": {"ID": `orm:"id,pk,noauto"`},
		"Off":      {"ID": `orm:"id,pk"`},
		"Default":  {"ID": `orm:"id,pk,default:7,omitzero"`},
		"Text":     {"ID": `orm:"id,pk"`},
		"UUID":     {"ID": `orm:"id,pk"`},
		"List":     {"ID": `orm:"id,pk,type:text"`},
		"Two":      {"A": `orm:"a,pk"`, "B": `orm:"b,pk"`},
		"Orm":      {"ID": `orm:"id,pk"`},
		"Base":     {"ID": `orm:"id,pk,omitzero"`},
		"Part":     {"PID": `orm:"p_id,pk"`},
		"Pair":     {"QID": `orm:"q_id,pk"`},
		"Counted":  {"A": `orm:"a,pk,autoincrement"`, "B": `orm:"b,pk"`},
	} {
		tags, out := portedTags(t, src, typ)
		for field, w := range want {
			if tags[field] != w {
				t.Errorf("%s.%s: tag %s, want %s\n%s", typ, field, tags[field], w, out)
			}
		}
	}
}

// The id of a struct embedded with a prefix is no key beside another one, so the model's own
// key is still its single one, and the port resolves to the columns and key of the original.
func TestPortSourceEmbeddedID(t *testing.T) {
	src := "package m\n\ntype Author struct {\n\tID int64\n\tName string\n}\n\n" +
		"type Post struct {\n\tID int64\n\tAuthor Author `gorm:\"embedded;embeddedPrefix:author_\"`\n\tN int `gorm:\"index\"`\n}\n\n" +
		"type Coded struct {\n\tCode string `gorm:\"primaryKey\"`\n\tAuthor `gorm:\"embeddedPrefix:author_\"`\n}\n"
	for typ, want := range map[string]map[string]string{
		"Author": {"ID": `orm:"id,omitzero"`},
		"Post":   {"ID": `orm:"id,omitzero"`, "Author": `orm:"embedded,embeddedprefix:author_"`},
		"Coded":  {"Code": `orm:"code,pk"`},
	} {
		tags, out := portedTags(t, src, typ)
		for field, w := range want {
			if got := tags[field]; got != w {
				t.Errorf("%s.%s: tag %s, want %s\n%s", typ, field, got, w, out)
			}
		}
	}
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := noteWith(notes, "is no key in gorm"); ok {
		t.Errorf("a note about an id column that is no key in the port either: %v", n)
	}
	type author struct {
		ID   int64 `orm:"id,omitzero"`
		Name string
	}
	type post struct {
		ID     int64  `orm:"id,omitzero"`
		Author author `orm:"embedded,embeddedprefix:author_"`
	}
	s, err := orm.SchemaOf[post]()
	if err != nil || s.PK == nil || s.PK.Column != "id" || !s.PK.AutoIncrement || !s.PK.OmitZero {
		t.Errorf("the ported model: %+v, %v; want the generated key id", s, err)
	}
}

// An id field whose gorm ignore entry leaves it a column (-:migration, an
// empty value or one GORM doesn't define) loses the key beside a gorm
// primaryKey, as scan reads it; a primaryKey on a skipped field is no key.
// The original and the ported model resolve to the same columns and key.
func TestPortSourceIDIgnoreBesideGormKey(t *testing.T) {
	cases := []struct {
		typ, id, code   string // the gorm tags of ID and Code
		wantID, wantCod string // the ported tags
	}{
		{"Empty", `gorm:"-:"`, `gorm:"primaryKey"`, `orm:"id,pk:false"`, `orm:"code,pk"`},
		{"Read", `gorm:"-:read"`, `gorm:"primaryKey"`, `orm:"id,pk:false"`, `orm:"code,pk"`},
		{"Mig", `gorm:"-:migration"`, `gorm:"primaryKey"`, `orm:"id,nomigrate,pk:false"`, `orm:"code,pk"`},
		{"EmptyKey", ``, `gorm:"primaryKey;-:"`, `orm:"id,pk:false"`, `orm:"code,pk"`},
		{"SkipKey", ``, `gorm:"primaryKey;-"`, `orm:"id,omitzero"`, `orm:"-"`},
		{"SkipID", `gorm:"-"`, `gorm:"primaryKey"`, `orm:"-"`, `orm:"code,pk"`},
	}
	src := "package m\n"
	for _, c := range cases {
		src += fmt.Sprintf("\ntype %s struct {\n\tID   int64 `%s`\n\tCode string `%s`\n}\n", c.typ, c.id, c.code)
	}
	resolve := func(idTag, codeTag string) (cols, keys []string) {
		s, err := orm.SchemaOfType(reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64](), Tag: reflect.StructTag(idTag)},
			{Name: "Code", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(codeTag)},
		}))
		if err != nil {
			t.Errorf("ID %s, Code %s: %v", idTag, codeTag, err)
			return nil, nil
		}
		for _, f := range s.Fields {
			cols = append(cols, f.Column)
		}
		for _, f := range s.PKs {
			keys = append(keys, f.Column)
		}
		return cols, keys
	}
	for _, c := range cases {
		tags, out := portedTags(t, src, c.typ)
		if tags["ID"] != c.wantID || tags["Code"] != c.wantCod {
			t.Errorf("%s: ID %s, Code %s; want %s, %s\n%s", c.typ, tags["ID"], tags["Code"], c.wantID, c.wantCod, out)
		}
		origCols, origKeys := resolve(c.id, c.code)
		cols, keys := resolve(tags["ID"], tags["Code"])
		if !slices.Equal(cols, origCols) || !slices.Equal(keys, origKeys) {
			t.Errorf("%s: original columns %v key %v, ported columns %v key %v", c.typ, origCols, origKeys, cols, keys)
		}
	}
}

// An autoCreateTime/autoUpdateTime flag ports with its unit on an integer
// field, which orm stamps with the Unix time in that unit, and without one on a
// time field, where gorm ignores the unit and orm rejects it.
func TestPortSourceAutoTimeUnits(t *testing.T) {
	src := "package models\n\nimport (\n\t\"database/sql\"\n\t\"time\"\n)\n\ntype Epoch = int64\n\n" +
		"type Event struct {\n" +
		"\tID      int64\n" +
		"\tCreated int64      `gorm:\"autoCreateTime\"`\n" +
		"\tTouched *uint64    `gorm:\"autoUpdateTime:milli\"`\n" +
		"\tNano    Epoch      `gorm:\"autoCreateTime:nano\"`\n" +
		"\tKept    int64      `gorm:\"autoCreateTime:milli;type:decimal(20,0)\"`\n" +
		"\tOff     int64      `gorm:\"autoCreateTime:false\"`\n" +
		"\tAt      time.Time  `gorm:\"autoCreateTime:milli\"`\n" +
		"\tPtr     *time.Time `gorm:\"autoUpdateTime\"`\n" +
		"\tNull    sql.NullTime `gorm:\"autoUpdateTime:nano\"`\n" +
		"}\n"
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`orm:"created,autocreatetime"`, `orm:"touched,autoupdatetime:milli"`, `orm:"nano,autocreatetime:nano"`,
		`gorm:"autoCreateTime:milli;type:decimal(20,0)"`, `orm:"at,autocreatetime"`, `orm:"ptr,autoupdatetime"`,
		`orm:"null,autoupdatetime"`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("ported source missing %s\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "Off     int64      `") {
		t.Errorf("Off kept a tag, want none\n%s", out)
	}
	var unitNotes []string
	for _, n := range notes {
		if strings.Contains(n.Message, "Unix time") || strings.Contains(n.Message, "unit") {
			unitNotes = append(unitNotes, n.Message)
		}
	}
	slices.Sort(unitNotes)
	want := []string{
		`At: dropped the unit of autocreatetime:milli: gorm ignores it on a time field, and orm rejects it there`,
		`Null: dropped the unit of autoupdatetime:nano: gorm ignores it on a time field, and orm rejects it there`,
	}
	if !slices.Equal(unitNotes, want) {
		t.Errorf("unit notes = %q, want %q", unitNotes, want)
	}
}

// gorm stamps an untagged CreatedAt (on create) and UpdatedAt (on create and
// update) of a time or integer type by name; the port spells the flag out, so
// the model stamps them under either naming strategy. A tag that turns the flag
// off ports the opt-out, which GormNaming would otherwise override by name.
func TestPortSourceAutoTimeByName(t *testing.T) {
	src := "package models\n\nimport \"time\"\n\n" +
		"type Stamps struct {\n" +
		"\tCreatedAt time.Time\n" +
		"\tUpdatedAt int64 `gorm:\"index\"`\n" +
		"}\n\n" +
		"type Post struct {\n" +
		"\tID int64\n" +
		"\tStamps\n" +
		"}\n\n" +
		"type Note struct {\n" +
		"\tID        int64\n" +
		"\tCreatedAt time.Time `gorm:\"autoCreateTime:false\"`\n" +
		"\tUpdatedAt int64     `gorm:\"type:decimal(20,0)\"`\n" +
		"}\n\n" +
		"type Label struct {\n" +
		"\tID        int64\n" +
		"\tCreatedAt string\n" +
		"\tUpdatedAt *time.Time `orm:\"updated_at\"`\n" +
		"}\n"
	out, _, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"CreatedAt time.Time `orm:\"created_at,autocreatetime\"`",
		"UpdatedAt int64     `orm:\"updated_at,index,autoupdatetime\"`",
		"UpdatedAt int64     `gorm:\"type:decimal(20,0);autoUpdateTime\"`",
		"CreatedAt time.Time `orm:\"created_at,autocreatetime:false\"`",
		"CreatedAt string\n",
		"UpdatedAt *time.Time `orm:\"updated_at\"`",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("ported source missing %q\n%s", want, out)
		}
	}
}

// TestPortSourceAutoTimeOfOwnType: a CreatedAt of a type defined over a time is stamped by
// gorm like a time, and a note says when that depends on what the source doesn't show.
func TestPortSourceAutoTimeOfOwnType(t *testing.T) {
	src := "package models\n\nimport (\n\t\"time\"\n\t\"database/sql/driver\"\n\n\t\"example.org/clock\"\n)\n\n" +
		"type Moment time.Time\n\ntype Instant = Moment\n\n" +
		"type LocalTime time.Time\n\nfunc (l LocalTime) Value() (driver.Value, error) { return time.Time(l), nil }\n\n" +
		"type Epoch time.Time\n\nfunc (Epoch) GormDataType() string { return \"int\" }\n\n" +
		"type Boxed struct{ time.Time }\n\nfunc (b *Boxed) Scan(v any) error { return nil }\n\nfunc (b Boxed) Value() (driver.Value, error) { return b.Time, nil }\n\n" +
		"type Gamma struct {\n\tID int64\n\tCreatedAt Boxed\n\tUpdatedAt *Boxed\n}\n\n" +
		"type Alpha struct {\n\tID int64\n\tCreatedAt Instant\n\tUpdatedAt *LocalTime `gorm:\"index\"`\n}\n\n" +
		"type Beta struct {\n\tID int64\n\tCreatedAt Epoch\n\tUpdatedAt clock.Time\n}\n"
	alpha, out := portedTags(t, src, "Alpha")
	if got, want := alpha["CreatedAt"], `orm:"created_at,autocreatetime"`; got != want {
		t.Errorf("Alpha.CreatedAt: %s, want %s\n%s", got, want, out)
	}
	if got, want := alpha["UpdatedAt"], `orm:"updated_at,index,autoupdatetime"`; got != want {
		t.Errorf("Alpha.UpdatedAt: %s, want %s\n%s", got, want, out)
	}
	if beta, _ := portedTags(t, src, "Beta"); beta["CreatedAt"] != "" || beta["UpdatedAt"] != "" {
		t.Errorf("Beta gained tags %v, want none of a type that may be no time\n%s", beta, out)
	}
	if gamma, _ := portedTags(t, src, "Gamma"); gamma["CreatedAt"] != `orm:"created_at,autocreatetime"` || gamma["UpdatedAt"] != `orm:"updated_at,autoupdatetime"` {
		t.Errorf("Gamma has the tags %v, want the stamps of a struct around a time", gamma)
	}
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range notes {
		if strings.Contains(n.Message, "gorm stamps it") || strings.Contains(n.Message, "gorm doesn't stamp it") {
			got = append(got, n.Message)
		}
	}
	want := []string{
		"CreatedAt: gained autocreatetime, because Boxed is a time; gorm doesn't stamp it if the Value of a zero Boxed is neither NULL, a time nor an integer, so remove the option if that is the case",
		"UpdatedAt: gained autoupdatetime, because Boxed is a time; gorm doesn't stamp it if the Value of a zero Boxed is neither NULL, a time nor an integer, so remove the option if that is the case",
		"UpdatedAt: gained autoupdatetime, because LocalTime is a time; gorm doesn't stamp it if the Value of a zero LocalTime is neither NULL, a time nor an integer, so remove the option if that is the case",
		"CreatedAt: gorm stamps it if the GormDataType of Epoch is \"time\", \"int\" or \"uint\"; add autocreatetime if so",
		"UpdatedAt: gorm stamps it if clock.Time is a time, which this source doesn't show; add autoupdatetime if so",
	}
	if !slices.Equal(got, want) {
		t.Errorf("notes\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestPortSourceSoftDeleteUniqueIndexes: a unique index of a soft-delete model is ported
// with includedeleted, since gorm's covers the soft-deleted rows, wherever the soft-delete
// column is: in the model, in gorm.Model or in a base struct, and also when the index is in
// that base struct. A plain index, a unique one with its own predicate on the soft-delete
// column and one of a model without soft delete are ported as they are.
func TestPortSourceSoftDeleteUniqueIndexes(t *testing.T) {
	src := `package m

import (
	"time"

	"example.com/other/base"
	"gorm.io/gorm"
)

type Own struct {
	ID        uint
	Key       string ` + "`gorm:\"unique\"`" + `
	Slug      string ` + "`gorm:\"uniqueIndex\"`" + `
	Plain     string ` + "`gorm:\"index\"`" + `
	A         string ` + "`gorm:\"uniqueIndex:idx_pair,priority:2;index:idx_a\"`" + `
	B         string ` + "`gorm:\"index:idx_pair,unique,priority:1,sort:desc\"`" + `
	Live      string ` + "`gorm:\"uniqueIndex:idx_live,where:deleted_at IS NULL\"`" + `
	LiveToo   string ` + "`gorm:\"uniqueIndex:idx_live\"`" + `
	Some      string ` + "`gorm:\"uniqueIndex:idx_some,where:some <> '';unique\"`" + `
	Comma     string ` + "`gorm:\"type:enum('a','b');uniqueIndex\"`" + `
	Written   string ` + "`gorm:\"uniqueIndex:idx_w,includeDeleted\"`" + `
	DeletedAt gorm.DeletedAt
}

type WithModel struct {
	gorm.Model
	Key string ` + "`gorm:\"uniqueIndex:idx_with_model\"`" + `
}

type Base struct {
	ID   uint
	Code string ` + "`gorm:\"unique\"`" + `
}

type Stamps struct {
	Gone gorm.DeletedAt
}

type FromBase struct {
	Base
	Stamps ` + "`gorm:\"embedded\"`" + `
	Name string ` + "`gorm:\"uniqueIndex:idx_name\"`" + `
}

type Hard struct {
	ID        uint
	Key       string ` + "`gorm:\"unique\"`" + `
	DeletedAt time.Time
}

type Unseen struct {
	base.Model
	ID  uint
	Key string ` + "`gorm:\"unique\"`" + `
}
`
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`orm:"key,uniqueindex::includedeleted"`,
		`orm:"slug,uniqueindex::includedeleted"`,
		`orm:"plain,index"`,
		`orm:"a,uniqueindex:idx_pair:2:includedeleted,index:idx_a"`,
		`orm:"b,uniqueindex:idx_pair:1:desc:includedeleted"`,
		`gorm:"uniqueIndex:idx_live,where:deleted_at IS NULL"`,
		`orm:"live_too,uniqueindex:idx_live"`,
		`gorm:"uniqueIndex:idx_some,includeDeleted,where:some <> '';uniqueIndex:,includeDeleted"`,
		`gorm:"type:enum('a','b');uniqueIndex:,includeDeleted"`,
		`orm:"written,uniqueindex:idx_w:includedeleted"`,
		`orm:"key,uniqueindex:idx_with_model:includedeleted"`,
		`orm:"code,uniqueindex::includedeleted"`,
		`orm:"name,uniqueindex:idx_name:includedeleted"`,
		`orm:"key,unique"`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if n := strings.Count(string(out), `orm:"key,unique"`); n != 2 {
		t.Errorf("%d models without a soft-delete column in sight have a plain unique, want 2", n)
	}
	if i := slices.IndexFunc(notes, func(n Note) bool { return strings.HasPrefix(n.Message, "Unseen embeds base.Model") }); i < 0 || !strings.Contains(notes[i].Message, "includedeleted") {
		t.Errorf("no note on the unique indexes of Unseen: %+v", notes)
	}
}

// TestPortSourceUnsizedText: one note per model names the text columns that hold 255
// characters on MySQL and SQL Server and any number in gorm.
func TestPortSourceUnsizedText(t *testing.T) {
	src := `package m

import (
	"database/sql"
	"gorm.io/gorm"
)

type Kind string

type Set string

func (Set) Value() (any, error) { return nil, nil }

type Model struct {
	gorm.Model
	Notes, More string
	Ptr         *string
	Null        sql.NullString ` + "`gorm:\"not null\"`" + `
	Kind        Kind
	Written     string ` + "`gorm:\"<-:create\"`" + `
	Set         Set
	N           int
	Sized       string ` + "`gorm:\"size:max\"`" + `
	Typed       string ` + "`gorm:\"type:text\"`" + `
	Indexed     string ` + "`gorm:\"index\"`" + `
	Unique      string ` + "`gorm:\"uniqueIndex:ux\"`" + `
	Default     string ` + "`gorm:\"default:x\"`" + `
	Ignored     string ` + "`gorm:\"-\"`" + `
	Native      string ` + "`orm:\"native,size:40\"`" + `
	Tags        []string ` + "`gorm:\"serializer:json\"`" + `
	Coded       string ` + "`gorm:\"serializer:json\"`" + `
	hidden      string
}

type Keyed struct {
	ID   string
	Name string ` + "`gorm:\"size:20\"`" + `
}

type DTO struct{ Name string }
`
	_, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range notes {
		if strings.Contains(n.Message, "255 characters") {
			got = append(got, n.Message)
		}
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "Model: Notes, More, Ptr, Null, Kind, Written have no size: ") || !strings.Contains(got[0], "size:max") {
		t.Errorf("notes on unsized text = %q", got)
	}
}

// A tag value holding a backtick, which only an interpreted string literal can
// carry, is ported to one too: the output parses and reads back the same value.
func TestRewriteTagBacktick(t *testing.T) {
	src := &ast.BasicLit{Kind: token.STRING, Value: "\"json:\\\"n`x\\\" gorm:\\\"column:name;default:a`b\\\"\""}
	for name, lit := range map[string]string{
		"orm tag":  rewriteTag(src, "name,default:a`b"),
		"gorm tag": withGormContent(src, "column:name;default:a`b;autoCreateTime"),
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\ntype T struct{ Name string "+lit+" }", 0)
		if err != nil {
			t.Fatalf("%s: %s does not parse: %v", name, lit, err)
		}
		var got reflect.StructTag
		ast.Inspect(f, func(n ast.Node) bool {
			if fd, ok := n.(*ast.Field); ok && fd.Tag != nil {
				v, err := strconv.Unquote(fd.Tag.Value)
				if err != nil {
					t.Fatal(err)
				}
				got = reflect.StructTag(v)
			}
			return true
		})
		if got.Get("json") != "n`x" || !strings.Contains(got.Get("orm")+got.Get("gorm"), "default:a`b") {
			t.Errorf("%s reads back as %q", name, got)
		}
	}
}

// The ported default brings omitzero with it; an existing orm tag's own default keeps
// its own meaning.
func TestMergeOrmContentDefault(t *testing.T) {
	for _, c := range []struct{ existing, ported, want string }{
		{"name,size:9", "name,default:a,omitzero", "name,default:a,omitzero,size:9"},
		{"name,default:b", "name,default:a,omitzero", "name,default:b"},
		{"name,default:b,omitzero", "name,default:a,omitzero", "name,default:b,omitzero"},
		{"name,omitzero:false", "name,default:a,omitzero", "name,default:a,omitzero:false"},
	} {
		if got := mergeOrmContent(c.existing, c.ported, true); got != c.want {
			t.Errorf("%q with %q = %q, want %q", c.existing, c.ported, got, c.want)
		}
	}
}

// TestPortDeletedAtOmitEmpty: an omitempty, which has no effect on a gorm.DeletedAt,
// is noted when the field becomes a pointer.
func TestPortDeletedAtOmitEmpty(t *testing.T) {
	src := "package models\n\ntype A struct {\n\tID uint\n\tDeletedAt gorm.DeletedAt `json:\"deleted_at,omitempty\"`\n}\n\ntype B struct {\n\tID uint\n\tDeletedAt gorm.DeletedAt `json:\"omitempty\"`\n}\n"
	out, notes, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "DeletedAt *time.Time"); n != 2 {
		t.Errorf("%d fields became *time.Time, want 2:\n%s", n, out)
	}
	found := 0
	for _, n := range notes {
		if strings.HasPrefix(n.Message, "json omitempty") {
			found++
			if !strings.HasPrefix(n.Pos, "5:") {
				t.Errorf("the note is at %s, want the field of A", n.Pos)
			}
		}
	}
	if found != 1 {
		t.Errorf("%d notes on omitempty, want 1; notes: %v", found, notes)
	}
}

// TestPortDeletedAtOff: a gorm.DeletedAt whose soft delete the tag turns off is an ordinary
// column to orm, before the port and after it.
func TestPortDeletedAtOff(t *testing.T) {
	src := "package models\n\ntype A struct {\n\tID uint\n\tKey string `gorm:\"uniqueIndex\"`\n\tDeletedAt gorm.DeletedAt `gorm:\"index;softDelete:false\"`\n}\n\ntype B struct {\n\tID uint\n\tKey string `gorm:\"uniqueIndex\"`\n\tDeletedAt gorm.DeletedAt `orm:\"deleted_at,soft_delete:false\"`\n}\n"
	out, _, err := PortSource([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"*time.Time `orm:\"deleted_at,index\"`", "*time.Time `orm:\"deleted_at,soft_delete:false\"`"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "includedeleted") {
		t.Errorf("a unique index of a model without soft delete says includedeleted:\n%s", out)
	}
}

// A constraint: option ports to the actions it names, or to the constraint alone.
func TestPortSourceConstraints(t *testing.T) {
	src := "package m\n\ntype Tag struct{ ID int64 }\n\n" +
		"type Post struct {\n" +
		"\tID     int64\n" +
		"\tAID    int64\n\tBID *int64\n\tCID int64\n\tDID int64\n\tEID int64\n" +
		"\tA      Tag   `gorm:\"constraint:OnUpdate:CASCADE,OnDelete:SET NULL;\"`\n" +
		"\tB      *Tag  `gorm:\"constraint:fk_post_b,OnDelete:SET NULL\"`\n" +
		"\tC      Tag   `gorm:\"constraint:fk_post_c\"`\n" +
		"\tD      Tag   `gorm:\"constraint:-\"`\n" +
		"\tE      Tag   `gorm:\"constraint:OnDelte:CASCADE\"`\n" +
		"\tTags   []Tag `gorm:\"many2many:post_tags;constraint:OnDelete:CASCADE\"`\n" +
		"}\n"
	tags, out := portedTags(t, src, "Post")
	for field, want := range map[string]string{
		"A": "onDelete:set null,onUpdate:cascade", "B": "onDelete:set null", "C": "constraint:fk", "D": "constraint:-", "Tags": "onDelete:cascade",
	} {
		if !strings.Contains(tags[field], want) || strings.Contains(tags[field], "fk_post") {
			t.Errorf("field %s: tag %s, want %s in it\n%s", field, tags[field], want, out)
		}
	}
	if strings.Contains(tags["E"], "CASCADE") || strings.Contains(tags["E"], "constraint") {
		t.Errorf("a setting that doesn't exist was ported: %s", tags["E"])
	}
}

// TestPortSourceNotesPossibleModel: a struct without an ID and without a gorm tag isn't taken
// for a model, and a note says so when it holds the key of one.
func TestPortSourceNotesPossibleModel(t *testing.T) {
	out, notes, err := PortSource([]byte(`package app

type User struct {
	ID   uint
	Name string
}

type Membership struct {
	UserID uint
	Role   string
}

type LoginRequest struct{ Name, Password string }

type Owned struct{ UserID uint }

type Note struct {
	Owned
	ID uint
}

type Named struct{ UserID uint }

func (Named) TableName() string { return "named" }
`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "(Membership) TableName") {
		t.Errorf("Membership was taken for a model:\n%s", out)
	}
	var got []string
	for _, n := range notes {
		if strings.Contains(n.Message, "not taken for a model") {
			got = append(got, n.Message)
		}
	}
	if len(got) != 1 || !strings.HasPrefix(got[0], "Membership ") || !strings.Contains(got[0], `"memberships"`) {
		t.Errorf("notes %q", got)
	}
}
