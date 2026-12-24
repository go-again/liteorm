package orm

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

func schemaColumns(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	s, err := SchemaOfType(typ)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(s.Fields))
	for i, f := range s.Fields {
		out[i] = f.Column
	}
	return out
}

func fieldByGo(t *testing.T, s *Schema, goName string) *Field {
	t.Helper()
	for _, f := range s.Fields {
		if f.GoName == goName {
			return f
		}
	}
	t.Fatalf("%s has no column field %s", s.Table, goName)
	return nil
}

// --- migration-only skip ---

type noMigrateModel struct {
	ID       int64
	Name     string
	Legacy   string `gorm:"column:legacy;-:migration"`
	Computed string `orm:"computed,nomigrate"`
	Dropped  string `gorm:"-"`
	Gone     string `gorm:"-:all"`
}

func (noMigrateModel) TableName() string { return "nomig" }

func TestNoMigrateFieldsAreColumns(t *testing.T) {
	s, err := SchemaOf[noMigrateModel]()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := schemaColumns(t, s.Type), []string{"id", "name", "legacy", "computed"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	for _, name := range []string{"Legacy", "Computed"} {
		f := fieldByGo(t, s, name)
		if !f.NoMigrate || !f.Readable || !f.Writable {
			t.Errorf("%s: NoMigrate=%v Readable=%v Writable=%v, want all true", name, f.NoMigrate, f.Readable, f.Writable)
		}
	}
	if fieldByGo(t, s, "Name").NoMigrate {
		t.Error("Name must not be NoMigrate")
	}
	if got := s.CreateColumns(); !reflect.DeepEqual(got, []string{"id", "name", "legacy", "computed"}) {
		t.Errorf("CreateColumns = %v", got)
	}
}

func TestNoMigrateFieldsLeftOutOfCreateTable(t *testing.T) {
	s, err := SchemaOf[noMigrateModel]()
	if err != nil {
		t.Fatal(err)
	}
	ddl := createTableSQL(s, sqlgen.Postgres, nil)
	if strings.Contains(ddl, "legacy") || strings.Contains(ddl, "computed") {
		t.Fatalf("CREATE TABLE includes a nomigrate column:\n%s", ddl)
	}
	if !strings.Contains(ddl, `"name"`) {
		t.Fatalf("CREATE TABLE lacks name:\n%s", ddl)
	}
}

type noMigratePK struct {
	ID int64 `orm:"id,pk,nomigrate"`
}

type noMigrateIndexed struct {
	ID   int64
	Code string `orm:"code,unique,nomigrate"`
}

type noMigrateGormIndexed struct {
	ID   int64
	Code string `gorm:"index;-:migration"`
}

type noMigrateSoftDelete struct {
	ID        int64
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete,nomigrate"`
}

func TestNoMigrateRejectsMigrationOnlyOptions(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[noMigratePK](),
		reflect.TypeFor[noMigrateIndexed](),
		reflect.TypeFor[noMigrateGormIndexed](),
		reflect.TypeFor[noMigrateSoftDelete](),
	} {
		_, err := SchemaOfType(typ)
		if err == nil || !strings.Contains(err.Error(), "nomigrate") {
			t.Errorf("%s: err = %v, want a nomigrate error", typ.Name(), err)
		}
	}
}

// --- unknown orm tag options ---

type unknownOption struct {
	ID   int64
	Name string `orm:"name,uniq"`
}

type unknownRelationOption struct {
	ID    int64
	Items []unknownItem `orm:"foreign:owner_id"`
}

type unknownItem struct {
	ID                      int64
	UnknownRelationOptionID int64
}

type unknownEmbedOption struct {
	ID   int64
	Addr embeddedAddr `orm:"embedded,prefx:a_"`
}

func TestUnknownOrmTagOptionIsAnError(t *testing.T) {
	cases := []struct {
		typ    reflect.Type
		field  string
		option string
	}{
		{reflect.TypeFor[unknownOption](), "Name", "uniq"},
		{reflect.TypeFor[unknownRelationOption](), "Items", "foreign"},
		{reflect.TypeFor[unknownEmbedOption](), "Addr", "prefx"},
	}
	for _, c := range cases {
		_, err := SchemaOfType(c.typ)
		if err == nil {
			t.Errorf("%s: want an error for option %q", c.typ.Name(), c.option)
			continue
		}
		for _, want := range []string{c.typ.Name(), c.field, c.option} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not name %q", c.typ.Name(), err, want)
			}
		}
	}
}

