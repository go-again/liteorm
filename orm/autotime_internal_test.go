package orm

import (
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/scan"
)

func TestAutoTimeUnitsResolve(t *testing.T) {
	type model struct {
		ID      int64
		Sec     int64     `orm:"sec,autocreatetime"`
		Milli   *int64    `orm:"milli,autocreatetime:milli"`
		Nano    uint64    `orm:"nano,autoupdatetime:NANO"`
		GormMs  int64     `gorm:"autoCreateTime:milli;autoUpdateTime:nano"`
		GormAny int32     `gorm:"autoUpdateTime:unix"`
		Off     int64     `orm:"off,autocreatetime:false"`
		At      time.Time `orm:"at,autoupdatetime"`
	}
	s, err := SchemaOfType(reflect.TypeFor[model]())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		field            string
		create, update   bool
		createU, updateU scan.AutoTimeUnit
	}{
		{"Sec", true, false, scan.AutoTimeSeconds, scan.AutoTimeSeconds},
		{"Milli", true, false, scan.AutoTimeMillis, scan.AutoTimeSeconds},
		{"Nano", false, true, scan.AutoTimeSeconds, scan.AutoTimeNanos},
		{"GormMs", true, true, scan.AutoTimeMillis, scan.AutoTimeNanos},
		{"GormAny", false, true, scan.AutoTimeSeconds, scan.AutoTimeSeconds},
		{"Off", false, false, scan.AutoTimeSeconds, scan.AutoTimeSeconds},
		{"At", false, true, scan.AutoTimeSeconds, scan.AutoTimeSeconds},
	} {
		f := fieldByGo(t, s, c.field)
		if f.AutoCreate != c.create || f.AutoUpdate != c.update || f.createUnit != c.createU || f.updateUnit != c.updateU {
			t.Errorf("%s: create %v (%v), update %v (%v); want %v (%v), %v (%v)", c.field,
				f.AutoCreate, f.createUnit, f.AutoUpdate, f.updateUnit, c.create, c.createU, c.update, c.updateU)
		}
	}
}

// ownTime is stored as a time or NULL, ownText as text, and ownDate says it is a date.
type (
	ownTime time.Time
	ownText time.Time
	ownDate time.Time
)

func (ownDate) GormDataType() string           { return "date" }
func (o ownDate) Value() (driver.Value, error) { return time.Time(o), nil }

func (o ownTime) Value() (driver.Value, error) {
	if time.Time(o).IsZero() {
		return nil, nil
	}
	return time.Time(o), nil
}

func (o ownText) Value() (driver.Value, error) { return time.Time(o).Format(time.RFC3339), nil }

// Under GormNaming a CreatedAt or UpdatedAt of a type defined over a time is stamped by
// name whatever the type is stored as, unless it says that it is something else, such as a
// date. The option stamps that too.
func TestAutoTimeOfOwnTypes(t *testing.T) {
	scan.SetNaming(scan.GormNaming)
	t.Cleanup(func() { scan.SetNaming(scan.NativeNaming) })
	type byName struct {
		ID        int64
		CreatedAt ownTime
		UpdatedAt *ownTime
	}
	type asText struct {
		ID        int64
		CreatedAt ownText
		UpdatedAt *ownText
	}
	type notByName struct {
		ID        int64
		CreatedAt ownDate
		UpdatedAt ownDate `gorm:"autoUpdateTime"`
	}
	for _, c := range []struct {
		typ              reflect.Type
		created, updated bool
		column           string
	}{
		{reflect.TypeFor[byName](), true, true, "time.Time"},
		{reflect.TypeFor[asText](), true, true, "string"},
		{reflect.TypeFor[notByName](), false, true, "time.Time"},
	} {
		s, err := SchemaOfType(c.typ)
		if err != nil {
			t.Fatal(err)
		}
		created, updated := fieldByGo(t, s, "CreatedAt"), fieldByGo(t, s, "UpdatedAt")
		if created.AutoCreate != c.created || updated.AutoUpdate != c.updated || created.dialField.GoType != c.column {
			t.Errorf("%v: created %v, updated %v, a column for %q; want %v, %v, %q", c.typ, created.AutoCreate, updated.AutoUpdate, created.dialField.GoType, c.created, c.updated, c.column)
		}
	}
}

