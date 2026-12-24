package sqladapter

import (
	"bytes"
	"database/sql"
	"fmt"
	"reflect"
)

var (
	byteType     = reflect.TypeFor[byte]()
	bytesType    = reflect.TypeFor[[]byte]()
	rawBytesType = reflect.TypeFor[sql.RawBytes]()
	scannerType  = reflect.TypeFor[sql.Scanner]()
)

// namedBytes returns the value dest points to when it is a named byte-slice
// type (net.IP, net.HardwareAddr, json.RawMessage, a program's own) that
// database/sql reads without a Scanner: a type other than []byte and
// sql.RawBytes, which database/sql reads NULL into itself, whose pointer is no
// sql.Scanner.
func namedBytes(dest any) (reflect.Value, bool) {
	t := reflect.TypeOf(dest)
	if t == nil || t.Kind() != reflect.Pointer {
		return reflect.Value{}, false
	}
	e := t.Elem()
	if e.Kind() != reflect.Slice || e.Elem() != byteType || e == bytesType || e == rawBytesType || t.Implements(scannerType) {
		return reflect.Value{}, false
	}
	p := reflect.ValueOf(dest)
	if p.IsNil() {
		return reflect.Value{}, false
	}
	return p.Elem(), true
}

// bytesDest is a scan destination that reads NULL into a named byte-slice type
// as the nil slice, as database/sql reads it into a []byte, and every other
// value by the rules database/sql reads one into the type with: a []byte as a
// copy of it, a value of a byte-slice type as itself, converted, and anything
// else as an error.
type bytesDest struct{ v reflect.Value }

func (d bytesDest) Scan(src any) error {
	if src == nil {
		d.v.SetZero()
		return nil
	}
	if b, ok := src.([]byte); ok {
		d.v.SetBytes(bytes.Clone(b))
		return nil
	}
	s := reflect.ValueOf(src)
	switch t := d.v.Type(); {
	case s.Type().AssignableTo(t):
		d.v.Set(s)
	case s.Kind() == reflect.Slice && s.Type().ConvertibleTo(t):
		d.v.Set(s.Convert(t))
	default:
		return fmt.Errorf("liteorm: cannot store a %T in a %s", src, t)
	}
	return nil
}
