package scan

import (
	"reflect"
	"testing"
)

type tagForms struct {
	GormLast    string   `gorm:"column:a;column:b"`
	OrmCol      string   `orm:"column:c"`
	OrmLast     string   `orm:",column:first,column:second"`
	OrmCodec    []string `orm:"d,serializer:gob,codec:json"`
	GormCodec   []string `gorm:"column:e;codec:json;codec:gob"`
	GormSer     []string `gorm:"SERIALIZER:json;codec:gob"`
	GormEmpty   []string `gorm:"serializer:;codec:gob"`
	GormBare    []string `gorm:"serializer:json;codec"`
	GormNoAuto  int64    `gorm:"column:p;primaryKey;noauto"`
	OrmOverGorm string   `orm:"f" gorm:"column:g;primaryKey"`
	DBOverOrm   string   `db:"h" orm:"i,pk"`
	OrmAuto     int64    `orm:"j,pk,auto"`
	OrmNoAuto   int64    `orm:"k,primary_key,noauto"`
	Spaced      string   `gorm:" column : l ; primaryKey "`
	OrmSkip     string   `orm:"-" gorm:"column:m"`
	GormMig     string   `gorm:"-:migration;column:n"`
	DBSkip      string   `db:"-" orm:"o"`
	EmptyGorm   string   `gorm:""`
}

// TestResolveColumnTagForms: which tag decides a column, and which of several
// spellings or repeats of an option wins.
func TestResolveColumnTagForms(t *testing.T) {
	want := map[string]ColumnInfo{
		"GormLast":    {Name: "b"},
		"OrmCol":      {Name: "c"},
		"OrmLast":     {Name: "second"},
		"OrmCodec":    {Name: "d", Codec: "json"},
		"GormCodec":   {Name: "e", Codec: "gob"},
		"GormSer":     {Name: "gorm_ser", Codec: "json"},
		"GormEmpty":   {Name: "gorm_empty", Codec: "gob"},
		"GormBare":    {Name: "gorm_bare", Codec: "json"},
		"GormNoAuto":  {Name: "p", PK: true, Auto: true},
		"OrmOverGorm": {Name: "f"},
		"DBOverOrm":   {Name: "h"},
		"OrmAuto":     {Name: "j", PK: true, Auto: true},
		"OrmNoAuto":   {Name: "k", PK: true},
		"Spaced":      {Name: "l", PK: true},
		"OrmSkip":     {Skip: true},
		"GormMig":     {Name: "n"},
		"DBSkip":      {Skip: true},
		"EmptyGorm":   {Name: "empty_gorm"},
	}
	rt := reflect.TypeFor[tagForms]()
	for i := range rt.NumField() {
		sf := rt.Field(i)
		got, err := ResolveColumn(sf)
		if err != nil || got != want[sf.Name] {
			t.Errorf("%s = %+v, %v; want %+v", sf.Name, got, err, want[sf.Name])
		}
	}
}

type embedForms struct {
	GormShort    TagInner `gorm:"embed;prefix:gs_"`
	GormPrefix   TagInner `gorm:"embedded;PREFIX:gp_"`
	OrmShort     TagInner `orm:"embed,prefix:os_"`
	OrmOverGorm  TagInner `orm:"embedded,prefix:o_" gorm:"embeddedPrefix:g_"`
	GormFills    TagInner `orm:"embedded" gorm:"embeddedPrefix:gf_"`
	OrmEmpty     TagInner `orm:"embedded,prefix:" gorm:"embeddedPrefix:g_"`
	OrmLast      TagInner `orm:"embedded,prefix:a_,embeddedprefix:b_"`
	PrefixAlone  TagInner `gorm:"embeddedPrefix:x_"`
	GormEmbedded TagInner `orm:"fk:id" gorm:"embedded"`
}

// TestEmbeddedInfoTagForms: every spelling of the embed options works in both
// tags, and an orm prefix, even an empty one, beats the gorm one.
func TestEmbeddedInfoTagForms(t *testing.T) {
	type info struct {
		prefix string
		emb    bool
	}
	want := map[string]info{
		"GormShort":    {"gs_", true},
		"GormPrefix":   {"gp_", true},
		"OrmShort":     {"os_", true},
		"OrmOverGorm":  {"o_", true},
		"GormFills":    {"gf_", true},
		"OrmEmpty":     {"", true},
		"OrmLast":      {"b_", true},
		"PrefixAlone":  {"", false},
		"GormEmbedded": {"", true},
	}
	rt := reflect.TypeFor[embedForms]()
	for i := range rt.NumField() {
		sf := rt.Field(i)
		prefix, emb := EmbeddedInfo(sf)
		if (info{prefix, emb}) != want[sf.Name] {
			t.Errorf("%s = (%q, %v), want %+v", sf.Name, prefix, emb, want[sf.Name])
		}
	}
}

// TestParseGormTagKeepsSpelling: the map is keyed by each option as written,
// lower-cased; aliases are not resolved and a later repeat wins.
func TestParseGormTagKeepsSpelling(t *testing.T) {
	got := ParseGormTag("primaryKey; ForeignKey:OwnerID ;serializer:json;<-:create;size:1;SIZE:2;;check:a:b")
	want := map[string]string{
		"primarykey": "", "foreignkey": "OwnerID", "serializer": "json", "<-": "create", "size": "2", "check": "a:b",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseGormTag = %q, want %q", got, want)
	}
}

// TestFieldAccessTagForms: a field's permissions come from the orm tag when it
// has one, else from the gorm tag, with gorm's reading of -> and <-.
func TestFieldAccessTagForms(t *testing.T) {
	type m struct {
		Plain     string
		OrmOnly   string `orm:"a" gorm:"->"`
		GormFalse string `gorm:"->:FALSE"`
		GormOther string `gorm:"->:no"`
		WriteOff  string `gorm:"<-:False"`
		Both      string `gorm:"<-:create,update"`
		Bare      string `gorm:"->;<-"`
		OrmPerm   string `orm:"b,<-:update,writeonly"`
	}
	want := map[string]Access{
		"Plain":     {Read: true, Create: true, Update: true},
		"OrmOnly":   {Read: true, Create: true, Update: true},
		"GormFalse": {},
		"GormOther": {Read: true},
		"WriteOff":  {Read: true},
		"Both":      {Read: true, Create: true, Update: true},
		"Bare":      {Read: true, Create: true, Update: true},
		"OrmPerm":   {Update: true},
	}
	rt := reflect.TypeFor[m]()
	for i := range rt.NumField() {
		if sf := rt.Field(i); FieldAccess(sf) != want[sf.Name] {
			t.Errorf("%s = %+v, want %+v", sf.Name, FieldAccess(sf), want[sf.Name])
		}
	}
}

// TestCodecFieldIsNotAnEmbed: a struct field whose tag names a codec is a
// column, never flattened or a relation, however the tag spells the codec.
func TestCodecFieldIsNotAnEmbed(t *testing.T) {
	type m struct {
		A TagInner `gorm:"embedded;serializer:json"`
		B TagInner `gorm:"embedded;serializer:json;codec"`
		D TagInner `orm:"d,embedded,serializer:json"`
	}
	want := map[string]bool{"A": true, "B": true, "D": true}
	rt := reflect.TypeFor[m]()
	for i := range rt.NumField() {
		sf := rt.Field(i)
		_, emb := EmbeddedInfo(sf)
		if emb == want[sf.Name] || IsRelationField(sf) {
			t.Errorf("%s: embedded = %v, relation = %v; want codec column %v", sf.Name, emb, IsRelationField(sf), want[sf.Name])
		}
	}
}
