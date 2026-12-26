package sqladapter

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"time"

	"liteorm.org/internal/typedarg"
)

// timeColumns are the conversions Config.ReadTime gives for the columns of one
// result.
type timeColumns struct {
	asked   bool
	convert []func(time.Time) time.Time // by column, nil for none; empty when no column has one
}

// Scan scans the current row, converting the times of the columns that
// Config.ReadTime names, reading NULL into a named byte-slice type (see bytesDest),
// and a time from text as Config.TextTime says.
func (r *rowsAdapter) Scan(dest ...any) error {
	if r.readTime != nil && !r.times.asked {
		types, err := r.rows.ColumnTypes()
		if err != nil {
			return err
		}
		convert := make([]func(time.Time) time.Time, len(types))
		for i, t := range types {
			name := t.DatabaseTypeName()
			convert[i] = r.readTime(name)
			if name == offsetType && i < len(dest) && scansWallClock(dest[i]) {
				return typedarg.ZonedColumnError(t.Name(), name)
			}
		}
		r.times.asked = true
		if slices.ContainsFunc(convert, func(f func(time.Time) time.Time) bool { return f != nil }) {
			r.times.convert = convert
		}
	}
	convert := r.times.convert
	if len(dest) != len(convert) { // database/sql reports a count of destinations other than the columns'
		convert = nil
	}
	var out []any // dest with its wrapped destinations, once there is one
	for i, d := range dest {
		var w any
		if convert != nil && convert[i] != nil && !scansWallClock(d) {
			w = &timeDest{dest: d, convert: convert[i]}
		} else if b, ok := namedBytes(d); ok {
			w = bytesDest{b}
		} else {
			continue
		}
		if out == nil {
			out = slices.Clone(dest)
		}
		out[i] = w
	}
	if out == nil {
		out = dest
	}
	if r.textTimes {
		if wrapped, ok := r.textTimeDests(out); ok {
			out = wrapped
		}
		return r.scanRow(out, false)
	}
	err := r.scanRow(out, false)
	if err != nil && r.textTime != nil {
		err = r.scanTextTimes(out, err)
	}
	return err
}

// offsetType is the database type whose times have an offset of their own.
const offsetType = "DATETIMEOFFSET"

// scansWallClock reports whether dest puts the times it is given in a zone
// itself.
func scansWallClock(dest any) bool {
	_, ok := dest.(typedarg.WallClockScanner)
	return ok
}

// timeDest is a scan destination that converts the time it is given and stores it
// in dest, by the rules database/sql stores a time.Time or a NULL with.
type timeDest struct {
	dest    any
	convert func(time.Time) time.Time
}

func (d *timeDest) Scan(src any) error {
	if t, ok := src.(time.Time); ok {
		src = d.convert(t)
	}
	return store(d.dest, src)
}

// store puts src, a time.Time or nil, in dest.
func store(dest, src any) error {
	if s, ok := dest.(sql.Scanner); ok {
		return s.Scan(src)
	}
	p := reflect.ValueOf(dest)
	if p.Kind() != reflect.Pointer || p.IsNil() {
		return fmt.Errorf("liteorm: the scan destination %T is not a pointer to a value", dest)
	}
	v := p.Elem()
	bytes := v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8
	if src == nil {
		if bytes || v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			v.SetZero()
			return nil
		}
		return fmt.Errorf("liteorm: cannot store NULL in a %s", v.Type())
	}
	s := reflect.ValueOf(src)
	t, isTime := src.(time.Time)
	switch {
	case s.Type().AssignableTo(v.Type()):
		v.Set(s)
	case v.Kind() == reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		return store(v.Interface(), src)
	case v.Kind() == s.Kind() && s.Type().ConvertibleTo(v.Type()):
		v.Set(s.Convert(v.Type()))
	case isTime && v.Kind() == reflect.String:
		v.SetString(t.Format(time.RFC3339Nano))
	case isTime && bytes:
		v.SetBytes([]byte(t.Format(time.RFC3339Nano)))
	default:
		return fmt.Errorf("liteorm: cannot store a %T in a %s", src, v.Type())
	}
	return nil
}