func TestAutoTimeSchemaErrors(t *testing.T) {
	type unitOnTime struct {
		ID int64
		At time.Time `orm:"at,autocreatetime:milli"`
	}
	type gormUnitOnTime struct {
		ID int64
		At *time.Time `gorm:"autoUpdateTime:nano"`
	}
	type onString struct {
		ID int64
		At string `orm:"at,autoupdatetime"`
	}
	type narrowSeconds struct {
		ID int64
		At int16 `orm:"at,autocreatetime"`
	}
	type narrowMillis struct {
		ID int64
		At int32 `orm:"at,autocreatetime:milli"`
	}
	type badValue struct {
		ID int64
		At int64 `orm:"at,autocreatetime:micro"`
	}
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[unitOnTime](), "field At: autocreatetime:milli: a unit applies to an integer field; a time.Time field stores the time itself"},
		{reflect.TypeFor[gormUnitOnTime](), "field At: autoUpdateTime:nano: a unit applies to an integer field"},
		{reflect.TypeFor[onString](), "field At: autoupdatetime needs a time or integer field, not string"},
		{reflect.TypeFor[narrowSeconds](), "field At: autocreatetime: a int16 field can't hold the Unix time in seconds; use a 32-bit integer"},
		{reflect.TypeFor[narrowMillis](), "field At: autocreatetime: a int32 field can't hold the Unix time in milliseconds; use a 64-bit integer"},
		{reflect.TypeFor[badValue](), "field At: autocreatetime:micro: want on, off, milli or nano"},
	} {
		_, err := SchemaOfType(c.typ)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to contain %q", c.typ.Name(), err, c.want)
		}
	}
}

func TestAutoTimeByName(t *testing.T) {
	type model struct {
		ID        int64
		CreatedAt int64
		UpdatedAt time.Time
	}
	type optOut struct {
		ID        int64
		CreatedAt time.Time `orm:"created_at,autocreatetime:false"`
		UpdatedAt *int64    `gorm:"autoUpdateTime:false"`
	}
	type other struct {
		ID        int64
		CreatedAt string
	}
	stamps := func(typ reflect.Type) (create, update bool) {
		t.Helper()
		s, err := SchemaOfType(typ)
		if err != nil {
			t.Fatal(err)
		}
		return fieldByGo(t, s, "CreatedAt").AutoCreate, fieldByGo(t, s, "UpdatedAt").AutoUpdate
	}
	if c, u := stamps(reflect.TypeFor[model]()); c || u {
		t.Errorf("NativeNaming: CreatedAt/UpdatedAt stamped %v/%v, want neither", c, u)
	}
	UseNamingStrategy(GormNaming)
	t.Cleanup(func() { UseNamingStrategy(NativeNaming) })
	if c, u := stamps(reflect.TypeFor[model]()); !c || !u {
		t.Errorf("GormNaming: CreatedAt/UpdatedAt stamped %v/%v, want both", c, u)
	}
	if c, u := stamps(reflect.TypeFor[optOut]()); c || u {
		t.Errorf("GormNaming, opted out: CreatedAt/UpdatedAt stamped %v/%v, want neither", c, u)
	}
	s, err := SchemaOfType(reflect.TypeFor[other]())
	if err != nil {
		t.Fatalf("GormNaming: a string CreatedAt: %v, want it accepted and left alone", err)
	}
	if fieldByGo(t, s, "CreatedAt").AutoCreate {
		t.Error("GormNaming: a string CreatedAt is stamped, want it left alone")
	}
}
