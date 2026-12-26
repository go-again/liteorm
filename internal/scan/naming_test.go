package scan

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// gormGolden is testdata/gorm_naming.json, written by tools/gormgolden from
// GORM's own default naming strategy.
type gormGolden struct {
	GormVersion string `json:"gorm_version"`
	Names       []struct {
		In        string `json:"in"`
		Column    string `json:"column"`
		Table     string `json:"table"`
		JoinTable string `json:"join_table"`
		Singular  string `json:"singular"`
	} `json:"names"`
	Indexes []struct {
		Table  string `json:"table"`
		Column string `json:"column"`
		Limit  int    `json:"limit"`
		Name   string `json:"name"`
	} `json:"indexes"`
	ForeignKeys []struct {
		Table    string `json:"table"`
		Relation string `json:"relation"`
		Limit    int    `json:"limit"`
		Name     string `json:"name"`
	} `json:"foreign_keys"`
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
		if got := GormJoinTable(n.In); got != n.JoinTable {
			t.Errorf("GormJoinTable(%q) = %q, GORM %s gives %q", n.In, got, g.GormVersion, n.JoinTable)
		}
		if got := Singular(n.In); got != n.Singular {
			t.Errorf("Singular(%q) = %q, GORM %s gives %q", n.In, got, g.GormVersion, n.Singular)
		}
	}
}

// TestGormForeignKeyNames: a constraint's name is GORM's, shortened to GORM's length for the
// database.
func TestGormForeignKeyNames(t *testing.T) {
	g := loadGormGolden(t)
	short := map[int]int{}
	for _, fk := range g.ForeignKeys {
		full := GormForeignKeyName(fk.Table, fk.Relation)
		if got := FitGormName(full, fk.Limit); got != fk.Name {
			t.Errorf("the constraint of %s.%s in %d characters = %q, GORM %s gives %q", fk.Table, fk.Relation, fk.Limit, got, g.GormVersion, fk.Name)
		}
		if len(full) > fk.Limit {
			short[fk.Limit]++
		}
	}
	if short[63] <= short[64] || short[64] == 0 {
		t.Errorf("golden names past the limit: %v, want some at 64 and more at 63", short)
	}
	if got := FitGormName(strings.Repeat("ä", 65), 0); !utf8.ValidString(got) {
		t.Errorf("a shortened name splits a character: %q", got)
	}
}

