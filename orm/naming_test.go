package orm_test

import (
	"database/sql"
	"strings"
	"testing"

	"liteorm.org/orm"
)

type plUser struct{ ID int64 }
type plCategory struct{ ID int64 }
type plBox struct{ ID int64 }
type plUserProfile struct{ ID int64 }
type plPerson struct{ ID int64 }
type plQuiz struct{ ID int64 }

type plExplicit struct{ ID int64 }

func (plExplicit) TableName() string { return "my_explicit" }

func tableOf[T any](t *testing.T) string {
	t.Helper()
	s, err := orm.SchemaOf[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s.Table
}

func TestUsePluralTableNames(t *testing.T) {
	// Default (off): exact snake_case singular.
	if got := tableOf[plUser](t); got != "pl_user" {
		t.Fatalf("default table name = %q, want pl_user", got)
	}

	orm.UsePluralTableNames(true)
	t.Cleanup(func() { orm.UsePluralTableNames(false) })
	// The default z->es rule gives the wrong plural for "quiz"; register the real
	// one. (Keyed on the bare last segment, so it applies to the pl_quiz table.)
	orm.RegisterPlural("quiz", "quizzes")

	for _, tc := range []struct{ got, want string }{
		{tableOf[plUser](t), "pl_users"},
		{tableOf[plCategory](t), "pl_categories"},
		{tableOf[plBox](t), "pl_boxes"},
		{tableOf[plUserProfile](t), "pl_user_profiles"},
		{tableOf[plPerson](t), "pl_people"},     // built-in irregular (person -> people)
		{tableOf[plQuiz](t), "pl_quizzes"},      // RegisterPlural override of the rule
		{tableOf[plExplicit](t), "my_explicit"}, // explicit TableName always wins
	} {
		if tc.got != tc.want {
			t.Errorf("table name = %q, want %q", tc.got, tc.want)
		}
	}

	// Toggling back restores the singular default (the cache was reset).
	orm.UsePluralTableNames(false)
	if got := tableOf[plUser](t); got != "pl_user" {
		t.Errorf("after toggle off, table name = %q, want pl_user", got)
	}
}

type HAProxyHTTPSRule struct{ ID int64 }
type Person struct{ ID int64 }
type ChatMsg struct{ ID int64 }

func TestGormNamingTableNames(t *testing.T) {
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	for _, tc := range []struct{ got, want string }{
		{tableOf[HAProxyHTTPSRule](t), "ha_proxy_http_s_rules"},
		{tableOf[Person](t), "people"},
		{tableOf[ChatMsg](t), "chat_msgs"},
		{tableOf[plExplicit](t), "my_explicit"}, // explicit TableName always wins
	} {
		if tc.got != tc.want {
			t.Errorf("GormNaming table name = %q, want %q", tc.got, tc.want)
		}
	}
	// UsePluralTableNames is a native-naming option; GORM's plurals are unaffected.
	orm.UsePluralTableNames(true)
	t.Cleanup(func() { orm.UsePluralTableNames(false) })
	if got := tableOf[HAProxyHTTPSRule](t); got != "ha_proxy_http_s_rules" {
		t.Errorf("GormNaming with plural option = %q", got)
	}
	orm.UseNamingStrategy(orm.NativeNaming)
	if got := tableOf[HAProxyHTTPSRule](t); got != "haproxy_httpsrules" {
		t.Errorf("native plural table name = %q, want haproxy_httpsrules (unchanged)", got)
	}
}

// APIClient / APIToken are untagged: their key columns follow the strategy.
type APIClient struct {
	ID     int64
	Tokens []APIToken
}

type APIToken struct {
	ID          int64
	APIClientID int64
	APIClient   APIClient
}

func TestRelationKeysFollowNaming(t *testing.T) {
	for _, tc := range []struct {
		strategy orm.NamingStrategy
		fk       string
	}{
		{orm.NativeNaming, "apiclient_id"},
		{orm.GormNaming, "api_client_id"},
	} {
		orm.UseNamingStrategy(tc.strategy)
		tok, err := orm.SchemaOf[APIToken]()
		if err != nil {
			t.Fatalf("strategy %d: %v", tc.strategy, err)
		}
		if rel := tok.Relations["APIClient"]; rel == nil || rel.Kind != orm.RelBelongsTo || rel.OwnerKey != tc.fk {
			t.Errorf("strategy %d: belongs-to = %+v, want owner key %q", tc.strategy, rel, tc.fk)
		}
		cl, err := orm.SchemaOf[APIClient]()
		if err != nil {
			t.Fatalf("strategy %d: %v", tc.strategy, err)
		}
		if rel := cl.Relations["Tokens"]; rel == nil || rel.Kind != orm.RelHasMany || rel.TargetKey != tc.fk {
			t.Errorf("strategy %d: has-many = %+v, want target key %q", tc.strategy, rel, tc.fk)
		}
	}
	orm.UseNamingStrategy(orm.NativeNaming)
}

type misshapedTag struct {
	ID int64 `orm:"pk"`
}

func TestSchemaRejectsMisshapedTag(t *testing.T) {
	_, err := orm.SchemaOf[misshapedTag]()
	want := `orm: model misshapedTag: field ID: the first orm tag token is the column name; did you mean orm:"id,pk"? (for a column named "pk", write orm:"column:pk")`
	if err == nil || err.Error() != want {
		t.Errorf("SchemaOf error =\n %v\nwant\n %s", err, want)
	}
}

// GPU and SKU are initialism-ending type names: GORM names their key fields
// GPUID and SKUID "gp_uid" and "sk_uid" (the trailing UID is an initialism),
// not "gpu_id" / "sku_id".
type GPU struct {
	ID   int64
	Jobs []GPUJob
}

type GPUJob struct {
	ID    int64
	GPUID int64
	GPU   GPU
}

func TestRelationKeysUseGormFieldNames(t *testing.T) {
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	job, err := orm.SchemaOf[GPUJob]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := job.Relations["GPU"]; rel == nil || rel.Kind != orm.RelBelongsTo || rel.OwnerKey != "gp_uid" {
		t.Errorf("GPUJob.GPU = %+v, want belongs-to on gp_uid", rel)
	}
	gpu, err := orm.SchemaOf[GPU]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := gpu.Relations["Jobs"]; rel == nil || rel.Kind != orm.RelHasMany || rel.TargetKey != "gp_uid" {
		t.Errorf("GPU.Jobs = %+v, want has-many on gp_uid", rel)
	}
}

// Under the default strategy a key field that carries a gorm tag has GORM's
// name; inference accepts it as well as the native name.
type SKU struct {
	ID    int64
	Items []SKUItem
}

type SKUItem struct {
	ID    int64
	SKUID int64 `gorm:"not null"` // sk_uid
	SKU   SKU
}

type Rack struct {
	ID int64
}

type RackSlot struct {
	ID     int64
	RackID int64 // rack_id: native and GORM agree
	Rack   Rack
}

type TwoKeys struct {
	ID       int64
	SKUID    int64 `gorm:"not null"` // sk_uid
	LegacyID int64 `orm:"sku_id"`
	SKU      SKU
}

type NoKey struct {
	ID  int64
	SKU SKU
}

func TestRelationKeyCandidatesUnderNativeNaming(t *testing.T) {
	item, err := orm.SchemaOf[SKUItem]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := item.Relations["SKU"]; rel == nil || rel.Kind != orm.RelBelongsTo || rel.OwnerKey != "sk_uid" {
		t.Errorf("SKUItem.SKU = %+v, want belongs-to on GORM's sk_uid", rel)
	}
	sku, err := orm.SchemaOf[SKU]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := sku.Relations["Items"]; rel == nil || rel.Kind != orm.RelHasMany || rel.TargetKey != "sk_uid" {
		t.Errorf("SKU.Items = %+v, want has-many on sk_uid", rel)
	}
	slot, err := orm.SchemaOf[RackSlot]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := slot.Relations["Rack"]; rel == nil || rel.OwnerKey != "rack_id" {
		t.Errorf("RackSlot.Rack = %+v, want rack_id", rel)
	}
	if _, err := orm.SchemaOf[TwoKeys](); err == nil || !strings.Contains(err.Error(), `both "sku_id" and "sk_uid" exist`) {
		t.Errorf("TwoKeys error = %v, want an ambiguity naming both keys", err)
	}
	if _, err := orm.SchemaOf[NoKey](); err == nil || !strings.Contains(err.Error(), `"sku_id" or "sk_uid"`) {
		t.Errorf("NoKey error = %v, want both candidates named", err)
	}
}

type regOwner struct {
	ID    int64
	Items []regItem `orm:"ForeignKey:OwnerRef"` // alias, any case
	Tags  []regItem `gorm:"foreignKey:OwnerRef"`
}

type regItem struct {
	ID        int64
	OwnerRef  int64
	DeletedAt sql.NullTime `gorm:"softDelete"`
	Note      string       `gorm:"NOT NULL"`
}

// TestOptionRegistryAliases: column and relation options resolve through one
// registry, so every accepted spelling (orm or gorm, any case) is honoured.
func TestOptionRegistryAliases(t *testing.T) {
	o, err := orm.SchemaOf[regOwner]()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Items", "Tags"} {
		if rel := o.Relations[name]; rel == nil || rel.TargetKey != "owner_ref" {
			t.Errorf("%s = %+v, want has-many on owner_ref", name, rel)
		}
	}
	it, err := orm.SchemaOf[regItem]()
	if err != nil {
		t.Fatal(err)
	}
	if it.SoftDelete == nil || it.SoftDelete.Column != "deleted_at" {
		t.Errorf("gorm softDelete not recognised: %+v", it.SoftDelete)
	}
	for _, f := range it.Fields {
		if f.GoName == "Note" && !f.NotNull {
			t.Error("gorm NOT NULL not recognised")
		}
	}
}

