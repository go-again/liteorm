package typedarg

import (
	"database/sql/driver"
	"math"
	"reflect"
)

// markUnsigned returns v marked Unsigned when it is a number above math.MaxInt64: an
// unsigned integer, behind pointers, in a sql.Null or from a Value method too. What a Value
// method returns otherwise takes the place of v, so that it runs once.
func markUnsigned(v any) any {
	n, dv := unsigned(v)
	if n > math.MaxInt64 {
		return Arg{Kind: Unsigned, V: n}
	}
	return dv
}

// markBits returns the number whose big-endian bytes v holds, marked Unsigned.
func markBits(v any) any {
	b, ok := v.([]byte)
	if rv := reflect.ValueOf(v); !ok && rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 {
		b = rv.Bytes()
	}
	if len(b) == 0 || len(b) > 8 {
		return v
	}
	var n uint64
	for _, c := range b {
		n = n<<8 | uint64(c)
	}
	return Arg{Kind: Unsigned, V: n}
}

// single returns the single-precision number closest to v, a finite float, as a float64.
func single(v any) any {
	dv, err := driver.DefaultParameterConverter.ConvertValue(v)
	f, ok := dv.(float64)
	if err != nil || !ok {
		return v
	}
	if n := float64(float32(f)); !math.IsInf(n, 0) && !math.IsNaN(n) {
		return n
	}
	return v
}

// AboveInt64 returns the number v is, as markUnsigned reads it, when it is one above
// math.MaxInt64.
func AboveInt64(v any) (n uint64, ok bool) {
	n, _ = unsigned(v)
	return n, n > math.MaxInt64
}

// unsigned returns the number v is, or 0 for anything but an unsigned integer, and what to
// bind in place of v.
func unsigned(v any) (n uint64, bind any) {
	switch t := v.(type) {
	case uint64:
		return t, v
	case nil, bool, string, []byte, int, int8, int16, int32, int64, uint8, uint16, uint32, float32, float64:
		return 0, v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Uint, reflect.Uint64, reflect.Uintptr, reflect.Pointer, reflect.Struct:
	default:
		if _, ok := v.(driver.Valuer); !ok {
			return 0, v
		}
	}
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return 0, v
	}
	if inner, ok := nullable(rv); ok {
		// database/sql converts the value itself and fails for such a number.
		if n, _ := unsigned(inner); n > math.MaxInt64 {
			return n, v
		}
		return 0, v
	}
	if vr, ok := v.(driver.Valuer); ok {
		dv, err := vr.Value()
		if err != nil || dv == nil {
			return 0, v
		}
		if driver.IsValue(dv) {
			return 0, dv
		}
		if dr := reflect.ValueOf(dv); dr.CanUint() {
			return dr.Uint(), dv
		}
		return 0, v
	}
	switch {
	case rv.Kind() == reflect.Pointer:
		if n, _ = unsigned(rv.Elem().Interface()); n > math.MaxInt64 {
			return n, v
		}
		return 0, v
	case rv.CanUint():
		return rv.Uint(), v
	}
	return 0, v
}

// nullable returns the value of rv when it is a sql.Null, or a pointer to one, that holds one.
func nullable(rv reflect.Value) (v any, ok bool) {
	rv = reflect.Indirect(rv)
	if t := rv.Type(); t.Kind() != reflect.Struct || t.PkgPath() != "database/sql" || t.NumField() != 2 || t.Field(1).Name != "Valid" || !rv.Field(1).Bool() {
		return nil, false
	}
	return rv.Field(0).Interface(), true
}