type gormUnknownOption struct {
	ID   int64
	Name string `gorm:"size:64;comment:the name;precision:3;autoIncrementIncrement:2"`
}

func TestUnknownGormTagOptionIsAccepted(t *testing.T) {
	if _, err := SchemaOf[gormUnknownOption](); err != nil {
		t.Fatal(err)
	}
}

// documentedOptions spells every column option the orm tag documents, each
// alias included.
type documentedOptions struct {
	ID       int64        `orm:"id,pk,autoincrement"`
	Col      string       `orm:",column:col"`
	A        string       `orm:"a,unique,notnull,not null"`
	B        string       `orm:"b,default:x,size:10,type:varchar(10),check:b <> ''"`
	C        string       `orm:"c,index,index:ix_c:2,uniqueindex,uniqueindex:ux_c"`
	Raw      []string     `orm:"raw,codec:json,serializer:json"`
	Created  time.Time    `orm:"created,autocreatetime"`
	Updated  time.Time    `orm:"updated,autoupdatetime"`
	Deleted  sql.NullTime `orm:"deleted,soft_delete"`
	RO       string       `orm:"ro,readonly"`
	WO       string       `orm:"wo,writeonly"`
	NoMig    string       `orm:"no_mig,nomigrate"`
	Perm     string       `orm:"perm,->:false,<-:false"`
	Embedded embeddedAddr `orm:"embedded,embeddedprefix:e_"`
	Embed    embeddedAddr `orm:"embed,prefix:f_"`
	Owner    *docOwner    `orm:"fk:owner_id,references:id,constraint:fk"`
	OwnerID  int64
	Tags     []docTag  `orm:"m2m:doc_tags,joinfk:doc_id,joinref:tag_id"`
	Tags2    []docTag  `orm:"many2many:doc_tags2,joinforeignkey:doc_id,joinreferences:tag_id"`
	Toys     []docToy  `orm:"polymorphic:Owner,polymorphicid:owner_id,polymorphictype:owner_type,polymorphicvalue:docs"`
	Toys2    []docToy2 `orm:"poly:Holder"`
	Kids     []docKid  `orm:"foreignkey:DocID,ref:ID"`
}

type docOwner struct{ ID int64 }

type docTag struct{ ID int64 }

type docToy struct {
	ID        int64
	OwnerID   int64
	OwnerType string
}

type docToy2 struct {
	ID         int64
	HolderID   int64
	HolderType string
}

type docKid struct {
	ID    int64
	DocID int64
}

type docPKAlias struct {
	Key int64 `orm:"key,primarykey,noauto"`
}

type docPKAlias2 struct {
	Key int64 `orm:"key,primary_key,auto"`
}

type docSoftDeleteAlias struct {
	ID      int64
	Deleted sql.NullTime `orm:"deleted,softdelete"`
}

func TestDocumentedOrmTagOptionsAccepted(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[documentedOptions](),
		reflect.TypeFor[docPKAlias](),
		reflect.TypeFor[docPKAlias2](),
		reflect.TypeFor[docSoftDeleteAlias](),
	} {
		if _, err := SchemaOfType(typ); err != nil {
			t.Errorf("%s: %v", typ.Name(), err)
		}
	}
}

// --- generic sql.Null[T] ---

type genericNulls struct {
	ID    int64
	I64   sql.Null[int64]
	I32   sql.Null[int32]
	Str   sql.Null[string]
	When  sql.Null[time.Time]
	F64   sql.Null[float64]
	Flag  sql.Null[bool]
	Bytes sql.Null[[]byte]
	Ptr   *sql.Null[int64]
}

func TestGenericNullColumnTypes(t *testing.T) {
	s, err := SchemaOf[genericNulls]()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"I64": "BIGINT", "I32": "INTEGER", "Str": "TEXT", "When": "TIMESTAMPTZ",
		"F64": "DOUBLE PRECISION", "Flag": "BOOLEAN", "Bytes": "BYTEA", "Ptr": "BIGINT",
	}
	for name, typ := range want {
		if got := columnType(fieldByGo(t, s, name), sqlgen.Postgres); got != typ {
			t.Errorf("%s: column type %s, want %s", name, got, typ)
		}
	}
}

