package scan

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// wallClock is a struct that converts to and from no column value.
type wallClock struct{ Hour, Minute int }

type namedColumns struct {
	ID       int64
	DB       wallClock    `db:"at"`
	DBPtr    *wallClock   `db:"at_ptr"`
	DBSlice  []wallClock  `db:"at_slice"`
	Orm      wallClock    `orm:"orm_at,notnull"`
	OrmKey   wallClock    `orm:"column:orm_key"`
	OrmOpt   wallClock    `orm:",column:orm_opt"`
	Gorm     wallClock    `gorm:"column:gorm_at"`
	OrmGorm  wallClock    `orm:",notnull" gorm:"column:gorm_name"`
	DBGorm   wallClock    `db:",pk" gorm:"column:gorm_db"`
	OrmArray [2]wallClock `orm:"orm_array"`

	Untagged  wallClock
	Slice     []wallClock
	EmptyDB   wallClock   `db:""`
	EmptyOrm  wallClock   `orm:",notnull"`
	OrmFlag   wallClock   `orm:"notnull"`
	OrmType   wallClock   `orm:"type:text"`
	FK        *wallClock  `orm:"fk:owner_id"`
	Ref       *wallClock  `orm:"fk:a,references:b"`
	M2M       []wallClock `orm:"m2m:joins"`
	M2MBare   []wallClock `orm:"m2m"`
	Poly      []wallClock `orm:"polymorphic:Owner"`
	Cons      *wallClock  `orm:"constraint:fk"`
	GormFK    *wallClock  `gorm:"foreignKey:OwnerID"`
	GormEmpty *wallClock  `gorm:"column:"`
	// A relation option makes the field an association whatever name is beside it.
	GormNamedFK *wallClock  `gorm:"column:owner;foreignKey:OwnerID"`
	DBNamedFK   *wallClock  `db:"owner" orm:"fk:owner_id"`
	GormM2M     []wallClock `gorm:"column:x;many2many:joins"`

	When    time.Time        `db:"when"`
	WhenPtr **time.Time      `db:"when_ptr"`
	Null    sql.NullInt64    `db:"null"`
	Nulls   []sql.NullString `db:"nulls"`
	Times   []*time.Time     `db:"times"`
	Skipped wallClock        `db:"-"`
}

// TestNamedStructFieldIsAColumn: a field whose tag gives a column name is a
// column whatever its type, and one of a plain struct type is refused as a model
// field; a field whose tag gives no name, or a relation option, stays an
// association.
func TestNamedStructFieldIsAColumn(t *testing.T) {
	refused := []string{"DB", "DBPtr", "DBSlice", "Orm", "OrmKey", "OrmOpt", "Gorm", "OrmGorm", "DBGorm", "OrmArray"}
	relations := []string{"Untagged", "Slice", "EmptyDB", "EmptyOrm", "OrmFlag", "OrmType", "FK", "Ref", "M2M", "M2MBare", "Poly", "Cons",
		"GormFK", "GormEmpty", "GormNamedFK", "DBNamedFK", "GormM2M"}
	arrays := []string{"Nulls", "Times"}
	mt := reflect.TypeFor[namedColumns]()
	for sf := range mt.Fields() {
		relation := slices.Contains(relations, sf.Name)
		if got := IsRelationField(sf); got != relation {
			t.Errorf("%s: relation = %v, want %v", sf.Name, got, relation)
		}
		if relation {
			continue
		}
		_, err := ResolveModelColumn(mt, sf)
		ue, ok := errors.AsType[*UnstorableError](err)
		array := slices.Contains(arrays, sf.Name)
		if want := array || slices.Contains(refused, sf.Name); ok != want {
			t.Errorf("%s: err = %v, want refused %v", sf.Name, err, want)
			continue
		}
		if !ok {
			continue
		}
		if ue.NativeArray() != array {
			t.Errorf("%s: NativeArray = %v, want %v", sf.Name, ue.NativeArray(), array)
		}
		for _, want := range []string{"field " + sf.Name + ":", sf.Type.String(), "codec:json"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not mention %q", sf.Name, err, want)
			}
		}
	}
}

type clockEmbedded struct {
	ID   int64
	Work wallClock `orm:"embedded,prefix:work_"`
	Rest wallClock `gorm:"column:rest;embedded;embeddedPrefix:rest_"`
}

type clockAnonymous struct {
	wallClock //nolint:unused // flattened: its exported fields are columns
	ID        int64
}

type ClockTime struct{ Hour, Minute int }

type clockNamedAnonymous struct {
	ClockTime `db:"at"`
	ID        int64
}

// TestNamedEmbedIsAColumn: an embedded option and an anonymous embed flatten
// their struct, and an anonymous embed whose tag gives a column name is that
// column.
func TestNamedEmbedIsAColumn(t *testing.T) {
	for _, c := range []struct {
		model reflect.Type
		want  []string
	}{
		{reflect.TypeFor[clockEmbedded](), []string{"id", "work_hour", "work_minute", "rest_hour", "rest_minute"}},
		{reflect.TypeFor[clockAnonymous](), []string{"hour", "minute", "id"}},
		{reflect.TypeFor[clockNamedAnonymous](), []string{"at", "id"}},
	} {
		if got := planColumns(c.model); !slices.Equal(got, c.want) {
			t.Errorf("%s: columns = %v, want %v", c.model.Name(), got, c.want)
		}
	}
}