type precOwner struct {
	ID        int64
	CanonLast []regItem `orm:"foreignkey:Wrong,fk:OwnerRef"` // an alias and its canonical key are one option
	AliasLast []regItem `orm:"fk:Wrong,foreignkey:OwnerRef"`
	EmptyFrst []regItem `orm:"fk:,fk:OwnerRef"`
	GormLast  []regItem `gorm:"foreignKey:Wrong;foreignKey:OwnerRef"`
	GormEmpty []regItem `gorm:"foreignKey:;foreignKey:OwnerRef"`
}

// TestRelationOptionPrecedence: a repeated relation option takes its last
// value in an orm or gorm tag, an alias counting as its canonical key.
func TestRelationOptionPrecedence(t *testing.T) {
	s, err := orm.SchemaOf[precOwner]()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CanonLast", "AliasLast", "EmptyFrst", "GormLast", "GormEmpty"} {
		if rel := s.Relations[name]; rel == nil || rel.TargetKey != "owner_ref" {
			t.Errorf("%s = %+v, want has-many on owner_ref", name, rel)
		}
	}
}

type polyAmbOwner struct {
	ID    int64
	Items []polyAmbItem `orm:"polymorphic:APIUser"`
}

type polyAmbItem struct {
	ID          int64
	APIUserID   int64  `orm:"api_user_id"`
	APIUserType string `orm:"apiuser_type"`
	Kind        string `orm:"api_user_type"` // GORM's name for the type column too
}