func TestConstraintName(t *testing.T) {
	for value, want := range map[string]string{
		"fk_user,OnDelete:CASCADE": "fk_user", "fk-user,": "fk-user", "fk_user": "", "": "", "-": "",
		"OnDelete:CASCADE,OnUpdate:CASCADE": "", ",OnDelete:CASCADE": "", "fk user,OnDelete:CASCADE": "",
	} {
		if got := ConstraintName(value); got != want {
			t.Errorf("ConstraintName(%q) = %q, want %q", value, got, want)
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
	short := map[int]int{}
	for _, ix := range g.Indexes {
		full := GormNaming.IndexName(ix.Table, ix.Column, GormNaming.Column(ix.Column), false)
		if got := FitGormName(full, ix.Limit); got != ix.Name {
			t.Errorf("the index on %s.%s in %d characters = %q, GORM %s gives %q", ix.Table, ix.Column, ix.Limit, got, g.GormVersion, ix.Name)
		}
		if len(full) > ix.Limit {
			short[ix.Limit]++
		}
	}
	if short[63] <= short[64] || short[64] == 0 {
		t.Errorf("golden index names past the limit: %v, want some at 64 and more at 63", short)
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
	for in, want := range map[string]string{"ALBSnippet": "albsnippets", "ChatMsg": "chat_msgs", "Category": "categories", "Person": "people", "HAProxyHTTPSRule": "haproxy_httpsrules"} {
		if got := NativePluralNaming.Table(in); got != want {
			t.Errorf("NativePluralNaming.Table(%q) = %q, want %q", in, got, want)
		}
		if got := NativePluralNaming.Column(in); got != NativeNaming.Column(in) {
			t.Errorf("NativePluralNaming.Column(%q) = %q, want the native %q", in, got, NativeNaming.Column(in))
		}
	}
}

func TestNamingString(t *testing.T) {
	for n, want := range map[Naming]string{NativeNaming: "native", NativePluralNaming: "native-plural", GormNaming: "gorm", 7: "Naming(7)"} {
		if got := n.String(); got != want {
			t.Errorf("Naming(%d).String() = %q, want %q", n, got, want)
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
	ALBSnippetID int64  // untagged: stays native although TLSMode is gorm-tagged
}

type SharedBase struct {
	ID        uint `gorm:"primarykey"`
	DeletedAt *int64
	HTTPSPort int `gorm:"not null"`
}

// mixedModel embeds a struct with gorm-tagged fields; its own untagged field
// still uses the active strategy.
type mixedModel struct {
	SharedBase
	APIKey string
}

type taggedOrmGorm struct {
	TLSMode string `orm:"tlsmode" gorm:"column:tls_mode"` // orm wins over gorm
	LBMode  string `db:"lbmode"`
}

// TestGormRuleIsPerField pins that only a field which itself carries a gorm tag
// gets GORM's name under the default strategy; other fields of the same model,
// and untagged fields of an embedded struct, stay native.
func TestGormRuleIsPerField(t *testing.T) {
	if got := Columns[nativeModel](false); !reflect.DeepEqual(got, []string{"id", "tlsmode"}) {
		t.Errorf("native columns = %v", got)
	}
	if got := Columns[gormTaggedModel](false); !reflect.DeepEqual(got, []string{"id", "tls_mode", "albsnippet_id"}) {
		t.Errorf("gorm-tagged field columns = %v, want only TLSMode on GORM's name", got)
	}
	if got := Columns[mixedModel](false); !reflect.DeepEqual(got, []string{"id", "deleted_at", "http_s_port", "apikey"}) {
		t.Errorf("mixed model columns = %v, want APIKey native (apikey)", got)
	}
	if got := Columns[taggedOrmGorm](false); !reflect.DeepEqual(got, []string{"tlsmode", "lbmode"}) {
		t.Errorf("explicit names = %v", got)
	}

	SetNaming(GormNaming)
	defer SetNaming(NativeNaming)
	if got := Columns[mixedModel](false); !reflect.DeepEqual(got, []string{"id", "deleted_at", "http_s_port", "api_key"}) {
		t.Errorf("mixed model columns under GormNaming = %v, want api_key", got)
	}
}

func TestGenerationAdvancesOnNamingChange(t *testing.T) {
	g := Generation()
	SetNaming(NativeNaming)
	if Generation() == g {
		t.Error("SetNaming did not advance the generation")
	}
	g = Generation()
	SetNaming(NativeNaming)
	if Generation() == g {
		t.Error("setting the same strategy again did not advance the generation")
	}
}

func TestResolveColumnGormFieldIgnoresNaming(t *testing.T) {
	sf, _ := reflect.TypeFor[gormTaggedModel]().FieldByName("TLSMode")
	ci, err := ResolveColumn(sf)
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
	err := ModelError[badFlagFirst](nil)
	want := `liteorm: model badFlagFirst: field ID: the first orm tag token is the column name; did you mean orm:"id,pk,autoincrement"? (for a column named "pk", write orm:"column:pk,autoincrement")`
	if err == nil || err.Error() != want {
		t.Errorf("flag first:\n got %v\nwant %s", err, want)
	}
	err = ModelError[badValueFirst](nil)
	want = `liteorm: model badValueFirst: field Body: the first orm tag token is the column name; did you mean orm:"body,type:text"?`
	if err == nil || err.Error() != want {
		t.Errorf("value first:\n got %v\nwant %s", err, want)
	}
	if _, err := All[badFlagFirst](noRows{}, Mode{}); err == nil {
		t.Error("All over a misshaped model should fail before reading rows")
	}
	if err := ModelError[typeColumn](nil); err != nil {
		t.Fatal(err)
	}
	if got := Columns[typeColumn](false); !reflect.DeepEqual(got, []string{"id", "type", "size"}) {
		t.Errorf("value-option names as columns = %v", got)
	}
	if err := ModelError[escapedColumns](nil); err != nil {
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
	if _, err := ResolveColumn(sf); err == nil {
		t.Error("a positional name plus column: should be rejected")
	}
}

type noRows struct{}

func (noRows) Next() bool                 { return false }
func (noRows) Scan(...any) error          { return nil }
func (noRows) Columns() ([]string, error) { return nil, nil }
func (noRows) Close() error               { return nil }
func (noRows) Err() error                 { return nil }

// TestGormTaggedFieldWithUnnamedOrmTag: an orm or db tag that names no column
// doesn't take a gorm-tagged field off GORM's name; the gorm tag's own column:
// fills the gap too.
func TestGormTaggedFieldWithUnnamedOrmTag(t *testing.T) {
	type m struct {
		APIKey   string `orm:",notnull" gorm:"not null"`
		TLSMode  string `db:",pk" gorm:"not null"`
		HTTPPort int    `orm:",notnull" gorm:"column:listen_port"`
		IPAddr   string `orm:"addr" gorm:"not null"` // the orm name wins
		UIName   string `orm:",notnull"`             // no gorm tag: active strategy
	}
	want := map[string]string{
		"APIKey": "api_key", "TLSMode": "tls_mode", "HTTPPort": "listen_port",
		"IPAddr": "addr", "UIName": "uiname",
	}
	rt := reflect.TypeFor[m]()
	for sf := range rt.Fields() {
		ci, err := ResolveColumn(sf)
		if err != nil || ci.Name != want[sf.Name] {
			t.Errorf("%s resolves to %q, %v; want %q", sf.Name, ci.Name, err, want[sf.Name])
		}
	}
}

// TestGormTagOptionSpellings: gorm tag options resolve through the option
// registry, so every spelling GORM accepts takes effect.
func TestGormTagOptionSpellings(t *testing.T) {
	type m struct {
		Code   int    `gorm:"primary_key"`
		Seq    int    `gorm:"AUTOINCREMENT"`
		Prefs  []byte `gorm:"serializer:json"`
		Legacy string `gorm:"COLUMN:old_name"`
	}
	rt := reflect.TypeFor[m]()
	ci := func(i int) ColumnInfo {
		c, err := ResolveColumn(rt.Field(i))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := ci(0); !c.PK {
		t.Errorf(`gorm:"primary_key" is not a primary key: %+v`, c)
	}
	if c := ci(1); !c.Auto {
		t.Errorf(`gorm:"AUTOINCREMENT" is not auto-increment: %+v`, c)
	}
	if c := ci(2); c.Codec != "json" {
		t.Errorf(`gorm:"serializer:json" codec = %q, want json`, c.Codec)
	}
	if c := ci(3); c.Name != "old_name" {
		t.Errorf(`gorm:"COLUMN:old_name" column = %q, want old_name`, c.Name)
	}
}

// TestGormSerializerBeatsCodec: serializer is GORM's own key, so it wins over
// codec in one gorm tag whatever the order.
func TestGormSerializerBeatsCodec(t *testing.T) {
	type m struct {
		A []byte `gorm:"serializer:json;codec:gob"`
		B []byte `gorm:"codec:gob;serializer:json"`
	}
	rt := reflect.TypeFor[m]()
	for field := range rt.Fields() {
		if ci, err := ResolveColumn(field); err != nil || ci.Codec != "json" {
			t.Errorf("%s codec = %q, %v; want json", field.Name, ci.Codec, err)
		}
	}
}

// A generated native index name fits the 63 bytes every backend keeps: a longer
// one is cut on a character boundary and ends in a hash of the full name.
func TestNativeIndexNameLength(t *testing.T) {
	table := strings.Repeat("t", 40)
	for _, c := range []struct {
		name, column string
		unique       bool
		want         string // the name, or its part before the hash
		hashed       bool
	}{
		{"short", "email", true, "ux_" + table + "_email", false},
		{"at the limit", strings.Repeat("c", 19), false, "ix_" + table + "_" + strings.Repeat("c", 19), false},
		{"past the limit", strings.Repeat("c", 20), false, "ix_" + table + "_" + strings.Repeat("c", 10) + "_", true},
		{"cut inside a character", strings.Repeat("c", 9) + strings.Repeat("é", 10), false, "ix_" + table + "_" + strings.Repeat("c", 9) + "_", true},
	} {
		got := NativeNaming.IndexName(table, "", c.column, c.unique)
		want := c.want
		if c.hashed && len(got) == len(want)+8 {
			want += got[len(want):]
		}
		if got != want || len(got) > 63 || !utf8.ValidString(got) {
			t.Errorf("%s: %q (%d bytes), want %q within 63 bytes (hashed: %v)", c.name, got, len(got), c.want, c.hashed)
		}
		if again := NativePluralNaming.IndexName(table, "", c.column, c.unique); again != got {
			t.Errorf("%s: %q, then %q", c.name, got, again)
		}
	}
	long := strings.Repeat("c", 80)
	seen := map[string]bool{}
	for _, col := range []string{long + "1", long + "2", long} {
		for _, unique := range []bool{true, false} {
			seen[NativeNaming.IndexName(table, "", col, unique)] = true
		}
	}
	if len(seen) != 6 {
		t.Errorf("6 long names shorten to %d different ones: %v", len(seen), seen)
	}
}

// FitIdentifier keeps a name that fits and cuts a longer one to the limit, on a
// character boundary, with a hash that keeps two of them apart.
func TestFitIdentifier(t *testing.T) {
	for _, limit := range []int{20, 63, 64, 128} {
		fits := strings.Repeat("n", limit)
		if got := FitIdentifier(fits, limit); got != fits {
			t.Errorf("limit %d: a name of that length became %q", limit, got)
		}
		a, b := FitIdentifier(fits+"1", limit), FitIdentifier(fits+"2", limit)
		if len(a) != limit || len(b) != limit || a == b {
			t.Errorf("limit %d: %q and %q, want two names of %d bytes", limit, a, b, limit)
		}
		if got := FitIdentifier(strings.Repeat("é", limit), limit); len(got) > limit || !utf8.ValidString(got) {
			t.Errorf("limit %d: %q (%d bytes) is no valid name within it", limit, got, len(got))
		}
	}
}
