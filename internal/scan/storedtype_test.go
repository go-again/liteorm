package scan

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// The types of a model whose Value methods return something else than their own kind, or
// can't be asked by the zero value.
type (
	stCents   struct{ n int64 }
	stStatus  int
	stLevel   int8
	stWide    int8
	stMillis  time.Time
	stBlobbed [2]float32
	stID      [16]byte
	stTags    []string
	stDoc     []byte
	stRaw     []byte
	stSecret  string
	stNullInt struct{ sql.NullInt64 }
	stNullAt  struct {
		Time  time.Time
		Valid bool
	}
	stOnOff   bool
	stRatio   float64
	stFails   struct{}
	stPanics  int
	stPointer int
	stGorm    struct{}
	stGormSQL struct{}
	stMeters  float32
	stText    struct{}
	stFlag    struct{ on bool }
	stAnswer  struct{ on bool }
	stDay     struct{ at time.Time }
)

func (stText) GormDataType() string { return "VARCHAR(64)" }

// stFlag and stAnswer are bools; the first can't read what a server without a bool type
// gives back.
func (v stFlag) Value() (driver.Value, error)   { return v.on, nil }
func (v stAnswer) Value() (driver.Value, error) { return v.on, nil }

func (v *stFlag) Scan(src any) error {
	switch src := src.(type) {
	case bool:
		v.on = src
	case string:
		v.on = src == "true"
	default:
		return errors.New("not a bool")
	}
	return nil
}

func (v *stAnswer) Scan(src any) error {
	v.on = src == true || src == int64(1)
	return nil
}

func (stDay) DateValue() (stDay, error)      { return stDay{}, nil }
func (v stDay) Value() (driver.Value, error) { return v.at, nil }

func (v stCents) Value() (driver.Value, error)   { return v.n, nil }
func (v stStatus) Value() (driver.Value, error)  { return strconv.Itoa(int(v)), nil }
func (v stWide) Value() (driver.Value, error)    { return int64(v), nil }
func (v stMillis) Value() (driver.Value, error)  { return time.Time(v).UnixMilli(), nil }
func (v stBlobbed) Value() (driver.Value, error) { return []byte{0, 0, 128, 63}, nil }
func (v stTags) Value() (driver.Value, error)    { return json.Marshal([]string(v)) }
func (v stRaw) Value() (driver.Value, error)     { return []byte(v), nil }
func (v stSecret) Value() (driver.Value, error)  { return []byte{0xff, 1, 2}, nil }
func (v stOnOff) Value() (driver.Value, error)   { return int64(1), nil }
func (v stRatio) Value() (driver.Value, error)   { return float64(v), nil }
func (v stFails) Value() (driver.Value, error)   { return nil, errors.New("no") }
func (v stPanics) Value() (driver.Value, error)  { panic("no") }
func (v *stPointer) Value() (driver.Value, error) {
	return strconv.Itoa(int(*v)), nil
}
func (v stMeters) Value() (driver.Value, error) { return int64(v), nil }

func (v stLevel) Value() (driver.Value, error) {
	name, ok := map[stLevel]string{1: "low"}[v]
	if !ok {
		return nil, errors.New("no such level")
	}
	return name, nil
}

func (v stID) Value() (driver.Value, error) {
	if v == (stID{}) {
		return nil, nil
	}
	return v[:], nil
}

func (v stDoc) Value() (driver.Value, error) {
	if len(v) == 0 {
		return nil, nil
	}
	return string(v), nil
}

func (v stNullAt) Value() (driver.Value, error) {
	if !v.Valid {
		return nil, nil
	}
	return v.Time, nil
}

func (stGorm) GormDataType() string              { return "int" }
func (stGorm) Value() (driver.Value, error)      { return nil, nil }
func (stGormSQL) GormDataType() string           { return "date" }
func (stGormSQL) GormDBDataType(any, any) string { return "date" }

