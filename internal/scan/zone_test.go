package scan

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/typedarg"
)

type zoned struct {
	ID    int64
	At    time.Time           `orm:"at,tz:America/Chicago"`
	Ptr   *time.Time          `orm:"ptr,tz:America/Chicago,type:datetime"`
	Null  sql.NullTime        `gorm:"column:nul;type:timestamp without time zone;tz:Europe/Berlin"`
	Gen   sql.Null[time.Time] `orm:"gen,tz:UTC"`
	Plain time.Time           `orm:"plain"`
}

// zoneRowsFake is one row of time columns, as a driver that reads them in UTC
// gives them.
type zoneRowsFake struct {
	cols []string
	vals []any
	done bool
}

func (r *zoneRowsFake) Next() bool                 { d := r.done; r.done = true; return !d }
func (r *zoneRowsFake) Columns() ([]string, error) { return r.cols, nil }
func (r *zoneRowsFake) Close() error               { return nil }
func (r *zoneRowsFake) Err() error                 { return nil }
func (r *zoneRowsFake) Scan(dest ...any) error {
	for i, d := range dest {
		if s, ok := d.(sql.Scanner); ok {
			if err := s.Scan(r.vals[i]); err != nil {
				return err
			}
			continue
		}
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

// The wall clock a column holds is the field's time in its zone, in each type a
// time field has, and binding the field gives that wall clock back.
func TestZone_ReadAndWrite(t *testing.T) {
	wall := time.Date(2026, 7, 1, 9, 30, 0, 0, time.UTC)
	rows := &zoneRowsFake{cols: []string{"id", "at", "ptr", "nul", "gen", "plain"}, vals: []any{int64(1), wall, wall, wall, wall, wall}}
	got, err := All[zoned](rows, Mode{Check: CheckExact})
	if err != nil {
		t.Fatal(err)
	}
	v := got[0]
	chicago, berlin := wall.Add(5*time.Hour), wall.Add(-2*time.Hour)
	if !v.At.Equal(chicago) || v.At.Location().String() != "America/Chicago" || v.Ptr == nil || !v.Ptr.Equal(chicago) ||
		!v.Null.Valid || !v.Null.Time.Equal(berlin) || !v.Gen.Valid || !v.Gen.V.Equal(wall) || !v.Plain.Equal(wall) {
		t.Errorf("read %+v", v)
	}

	args, err := EncodeValues[zoned](nil, &v, []string{"at", "ptr", "nul", "gen", "plain"})
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range args[:4] {
		if w, ok := typedarg.WallClockOf(a); !ok || !w.Equal(wall) {
			t.Errorf("argument %d is %#v, want the wall clock %v", i, a, wall)
		}
	}
	if args[4] != any(v.Plain) {
		t.Errorf("a field without a zone binds %#v", args[4])
	}
	for name, a := range map[string]any{
		"MarkArg":  MarkArg[zoned](nil, "at", chicago),
		"MarkArgs": MarkArgs[zoned](nil, []string{"at"}, []any{chicago})[0],
	} {
		if w, ok := typedarg.WallClockOf(a); !ok || !w.Equal(wall) {
			t.Errorf("%s = %#v, want the wall clock %v", name, a, wall)
		}
	}
	a, err := encodeFor[zoned]("nul", berlin)
	if w, ok := typedarg.WallClockOf(a); !ok || !w.Equal(wall) || err != nil {
		t.Errorf("Encode = %#v, %v; want the wall clock %v", a, err, wall)
	}
}

// NULL and the zero time go through unchanged; NULL into a time.Time and a value
// that is no time are errors.
func TestZone_NullAndZero(t *testing.T) {
	read := func(col string, src any) (zoned, error) {
		out, err := All[zoned](&zoneRowsFake{cols: []string{col}, vals: []any{src}}, Mode{})
		if err != nil {
			return zoned{}, err
		}
		return out[0], nil
	}
	if v, err := read("ptr", nil); err != nil || v.Ptr != nil {
		t.Errorf("NULL into a pointer: %+v, %v", v, err)
	}
	if v, err := read("nul", nil); err != nil || v.Null.Valid {
		t.Errorf("NULL into a NullTime: %+v, %v", v, err)
	}
	if v, err := read("at", time.Time{}); err != nil || !v.At.IsZero() {
		t.Errorf("the zero time: %+v, %v", v, err)
	}
	if _, err := read("at", nil); err == nil || !strings.Contains(err.Error(), "NULL") {
		t.Errorf("NULL into a time.Time: %v", err)
	}
	if _, err := read("at", "2026"); err == nil || !strings.Contains(err.Error(), "string") {
		t.Errorf("a string: %v", err)
	}
}

// InColumn reads one column as its field would, when the element type can
// hold a time.
func TestZone_InColumn(t *testing.T) {
	wall := time.Date(2026, 7, 1, 9, 30, 0, 0, time.UTC)
	rows := func() Rows { return &zoneRowsFake{cols: []string{"at"}, vals: []any{wall}} }
	if got, err := Scalars[time.Time](InColumn(rows(), reflect.TypeFor[zoned](), reflect.TypeFor[time.Time](), "at")); err != nil || !got[0].Equal(wall.Add(5*time.Hour)) {
		t.Errorf("at = %v, %v", got, err)
	}
	if got, err := Scalars[any](InColumn(rows(), reflect.TypeFor[zoned](), reflect.TypeFor[any](), "at")); err != nil || !got[0].(time.Time).Equal(wall.Add(5*time.Hour)) {
		t.Errorf("at as any = %v, %v", got, err)
	}
	if got, err := Scalars[time.Time](InColumn(rows(), reflect.TypeFor[zoned](), reflect.TypeFor[time.Time](), "plain")); err != nil || !got[0].Equal(wall) {
		t.Errorf("plain = %v, %v", got, err)
	}
}

type zoneUnknown struct {
	At time.Time `orm:"at,tz:Mars/Olympus"`
}
type zoneEmpty struct {
	At time.Time `orm:"at,tz:"`
}
type zoneLocal struct {
	At time.Time `gorm:"tz:Local"`
}
type zoneNotTime struct {
	At string `orm:"at,tz:UTC"`
}
type zoneCodec struct {
	At time.Time `orm:"at,tz:UTC,codec:json"`
}
type zoneOffsetType struct {
	At time.Time `orm:"at,tz:UTC,type:DATETIMEOFFSET(3)"`
}
type zoneTZType struct {
	At time.Time `gorm:"type:timestamp(3) with time zone;tz:UTC"`
}
type zoneShortType struct {
	At time.Time `orm:"at,type:timestamptz,tz:UTC"`
}

// A tz: option that can't be honoured is an error of the model that names the
// field.
func TestZone_ModelErrors(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"unknown zone":             {ModelError[zoneUnknown](nil), "Mars/Olympus"},
		"no name":                  {ModelError[zoneEmpty](nil), "not the name of a time zone"},
		"Local":                    {ModelError[zoneLocal](nil), "not the name of a time zone"},
		"not a time":               {ModelError[zoneNotTime](nil), "string"},
		"codec":                    {ModelError[zoneCodec](nil), "codec"},
		"datetimeoffset":           {ModelError[zoneOffsetType](nil), "DATETIMEOFFSET(3)"},
		"timestamp with time zone": {ModelError[zoneTZType](nil), "with time zone"},
		"timestamptz":              {ModelError[zoneShortType](nil), "timestamptz"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), "field At: tz:") || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming the field and %q", name, c.err, c.want)
		}
	}
	if err := ModelError[zoned](nil); err != nil {
		t.Errorf("a valid model: %v", err)
	}
}

// A zone is loaded once, so every model shares it.
func TestLoadZone_Once(t *testing.T) {
	a, err := loadZone("Asia/Kolkata")
	b, err2 := loadZone("Asia/Kolkata")
	if err != nil || err2 != nil || a != b {
		t.Errorf("loadZone = %p, %p, %v, %v; want one location", a, b, err, err2)
	}
}
