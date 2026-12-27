package orm

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// permModel builds a model with an ID and one string field F carrying tag.
func permModel(tag string) reflect.Type {
	return reflect.StructOf([]reflect.StructField{
		{Name: "ID", Type: reflect.TypeFor[int64]()},
		{Name: "F", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)},
	})
}

// Read and write permissions follow gorm's reading of -> and <-: -> makes a
// field read-only (->:false also unreadable); <- grants create and update
// again, and <-:<v> grants only those of create and update that v names. The
// orm tag's readonly and writeonly drop writing and reading.
func TestFieldPermissions(t *testing.T) {
	cases := []struct {
		tag                  string
		read, create, update bool
	}{
		{``, true, true, true},
		{`gorm:"->"`, true, false, false},
		{`gorm:"->:true"`, true, false, false},
		{`gorm:"->:false"`, false, false, false},
		{`gorm:"<-"`, true, true, true},
		{`gorm:"<-:create"`, true, true, false},
		{`gorm:"<-:update"`, true, false, true},
		{`gorm:"<-:create,update"`, true, true, true},
		{`gorm:"<-:true"`, true, false, false},
		{`gorm:"<-:false"`, true, false, false},
		{`gorm:"->:false;<-"`, false, true, true},
		{`gorm:"->:false;<-:create"`, false, true, false},
		{`gorm:"->;<-:update"`, true, false, true},
		{`gorm:"<-:create;->"`, true, true, false},
		{`orm:"f,readonly"`, true, false, false},
		{`orm:"f,writeonly"`, false, true, true},
		{`orm:"f,readonly,writeonly"`, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.tag, func(t *testing.T) {
			s, err := SchemaOfType(permModel(c.tag))
			if err != nil {
				t.Fatal(err)
			}
			f := fieldByGo(t, s, "F")
			create := slices.Contains(s.CreateColumns(), f.Column)
			update := slices.Contains(s.UpdateColumns(), f.Column)
			if f.Readable != c.read || create != c.create || update != c.update {
				t.Errorf("(read, create, update) = (%v, %v, %v), want (%v, %v, %v)", f.Readable, create, update, c.read, c.create, c.update)
			}
			if f.Creatable != c.create || f.Updatable != c.update {
				t.Errorf("(Creatable, Updatable) = (%v, %v), want (%v, %v)", f.Creatable, f.Updatable, c.create, c.update)
			}
			if f.Writable != (c.create || c.update) {
				t.Errorf("Writable = %v, want %v", f.Writable, c.create || c.update)
			}
		})
	}
}

type namedCheck struct {
	ID    int64
	Price int `gorm:"check:positive_price,price > 0"`
	Qty   int `gorm:"check:,qty >= 0"`
	Ratio int `gorm:"check:ratio IN (1, 2)"`
	Score int `orm:"score,check:score >= 0"`
}

// gorm's check:<name>,<expr> declares a check whose expression follows the
// name; a leading empty name leaves the expression, and an expression whose
// first comma part isn't a name is the whole value.
func TestGormNamedCheck(t *testing.T) {
	s, err := SchemaOf[namedCheck]()
	if err != nil {
		t.Fatal(err)
	}
	for goName, want := range map[string]string{
		"Price": "price > 0",
		"Qty":   "qty >= 0",
		"Ratio": "ratio IN (1, 2)",
		"Score": "score >= 0",
	} {
		if got := fieldByGo(t, s, goName).Check; got != want {
			t.Errorf("%s check = %q, want %q", goName, got, want)
		}
	}
	ddl := createTableSQL(s, sqlgen.Postgres, nil)
	if strings.Contains(ddl, "positive_price") {
		t.Errorf("CREATE TABLE carries the check name:\n%s", ddl)
	}
}

type escapedDefault struct {
	ID   int64
	Sep  string `gorm:"default:'a\\;b';not null"`
	Name string `gorm:"column:the_name"`
}

// A gorm tag value carries a literal ';' escaped as `\;`.
func TestGormEscapedSemicolon(t *testing.T) {
	s, err := SchemaOf[escapedDefault]()
	if err != nil {
		t.Fatal(err)
	}
	f := fieldByGo(t, s, "Sep")
	if f.Default != "'a;b'" || !f.NotNull {
		t.Errorf("Sep default = %q notnull = %v, want 'a;b' and not null", f.Default, f.NotNull)
	}
}

type ormBase struct {
	ID        int64
	CreatedAt time.Time
}

type ormRel struct {
	ID       int64
	OwnerID  int64
	Title    string
	internal string //nolint:unused // stays out
}

type ormRelBase struct {
	Items []ormRel `orm:"fk:OwnerID"`
}

type unexportedEmbedModel struct {
	ormBase
	ormRelBase
	Name string
}

// An anonymous embed of an unexported struct type contributes its exported
// fields and relations, as an exported one does.
func TestUnexportedEmbedFlattens(t *testing.T) {
	s, err := SchemaOf[unexportedEmbedModel]()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := schemaColumns(t, s.Type), []string{"id", "created_at", "name"}; !slices.Equal(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	if s.PK == nil || s.PK.GoName != "ID" || !s.PK.AutoIncrement {
		t.Errorf("PK = %+v, want the embedded auto ID", s.PK)
	}
	if rel := s.Relations["Items"]; rel == nil || rel.Kind != RelHasMany || rel.TargetKey != "owner_id" {
		t.Errorf("relation Items = %+v, want has-many on owner_id", rel)
	}
	v := reflect.New(s.Type).Elem()
	v.FieldByIndex(s.PK.GoIndex).SetInt(5)
	if got := v.Interface().(unexportedEmbedModel).ID; got != 5 {
		t.Errorf("ID set through the embed = %d, want 5", got)
	}
}

type uuidOwner struct {
	ID    string `gorm:"type:uuid;primaryKey"`
	Name  string
	Sites []uuidSite `gorm:"many2many:uuid_owner_sites"`
}

type uuidSite struct {
	ID   string `orm:"id,pk,type:varchar(36)"`
	Name string
}

type autoTypedOwner struct {
	ID    int64      `gorm:"primaryKey;type:bigserial"`
	Sites []uuidSite `gorm:"many2many:auto_owner_sites"`
}

// A join table's key columns take the referenced key's column type, including
// an explicit type:; an auto-increment key's type names the sequence, so its
// join column takes the plain integer type instead.
func TestJoinTableKeyTypes(t *testing.T) {
	s, err := SchemaOf[uuidOwner]()
	if err != nil {
		t.Fatal(err)
	}
	ddl := joinTableSQL(s, "Sites")
	for _, want := range []string{`"uuid_owner_id" uuid NOT NULL`, `"uuid_site_id" varchar(36) NOT NULL`} {
		if !strings.Contains(ddl, want) {
			t.Errorf("join table DDL lacks %s:\n%s", want, ddl)
		}
	}
	a, err := SchemaOf[autoTypedOwner]()
	if err != nil {
		t.Fatal(err)
	}
	ddl = joinTableSQL(a, "Sites")
	if !strings.Contains(ddl, `"auto_typed_owner_id" BIGINT NOT NULL`) {
		t.Errorf("join table DDL for an auto key:\n%s", ddl)
	}
}

// joinTableSQL is the Postgres DDL of the join table of the relation field name of s.
func joinTableSQL(s *Schema, name string) string {
	rel := s.Relations[name]
	return createJoinTableSQL(rel, s.fieldByColumn(rel.OwnerKey), columnsOnly(rel.Target).fieldByColumn(rel.TargetKey), nil, sqlgen.Postgres)
}