type polyMissOwner struct {
	ID    int64
	Items []polyMissItem `orm:"polymorphic:APIUser"`
}

type polyMissItem struct {
	ID        int64
	APIUserID int64 `orm:"api_user_id"` // no type column
}

// TestPolymorphicKeyErrors: a polymorphic type-column ambiguity is reported as
// such, and a missing column names only what is missing.
func TestPolymorphicKeyErrors(t *testing.T) {
	_, err := orm.SchemaOf[polyAmbOwner]()
	if err == nil || !strings.Contains(err.Error(), `ambiguous polymorphic type column: both "apiuser_type" and "api_user_type" exist`) ||
		strings.Contains(err.Error(), "foreign key") {
		t.Errorf("ambiguous type column error = %v", err)
	}
	_, err = orm.SchemaOf[polyMissOwner]()
	if err == nil || !strings.Contains(err.Error(), `needs a type column "apiuser_type" or "api_user_type"`) ||
		strings.Contains(err.Error(), "both") || strings.Contains(err.Error(), "id column") {
		t.Errorf("missing type column error = %v", err)
	}
}

type plOctopus struct{ ID int64 }

// TestRegisterPluralRefreshesResolvedSchemas: a schema resolved before
// RegisterPlural picks up the new plural afterwards.
func TestRegisterPluralRefreshesResolvedSchemas(t *testing.T) {
	orm.UsePluralTableNames(true)
	t.Cleanup(func() { orm.UsePluralTableNames(false) })
	before := tableOf[plOctopus](t)
	orm.RegisterPlural("octopus", "octopodes")
	if got := tableOf[plOctopus](t); got != "pl_octopodes" {
		t.Errorf("table after RegisterPlural = %q (was %q), want pl_octopodes", got, before)
	}
}

