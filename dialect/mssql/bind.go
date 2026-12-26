package mssql

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golang-sql/civil"
	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/typedarg"
)

// bind is the sqladapter.Config.ArgsFor function: it returns args with each value
// the driver would bind by its Go type alone, or wrongly, replaced by the type its place in query
// asks for, and without marks. It returns args itself when nothing changes, and
// never modifies it.
func (z *zone) bind(query string, args []any) []any {
	var out []any
	st := statement{query: query}
	for i, a := range args {
		v, changed := z.bindArg(a, typedarg.Arg{}, func() bool { return st.compares(paramName(a, i)) })
		if !changed {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = v
	}
	if out == nil {
		return args
	}
	return out
}

// bindArg returns what the driver gets for a, marked as mark says, and whether that
// may differ from a. compared tells the role of an argument without one.
//
// The driver sends an int8 as a TINYINT, which has no sign: -1 arrives as 255. It goes
// as an INT instead, the type of an int8 field's column, and that of an output parameter as a
// BIGINT. For a NULL NullUniqueIdentifier it sends the bytes of an id after the length 0, which
// the server reads as the next argument, so that one goes as a plain NULL.
func (z *zone) bindArg(a any, mark typedarg.Arg, compared func() bool) (any, bool) {
	switch v := a.(type) {
	case typedarg.Arg:
		inner, _ := z.bindArg(v.V, v, compared)
		return inner, true
	case sql.NamedArg:
		inner, changed := z.bindArg(v.Value, mark, compared)
		v.Value = inner
		return v, changed
	case time.Time:
		return z.bindTime(v, mark, compared), true
	case *time.Time:
		if v != nil {
			return z.bindTime(*v, mark, compared), true
		}
	case mssqldriver.DateTime1:
		if z.loc != nil {
			return mssqldriver.DateTime1(z.in(time.Time(v))), true
		}
	case mssqldriver.NullUniqueIdentifier:
		if !v.Valid {
			return nil, true
		}
	case int8:
		return int32(v), true
	case sql.Out:
		if p, ok := v.Dest.(*int8); ok && p != nil {
			v.Dest = &outInt8{p}
			return v, true
		}
	case string:
		if mark.Kind == typedarg.VarChar && isASCII(v) {
			return mssqldriver.VarChar(v), true
		}
	default:
		if mark.Role == typedarg.Unknown && isNullBytes(a) {
			return []byte(nil), true
		}
	}
	return a, false
}

// outInt8 is an int8 that takes the value of an output parameter, bound as a BIGINT.
type outInt8 struct{ dest *int8 }

func (o outInt8) Value() (driver.Value, error) { return int64(*o.dest), nil }

func (o *outInt8) Scan(src any) error {
	var n sql.Null[int8]
	if err := n.Scan(src); err != nil {
		return err
	}
	if !n.Valid {
		return errors.New("mssql: converting NULL to int8 is unsupported")
	}
	*o.dest = n.V
	return nil
}

// isNullBytes reports whether a, an argument of SQL a caller wrote, is the NULL of a
// type that holds bytes: a nil pointer to a slice of bytes, or an invalid sql.Null of
// one. The driver binds it as NVARCHAR, which the server doesn't convert to
// VARBINARY.
func isNullBytes(a any) bool {
	if a == nil {
		return false
	}
	t := reflect.TypeOf(a)
	if k := t.Kind(); k != reflect.Pointer && k != reflect.Struct || goclass.Of(scan.ColumnGoType(t)) != goclass.Bytes {
		return false
	}
	v, err := driver.DefaultParameterConverter.ConvertValue(a)
	return err == nil && v == nil
}

// bindTime returns what the driver gets for t, by the declared type of its column
// first and by its role next. By default that is t with its offset in the zone, a
// DATETIMEOFFSET, of which a zone-less column stores the wall clock and a
// DATETIMEOFFSET column the instant. A zone-less column compared with one is taken
// to be in UTC, so with a zone set, a compared time goes as its wall clock, a
// DATETIME2.
//
// The driver moves a time outside DATETIME's years to the nearest one inside, so
// for a DATETIME column such a time goes as it would for any other, and the server
// refuses to store it.
//
// A time marked as a wall clock is already in its column's zone, so it goes as it
// reads, whatever the role and the zone: by its declared type as above, else as a
// DATETIME2.
func (z *zone) bindTime(t time.Time, mark typedarg.Arg, compared func() bool) any {
	if wall, ok := typedarg.WallClockOf(mark); ok {
		return bindWallClock(wall, mark.Kind)
	}
	t = z.in(t)
	switch mark.Kind {
	case typedarg.DateTime:
		if holdsDateTime(t) {
			return mssqldriver.DateTime1(t)
		}
	case typedarg.Date:
		return civil.DateOf(t)
	case typedarg.TimeOfDay:
		return civil.TimeOf(t)
	case typedarg.Instant:
		return t
	}
	if z.loc != nil && (mark.Role == typedarg.Compared || mark.Role == typedarg.Unknown && compared()) {
		return civil.DateTimeOf(t)
	}
	return t
}

// holds reports whether a column stores t as it is: with a year from 1 to 9999. The driver
// moves any other time to the nearest one in these years, or to another day. That gives a
// comparison the right rows, but is not to be stored. A time of day goes without its year, and
// time.Parse gives one the year 0.
func (z *zone) holds(t time.Time, mark typedarg.Arg) bool {
	if mark.Role != typedarg.Written || mark.Kind == typedarg.TimeOfDay {
		return true
	}
	if !mark.WallClock {
		t = z.in(t)
	}
	return t.Year() >= 1 && t.Year() <= 9999
}

// bindWallClock returns what the driver gets for t, the date and time of day a
// column of kind k stores, read in UTC: a type without an offset.
func bindWallClock(t time.Time, k typedarg.Kind) any {
	switch k {
	case typedarg.DateTime:
		if holdsDateTime(t) {
			return mssqldriver.DateTime1(t)
		}
	case typedarg.Date:
		return civil.DateOf(t)
	case typedarg.TimeOfDay:
		return civil.TimeOf(t)
	}
	return civil.DateTimeOf(t)
}

// statement is the text of a statement the builders may not have written, read for
// the parameters it compares once an argument needs to know.
type statement struct {
	query    string
	compared map[string]bool
}

func (s *statement) compares(param string) bool {
	if s.compared == nil {
		s.compared = comparedParams(s.query)
	}
	return s.compared[param]
}

// paramName is the name, in lower case, a statement refers to args[i] by.
func paramName(arg any, i int) string {
	if n, ok := arg.(sql.NamedArg); ok && n.Name != "" {
		return strings.ToLower(n.Name)
	}
	return "p" + strconv.Itoa(i+1)
}

// The years a DATETIME holds.
const (
	minDateTimeYear = 1753
	maxDateTimeYear = 9999
)

// holdsDateTime reports whether t is in the years a DATETIME holds.
func holdsDateTime(t time.Time) bool {
	return t.Year() >= minDateTimeYear && t.Year() <= maxDateTimeYear
}

// isASCII reports whether s can go as a VARCHAR unchanged: the driver sends its
// bytes as they are, so a string beyond ASCII would be read in the code page of the
// database.
func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r >= utf8.RuneSelf })
}