func TestColumnGoType(t *testing.T) {
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[int8](), "int8"},
		{reflect.TypeFor[*string](), "string"},
		{reflect.TypeFor[sql.NullInt32](), "int64"},
		{reflect.TypeFor[time.Time](), "time.Time"},
		{reflect.TypeFor[json.RawMessage](), "[]byte"},
		{reflect.TypeFor[stCents](), "int64"},
		{reflect.TypeFor[*stCents](), "int64"},
		{reflect.TypeFor[**stCents](), "int64"},
		{reflect.TypeFor[sql.Null[stCents]](), "int64"},
		{reflect.TypeFor[stStatus](), "string"},
		{reflect.TypeFor[stLevel](), "string"},
		{reflect.TypeFor[stWide](), "int8"},
		{reflect.TypeFor[stMillis](), "int64"},
		{reflect.TypeFor[stBlobbed](), "[]byte"},
		{reflect.TypeFor[stID](), "[]byte"},
		{reflect.TypeFor[stTags](), "slice"},
		{reflect.TypeFor[stDoc](), "string"},
		{reflect.TypeFor[stRaw](), "[]byte"},
		{reflect.TypeFor[stSecret](), "[]byte"},
		{reflect.TypeFor[stNullInt](), "int64"},
		{reflect.TypeFor[stNullAt](), "time.Time"},
		{reflect.TypeFor[stOnOff](), "int64"},
		{reflect.TypeFor[stRatio](), "float64"},
		{reflect.TypeFor[stMeters](), "int64"},
		{reflect.TypeFor[stFails](), "struct"},
		{reflect.TypeFor[stPanics](), "int"},
		{reflect.TypeFor[stPointer](), "int"}, // a driver gets the field, which has no Value method
		{reflect.TypeFor[*stPointer](), "string"},
		{reflect.TypeFor[stFlag](), "struct"},
		{reflect.TypeFor[stAnswer](), "bool"},
		{reflect.TypeFor[stGorm](), "int64"},
		{reflect.TypeFor[stGormSQL](), "struct"},
	} {
		if got := ColumnGoType(c.typ); got != c.want {
			t.Errorf("ColumnGoType(%v) = %q, want %q", c.typ, got, c.want)
		}
	}
}

func TestUnheardGormType(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[stGorm]():     "",
		reflect.TypeFor[*stGormSQL](): "GormDBDataType",
		reflect.TypeFor[tfDenys]():    "", // a DATE here too
		reflect.TypeFor[stText]():     `GormDataType, "VARCHAR(64)"`,
		reflect.TypeFor[tfSays]():     `GormDataType, "time"`, // its Value returns an integer
		reflect.TypeFor[stCents]():    "",
		reflect.TypeFor[time.Time]():  "",
	} {
		if got := UnheardGormType(typ); got != want {
			t.Errorf("UnheardGormType(%v) = %q, want %q", typ, got, want)
		}
	}
}

type stNamed struct{ s string }

func (v stNamed) Value() (driver.Value, error) { return v.s, nil }

func (*stNamed) ColumnTypes() dialect.ColumnTypes {
	return dialect.ColumnTypes{Postgres: "JSONB", SQLServer: "VARCHAR(20)"}
}

func TestNamedColumnType(t *testing.T) {
	type otherDialect struct{ dialect.Dialect }
	for _, typ := range []reflect.Type{reflect.TypeFor[stNamed](), reflect.TypeFor[*stNamed](), reflect.TypeFor[sql.Null[stNamed]]()} {
		for d, want := range map[dialect.Dialect]string{sqlgen.Postgres: "JSONB", sqlgen.MSSQL: "VARCHAR(20)", sqlgen.MySQL: "", sqlgen.SQLite: "", otherDialect{sqlgen.Postgres}: ""} {
			if got := NamedColumnType(d, typ); got != want {
				t.Errorf("NamedColumnType(%s, %v) = %q, want %q", d.Name(), typ, got, want)
			}
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[stDay](), reflect.TypeFor[*stDay](), reflect.TypeFor[tfDenys]()} {
		if got := NamedColumnType(sqlgen.MySQL, typ); got != "DATE" {
			t.Errorf("NamedColumnType(%v) = %q, want DATE", typ, got)
		}
	}
	if NamesColumnType(reflect.TypeFor[stCents]()) || NamesColumnType(reflect.TypeFor[string]()) {
		t.Error("a type without the method names a column type")
	}
	type model struct {
		ID    int64
		Named stNamed
		Tag   stNamed `orm:"tag,type:TEXT"`
		Codec stNamed `orm:"codec,codec:json"`
		Kind  stNamed `orm:"kind,type:bytes"`
	}
	for col, want := range map[string][2]string{"named": {"struct", "JSONB"}, "tag": {"struct", "TEXT"}, "codec": {"string", ""}, "kind": {"[]byte", ""}} {
		goType, sqlType, ok := StorageType[model](sqlgen.Postgres, col)
		if !ok || goType != want[0] || sqlType != want[1] {
			t.Errorf("StorageType(%q) = %q, %q, %v; want %q", col, goType, sqlType, ok, want)
		}
	}
}