// --- embeds ---

// EmbAddr is exported: an anonymous embed of an unexported type is an
// unexported field, which is never a column.
type EmbAddr struct {
	Street string
	City   string
}

type anonPrefixed struct {
	ID      int64
	EmbAddr `orm:",prefix:home_"`
}

type anonGormPrefixed struct {
	ID      int64
	EmbAddr `gorm:"embeddedPrefix:work_"`
}

type anonSkipped struct {
	ID      int64
	EmbAddr `orm:"-"`
}

type anonGormSkipped struct {
	ID      int64
	EmbAddr `gorm:"-"`
}

type namedGormEmbedded struct {
	ID   int64
	Addr embeddedAddr `gorm:"Embedded;EmbeddedPrefix:addr_"`
}

type skippedRelation struct {
	ID    int64
	Owner *docOwner `orm:"-"`
	Kids  []docKid  `gorm:"-"`
}

func TestEmbedColumnNames(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		want []string
	}{
		{reflect.TypeFor[anonPrefixed](), []string{"id", "home_street", "home_city"}},
		{reflect.TypeFor[anonGormPrefixed](), []string{"id", "work_street", "work_city"}},
		{reflect.TypeFor[anonSkipped](), []string{"id"}},
		{reflect.TypeFor[anonGormSkipped](), []string{"id"}},
		{reflect.TypeFor[namedGormEmbedded](), []string{"id", "addr_street", "addr_city"}},
	}
	for _, c := range cases {
		if got := schemaColumns(t, c.typ); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: columns = %v, want %v", c.typ.Name(), got, c.want)
		}
	}
}

func TestSkippedRelationFieldIsNotARelation(t *testing.T) {
	s, err := SchemaOf[skippedRelation]()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Relations) != 0 {
		t.Fatalf("relations = %v, want none", s.Relations)
	}
}

// --- codec fields of struct type ---

type codecStructs struct {
	ID     int64
	One    embeddedAddr   `orm:"one,codec:json"`
	Ptr    *embeddedAddr  `orm:"ptr,codec:json"`
	Many   []embeddedAddr `orm:"many,codec:json"`
	GormS  embeddedAddr   `gorm:"column:gorm_one;serializer:json"`
	GormL  []embeddedAddr `gorm:"column:gorm_many;serializer:json"`
	Others []docKid       `orm:"fk:DocID"`
}

func TestCodecStructFieldsAreColumns(t *testing.T) {
	s, err := SchemaOf[codecStructs]()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := schemaColumns(t, s.Type), []string{"id", "one", "ptr", "many", "gorm_one", "gorm_many"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	if _, ok := s.Relations["Others"]; !ok || len(s.Relations) != 1 {
		t.Fatalf("relations = %v, want only Others", s.Relations)
	}
	for _, name := range []string{"One", "Ptr", "Many", "GormS", "GormL"} {
		if got := columnType(fieldByGo(t, s, name), sqlgen.Postgres); got != "TEXT" {
			t.Errorf("%s: column type %s, want TEXT", name, got)
		}
	}
}

// --- gorm ignore with an empty value ---

type emptyIgnoreModel struct {
	ID     int64
	Kept   string `gorm:"-:"`
	KeptAs string `gorm:"column:kept_col;-:"`
	Odd    string `gorm:"-:read"`
	Gone   string `gorm:"-"`
}

// TestGormEmptyIgnoreIsAColumn: a gorm ignore key with an empty value, like any
// value GORM doesn't define, leaves the field an ordinary, migrated column; a
// bare - skips it.
func TestGormEmptyIgnoreIsAColumn(t *testing.T) {
	s, err := SchemaOf[emptyIgnoreModel]()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := schemaColumns(t, s.Type), []string{"id", "kept", "kept_col", "odd"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	for _, name := range []string{"Kept", "KeptAs", "Odd"} {
		if f := fieldByGo(t, s, name); f.NoMigrate || !f.Readable || !f.Writable {
			t.Errorf("%s: NoMigrate=%v Readable=%v Writable=%v, want an ordinary column", name, f.NoMigrate, f.Readable, f.Writable)
		}
	}
}