type m2mTagOwner struct {
	ID     int64
	Bare   []m2mTagItem `orm:"m2m,many2many:owner_items"` // a set value beats a bare key
	Canon  []m2mTagItem `orm:"many2many:alias_items,m2m:canon_items"`
	GormJT []m2mTagItem `gorm:"many2many:gorm_items"`
}

type m2mTagItem struct{ ID int64 }

// TestM2MTableFromMixedSpellings: a bare m2m next to many2many:x names x, and
// m2m beats its many2many alias when both carry a value.
func TestM2MTableFromMixedSpellings(t *testing.T) {
	s, err := orm.SchemaOf[m2mTagOwner]()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"Bare": "owner_items", "Canon": "canon_items", "GormJT": "gorm_items"} {
		if rel := s.Relations[name]; rel == nil || rel.Kind != orm.RelManyToMany || rel.JoinTable != want {
			t.Errorf("%s = %+v, want many-to-many through %s", name, rel, want)
		}
	}
}

type polyNoneOwner struct {
	ID    int64
	Items []polyNoneItem `orm:"polymorphic:Owner"`
}

type polyNoneItem struct{ ID int64 }

// TestPolymorphicMissingBothColumns: with neither column present the error
// names both and asks to add them.
func TestPolymorphicMissingBothColumns(t *testing.T) {
	_, err := orm.SchemaOf[polyNoneOwner]()
	if err == nil || !strings.Contains(err.Error(), `needs an id column "owner_id" and a type column "owner_type" — add them or set polymorphicId/polymorphicType`) {
		t.Errorf("error = %v", err)
	}
	_, err = orm.SchemaOf[polyMissOwner]()
	if err == nil || !strings.Contains(err.Error(), "— add it or set polymorphicType") {
		t.Errorf("single missing column error = %v", err)
	}
}

// TestUnknownNamingStrategyIsNative: a NamingStrategy value other than the two
// constants derives native names.
func TestUnknownNamingStrategyIsNative(t *testing.T) {
	orm.UseNamingStrategy(orm.NamingStrategy(7))
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	if got := tableOf[HAProxyHTTPSRule](t); got != "haproxy_httpsrule" {
		t.Errorf("table name = %q, want haproxy_httpsrule", got)
	}
	tok, err := orm.SchemaOf[APIToken]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := tok.Relations["APIClient"]; rel == nil || rel.OwnerKey != "apiclient_id" {
		t.Errorf("belongs-to = %+v, want owner key apiclient_id", rel)
	}
}
