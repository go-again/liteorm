package scan

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"liteorm.org/codec"
)

type (
	countName int32
	textName  string
)

// driverRows scans a NULL as database/sql does.
type driverRows struct{ valueRows }

func (r *driverRows) Scan(dest ...any) error {
	for i, v := range r.vals[r.i-1] {
		if s, ok := dest[i].(sql.Scanner); ok {
			if err := s.Scan(v); err != nil {
				return err
			}
			continue
		}
		d := reflect.ValueOf(dest[i]).Elem()
		if v == nil && !zeroIsNull(d.Type()) {
			return errors.New("converting NULL is unsupported")
		}
		d.SetZero()
	}
	return nil
}

func nullRow(cols ...string) *driverRows {
	r := &driverRows{valueRows{cols: cols, vals: [][]any{make([]any, len(cols))}}}
	r.Next()
	return r
}

// TestNullAsZeroSetsField: a NULL sets a field that can't hold one to zero, over the
// value it had, whatever reads the field: the driver, or an adapter of this package.
func TestNullAsZeroSetsField(t *testing.T) {
	codec.Register("nz-refusing", orElse{err: errors.New("no NULL here")})
	type row struct {
		Text    string
		Named   textName
		Count   countName
		Ratio   float64
		On      bool
		Flag    flagName
		At      time.Time
		Local   time.Time `orm:"local,tz:America/Chicago"`
		Coded   string    `orm:"coded,codec:json"`
		Refused wallClock `orm:"refused,codec:nz-refusing"`
	}
	now := time.Now()
	full := row{"a", "b", 1, 2, true, true, now, now, "c", wallClock{Hour: 1}}
	p := planFor[row]()
	for _, f := range p.fields {
		read := func(mode Mode) (row, error) {
			c, err := p.cursor(nullRow(f.db), mode)
			if err != nil {
				t.Fatal(err)
			}
			v := full
			err = c.scan(reflect.ValueOf(&v).Elem())
			return v, err
		}
		if _, err := read(Mode{}); err == nil {
			t.Errorf("%s: a NULL was read without the mode", f.db)
		}
		got, err := read(Mode{NullAsZero: true})
		want := full
		reflect.ValueOf(&want).Elem().FieldByIndex(f.index).SetZero()
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", f.db, got, err, want)
		}
	}
}

// TestNullAsZeroKeepsNull: a field that can hold a NULL reads it as it does without
// the mode.
func TestNullAsZeroKeepsNull(t *testing.T) {
	type row struct {
		Ptr   *string
		Null  sql.NullString
		Bytes []byte
		Flag  *bool
	}
	s, on := "x", true
	c, err := planFor[row]().cursor(nullRow("ptr", "null", "bytes", "flag"), Mode{NullAsZero: true})
	if err != nil {
		t.Fatal(err)
	}
	v := row{&s, sql.NullString{String: s, Valid: true}, []byte(s), &on}
	if err := c.scan(reflect.ValueOf(&v).Elem()); err != nil || !reflect.DeepEqual(v, row{}) {
		t.Errorf("%+v, %v; want every field NULL", v, err)
	}
	if s != "x" || !on {
		t.Error("a NULL went through a pointer")
	}
}
