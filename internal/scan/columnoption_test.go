package scan

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// columnOptionTags are struct tags without a column name whose option only a
// column takes.
var columnOptionTags = []string{
	`db:",pk"`, `db:",autoincrement"`, `db:",noauto"`,
	`orm:",pk"`, `orm:",auto"`, `orm:",noauto"`, `orm:",notnull"`, `orm:",unique"`, `orm:",uniqueindex"`, `orm:",index"`,
	`orm:",index:ix_at:2"`, `orm:",soft_delete"`, `orm:",default:0"`, `orm:",type:datetime"`, `orm:",size:10"`, `orm:",check:at > 0"`,
	`orm:",autocreatetime"`, `orm:",autoupdatetime:milli"`, `orm:",readonly,notnull"`, `orm:",notnull:false,type:date"`,
	`gorm:"primaryKey"`, `gorm:"primary_key"`, `gorm:"autoIncrement"`, `gorm:"not null"`, `gorm:"notNull"`, `gorm:"unique"`,
	`gorm:"uniqueIndex"`, `gorm:"uniqueIndex:ux,priority:1"`, `gorm:"index"`, `gorm:"index:ix_at"`, `gorm:"default:0"`, `gorm:"type:datetime"`,
	`gorm:"TYPE:datetime"`, `gorm:"size:10"`, `gorm:"check:at > 0"`, `gorm:"autoCreateTime"`, `gorm:"autoUpdateTime:nano"`,
	`gorm:"->;type:datetime"`, `db:"" orm:",notnull"`, `db:"" gorm:"type:datetime"`,
}

// noColumnOptionTags are struct tags that say nothing about whether the field is a
// column, or that declare an association.
var noColumnOptionTags = []string{
	``, `json:"at"`, `db:""`, `orm:""`, `orm:",readonly"`, `orm:",writeonly"`, `orm:",->"`, `orm:",<-:create"`, `orm:",nomigrate"`,
	`orm:",notnull:false"`, `orm:",index:off"`, `orm:",type:"`,
	`gorm:""`, `gorm:"->"`, `gorm:"<-:false"`, `gorm:"-:migration"`, `gorm:"not null:false"`, `gorm:"index:"`, `gorm:"type:"`, `gorm:"comment:when"`,
	`orm:"" gorm:"type:datetime"`, // the orm tag hides the gorm tag's schema options
	`orm:",notnull,fk:owner_id"`, `orm:"constraint:fk,index"`, `gorm:"not null;foreignKey:OwnerID"`, `gorm:"type:bigint;references:Code"`,
	`gorm:"index;many2many:joins"`, `gorm:"default:1;polymorphic:Owner"`, `gorm:"not null;constraint:OnDelete:CASCADE"`,
}

// TestColumnOptionMakesAColumn: an option only a column takes makes a struct field
// a column, in every shape, unless a relation option stands beside it.
func TestColumnOptionMakesAColumn(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[wallClock](), reflect.TypeFor[*wallClock](), reflect.TypeFor[[]wallClock]()} {
		for i, tags := range [][]string{columnOptionTags, noColumnOptionTags} {
			relation := i == 1
			for _, tag := range tags {
				sf := reflect.StructField{Name: "At", Type: typ, Tag: reflect.StructTag(tag)}
				if got := IsRelationField(sf); got != relation {
					t.Errorf("%v `%s`: relation = %v, want %v", typ, tag, got, relation)
				}
				if relation {
					continue
				}
				_, err := ResolveModelColumn(reflect.TypeFor[struct{}](), sf, "")
				if _, ok := errors.AsType[*UnstorableError](err); !ok || !strings.Contains(err.Error(), "field At:") || !strings.Contains(err.Error(), "codec:json") {
					t.Errorf("%v `%s`: %v; want an error naming the field and codec:json", typ, tag, err)
				}
			}
		}
	}
}

// TestMisplacedColumnOption: an option in the column-name position of an orm tag
// makes a struct field a column too, whose tag is then rejected.
func TestMisplacedColumnOption(t *testing.T) {
	for _, tag := range []string{`orm:"notnull"`, `orm:"type:text"`, `orm:"index"`} {
		sf := reflect.StructField{Name: "At", Type: reflect.TypeFor[wallClock](), Tag: reflect.StructTag(tag)}
		if IsRelationField(sf) {
			t.Errorf("`%s`: an association", tag)
		}
		if _, err := ResolveColumn(sf); err == nil || !strings.Contains(err.Error(), "did you mean") {
			t.Errorf("`%s`: %v; want the tag rejected", tag, err)
		}
	}
}

// WorkHours is embedded with and without column options.
type WorkHours struct{ From, To int }

type embedWithOption struct {
	WorkHours `gorm:"type:text"`
	ID        int64
}

type embedWithPrefix struct {
	WorkHours `orm:",notnull,prefix:w_"`
	ID        int64
}

type embedWithPermission struct {
	WorkHours `gorm:"<-:create"`
	ID        int64
}

// TestColumnOptionOnEmbed: an anonymous embed with a column option is one column,
// unless an embed option flattens it.
func TestColumnOptionOnEmbed(t *testing.T) {
	for _, c := range []struct {
		model reflect.Type
		want  []string
	}{
		{reflect.TypeFor[embedWithOption](), []string{"work_hours", "id"}},
		{reflect.TypeFor[embedWithPrefix](), []string{"w_from", "w_to", "id"}},
		{reflect.TypeFor[embedWithPermission](), []string{"from", "to", "id"}},
	} {
		if got := planColumns(c.model); !slices.Equal(got, c.want) {
			t.Errorf("%s: columns = %v, want %v", c.model.Name(), got, c.want)
		}
	}
}

// scannerList is a slice of structs that scans itself.
type scannerList []wallClock

func (*scannerList) Scan(any) error { return nil }

// TestSliceOfScannersIsNoAssociation: a slice of a type that converts itself is an
// array column with or without a tag, and an association only with a relation
// option.
func TestSliceOfScannersIsNoAssociation(t *testing.T) {
	type model struct {
		ID       int64
		Nulls    []sql.NullString
		Ptrs     []*sql.NullString
		Tagged   []sql.NullInt64 `orm:",notnull"`
		Generic  []sql.Null[int]
		Lists    []scannerList
		Relation []sql.NullString `orm:"fk:owner_id"`
	}
	mt := reflect.TypeFor[model]()
	for sf := range mt.Fields() {
		if sf.Name == "ID" {
			continue
		}
		relation := sf.Name == "Relation"
		if got := IsRelationField(sf); got != relation {
			t.Errorf("%s: relation = %v, want %v", sf.Name, got, relation)
		}
		if relation {
			continue
		}
		_, err := ResolveModelColumn(mt, sf, "")
		if _, ok := errors.AsType[*UnstorableError](err); !ok || !strings.Contains(err.Error(), "native array column") {
			t.Errorf("%s: %v; want an error about native array columns", sf.Name, err)
		}
	}
}
