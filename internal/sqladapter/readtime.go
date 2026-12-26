package sqladapter

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"time"

	"liteorm.org/internal/typedarg"
)

// columnReads are the conversions Config.ReadTime and Config.ReadText give for the
// columns of one result.
type columnReads struct {
	asked bool
	cols  []columnRead // by column; empty when no column has one
}

// columnRead is how the values of one column are read; a nil function leaves the
// driver's value.
type columnRead struct {
	time func(time.Time) time.Time
	text func([]byte) string
}

// Scan scans the current row, converting the values of the columns that
// Config.ReadTime and Config.ReadText name, reading NULL into a named byte-slice type
// (see bytesDest), and a time from text as Config.TextTime says.
func (r *rowsAdapter) Scan(dest ...any) error {
	if (r.readTime != nil || r.readText != nil) && !r.reads.asked {
		types, err := r.rows.ColumnTypes()
		if err != nil {
			return r.closed(err)
		}
		cols := make([]columnRead, len(types))
		some := false
		for i, t := range types {
			name := t.DatabaseTypeName()
			if r.readTime != nil {
				cols[i].time = r.readTime(name)
			}
			if r.readText != nil {
				cols[i].text = r.readText(name)
			}
			some = some || cols[i].time != nil || cols[i].text != nil
			if name == offsetType && i < len(dest) && scansWallClock(dest[i]) {
				return typedarg.ZonedColumnError(t.Name(), name)
			}
		}
		r.reads.asked = true
		if some {
			r.reads.cols = cols
		}
	}
	cols := r.reads.cols
	if len(dest) != len(cols) { // database/sql reports a count of destinations other than the columns'
		cols = nil
	}
	var out []any // dest with its wrapped destinations, once there is one
	for i, d := range dest {
		var w any
		if cols != nil && cols[i].time != nil && !scansWallClock(d) {
			w = &timeDest{dest: d, convert: cols[i].time}
		} else if cols != nil && cols[i].text != nil && takesText(reflect.TypeOf(d), r.keepBytes) {
			w = textDest{dest: d, text: cols[i].text}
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

// store puts src, a time.Time, a string or nil, in dest.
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
