package scan

import (
	"database/sql"
	"database/sql/driver"
	"reflect"
	"testing"
	"time"
)

// tfPlain has no methods, tfTime stores a time or NULL, tfText its text.
type (
	tfPlain  time.Time
	tfTime   time.Time
	tfText   time.Time
	tfNull   sql.NullTime
	tfNullV  sql.Null[time.Time]
	tfSays   time.Time
	tfDenys  time.Time
	tfCounts time.Time
)

func (m tfTime) Value() (driver.Value, error) {
	if time.Time(m).IsZero() {
		return nil, nil
	}
	return time.Time(m), nil
}

func (m tfText) Value() (driver.Value, error) { return time.Time(m).Format(time.DateOnly), nil }

func (tfSays) GormDataType() string         { return "time" }
func (tfSays) Value() (driver.Value, error) { return int64(0), nil }
func (*tfDenys) GormDataType() string       { return "date" }
func (tfCounts) GormDataType() string       { return "int" }

func TestTimeFields(t *testing.T) {
	at := time.Date(2031, 2, 3, 4, 5, 6, 7, time.UTC)
	for _, c := range []struct {
		typ                     reflect.Type
		holds, nullable, byName bool
	}{
		{reflect.TypeFor[time.Time](), true, false, true},
		{reflect.TypeFor[*time.Time](), true, true, true},
		{reflect.TypeFor[sql.NullTime](), true, true, true},
		{reflect.TypeFor[sql.Null[time.Time]](), true, true, true},
		{reflect.TypeFor[tfPlain](), true, false, true},
		{reflect.TypeFor[tfTime](), true, false, true},
		{reflect.TypeFor[*tfTime](), true, true, true},
		{reflect.TypeFor[tfText](), true, false, true},
		{reflect.TypeFor[*tfText](), true, true, true},
		{reflect.TypeFor[tfNull](), true, true, true},
		{reflect.TypeFor[*tfNullV](), true, true, true},
		{reflect.TypeFor[tfSays](), true, false, true},
		{reflect.TypeFor[tfDenys](), true, false, false},
		{reflect.TypeFor[*tfCounts](), true, true, true},
		{reflect.TypeFor[string](), false, false, false},
		{reflect.TypeFor[any](), false, false, false},
		{reflect.TypeFor[int64](), false, false, false},
		{reflect.TypeFor[struct{ time.Time }](), false, false, false},
	} {
		if got := HoldsTime(c.typ); got != c.holds {
			t.Errorf("HoldsTime(%v) = %v", c.typ, got)
		}
		if got := StampedByName(c.typ); got != c.byName {
			t.Errorf("StampedByName(%v) = %v", c.typ, got)
		}
		if !c.holds {
			continue
		}
		if got := HoldsNoTime(c.typ); got != c.nullable {
			t.Errorf("HoldsNoTime(%v) = %v", c.typ, got)
		}
		fv := reflect.New(c.typ).Elem()
		if !IsZeroTime(fv) {
			t.Errorf("a zero %v holds a time", c.typ)
		}
		SetTime(fv, at)
		if IsZeroTime(fv) {
			t.Errorf("%v holds no time after SetTime", c.typ)
		}
		if v := reflect.Indirect(fv); v.CanConvert(timeType) && !v.Convert(timeType).Interface().(time.Time).Equal(at) {
			t.Errorf("%v holds %v, want %v", c.typ, fv, at)
		}
	}
}
