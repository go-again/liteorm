package random_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// kind is the kind of value a column holds, whatever its Go type.
type kind int

const (
	kindInt kind = iota
	kindUint
	kindFloat
	kindString
	kindBool
	kindTime
	kindBytes
	kindJSON // a field with the json codec; its value is the JSON text
	kindUUID // its value is the text
)

// val is the value of a column in its plain form: nil for NULL, int64, uint64, float64,
// string, bool, time.Time in UTC, blob or jsonText.
type val any

type (
	blob     string
	jsonText string
)

// pending stands for a value that the database chooses, until a read tells it.
type pending struct{}

// anything matches every value in a comparison.
type anything struct{}

// row holds the values of a model's columns in their order.
type row []val

func (r row) clone() row { return slices.Clone(r) }

// compareVals orders two values of one kind, neither of them NULL.
func compareVals(a, b val) int {
	switch a := a.(type) {
	case int64:
		switch b := b.(type) {
		case int64:
			return cmp.Compare(a, b)
		case float64:
			return cmp.Compare(float64(a), b)
		}
	case uint64:
		return cmp.Compare(a, b.(uint64))
	case float64:
		switch b := b.(type) {
		case float64:
			return cmp.Compare(a, b)
		case int64:
			return cmp.Compare(a, float64(b))
		}
	case string:
		return strings.Compare(a, b.(string))
	case blob:
		return strings.Compare(string(a), string(b.(blob)))
	case jsonText:
		return strings.Compare(string(a), string(b.(jsonText)))
	case bool:
		return cmp.Compare(boolInt(a), boolInt(b.(bool)))
	case time.Time:
		return a.Compare(b.(time.Time))
	}
	panic(fmt.Sprintf("can't compare %T with %T", a, b))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// average is the mean of some numbers, whose last digit depends on how the server divides.
type average float64

// sameVal tells whether got is the value want asks for.
func sameVal(want, got val) bool {
	switch want.(type) {
	case anything:
		return true
	case pending:
		return got != nil
	case nil:
		return got == nil
	case average:
		g, ok := got.(float64)
		w := float64(want.(average))
		return ok && math.Abs(g-w) <= 1e-15*math.Abs(w)
	}
	if got == nil || reflect.TypeOf(want) != reflect.TypeOf(got) {
		return false
	}
	return compareVals(want, got) == 0
}

func sameRow(want, got row) bool {
	return slices.EqualFunc(want, got, sameVal)
}

func showVal(v val) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case pending:
		return "<any key>"
	case anything:
		return "<anything>"
	case time.Time:
		return v.Format(time.RFC3339Nano)
	case string:
		return strconv.Quote(v)
	case blob:
		return fmt.Sprintf("x'%x'", string(v))
	}
	return fmt.Sprint(v)
}

// fromGo reads a field into its plain value.
func fromGo(k kind, v reflect.Value) val {
	if k == kindJSON {
		if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Map || v.Kind() == reflect.Slice) && v.IsNil() {
			return nil
		}
		b, err := json.Marshal(v.Interface())
		if err != nil {
			panic(err)
		}
		return jsonText(b)
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct && v.Type() != reflect.TypeFor[time.Time]() {
		if !v.FieldByName("Valid").Bool() {
			return nil
		}
		v = v.Field(0)
	}
	switch k {
	case kindUUID:
		return v.Interface().(uuid.UUID).String()
	case kindInt:
		return v.Int()
	case kindUint:
		return v.Uint()
	case kindFloat:
		return v.Float()
	case kindString:
		return v.String()
	case kindBool:
		return v.Bool()
	case kindTime:
		return v.Interface().(time.Time).UTC()
	case kindBytes:
		if v.IsNil() {
			return nil
		}
		return blob(v.Bytes())
	}
	panic("unknown kind")
}

// toGo stores a plain value in a field.
func toGo(k kind, dst reflect.Value, v val) {
	dst.SetZero()
	if v == nil {
		return
	}
	if k == kindJSON {
		if err := json.Unmarshal([]byte(v.(jsonText)), dst.Addr().Interface()); err != nil {
			panic(err)
		}
		return
	}
	for dst.Kind() == reflect.Pointer {
		dst.Set(reflect.New(dst.Type().Elem()))
		dst = dst.Elem()
	}
	if dst.Kind() == reflect.Struct && dst.Type() != reflect.TypeFor[time.Time]() {
		dst.FieldByName("Valid").SetBool(true)
		dst = dst.Field(0)
	}
	if k == kindUUID {
		dst.Set(reflect.ValueOf(uuid.MustParse(v.(string))))
		return
	}
	switch v := v.(type) {
	case int64:
		dst.SetInt(v)
	case uint64:
		dst.SetUint(v)
	case float64:
		dst.SetFloat(v)
	case string:
		dst.SetString(v)
	case bool:
		dst.SetBool(v)
	case time.Time:
		dst.Set(reflect.ValueOf(v))
	case blob:
		dst.SetBytes([]byte(v))
	default:
		panic(fmt.Sprintf("can't store a %T", v))
	}
}

// arg is a value as an application passes it to a raw condition.
func arg(v val) any {
	switch v := v.(type) {
	case blob:
		return []byte(v)
	case jsonText:
		return string(v)
	}
	return v
}

// goLit writes a plain value as Go source of its plain type.
func goLit(v val) string {
	switch v := v.(type) {
	case nil:
		return "nil"
	case pending, anything:
		return "0"
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		if v == math.Trunc(v) && math.Abs(v) < 1e15 {
			return strconv.FormatFloat(v, 'f', 1, 64)
		}
		return strconv.FormatFloat(v, 'g', -1, 64)
	case string:
		if len(v) > 200 && strings.Count(v, v[:1]) == len(v) {
			return fmt.Sprintf("strings.Repeat(%q, %d)", v[:1], len(v))
		}
		return strconv.Quote(v)
	case bool:
		return strconv.FormatBool(v)
	case time.Time:
		return fmt.Sprintf("time.Date(%d, %d, %d, %d, %d, %d, %d, time.UTC)", v.Year(), v.Month(), v.Day(), v.Hour(), v.Minute(), v.Second(), v.Nanosecond())
	case blob:
		return fmt.Sprintf("[]byte(%q)", string(v))
	case jsonText:
		return strconv.Quote(string(v))
	}
	panic(fmt.Sprintf("no literal for a %T", v))
}

// goArg writes a value as an argument of a raw condition, whose type isn't given by the
// parameter it is passed to.
func goArg(v val) string {
	switch v.(type) {
	case int64, uint64:
		return fmt.Sprintf("%T(%s)", v, goLit(v))
	}
	return goLit(v)
}

// goField writes a value as Go source of a field's type.
func goField(k kind, t reflect.Type, v val) string {
	switch {
	case v == nil:
		if t.Kind() == reflect.Struct {
			return typeName(t) + "{}"
		}
		return "nil"
	case k == kindJSON:
		return fmt.Sprintf("fromJSON[%s](%s)", typeName(t), goLit(v))
	case t.Kind() == reflect.Pointer:
		return "new(" + goTyped(t.Elem(), v) + ")"
	case t.Kind() == reflect.Struct && t != reflect.TypeFor[time.Time]():
		return fmt.Sprintf("%s{%s: %s, Valid: true}", typeName(t), t.Field(0).Name, goLit(v))
	}
	return goLit(v)
}

func goTyped(t reflect.Type, v val) string {
	switch v.(type) {
	case bool, string, time.Time:
		if t.Name() == "string" || t.Name() == "bool" || t.Name() == "Time" {
			return goLit(v)
		}
	}
	return typeName(t) + "(" + goLit(v) + ")"
}

func typeName(t reflect.Type) string {
	if t.PkgPath() == "database/sql" && strings.HasPrefix(t.Name(), "Null[") {
		return "sql.Null[" + typeName(t.Field(0).Type) + "]"
	}
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + typeName(t.Elem())
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return "[]byte"
		}
		return "[]" + typeName(t.Elem())
	}
	if t.PkgPath() == reflect.TypeFor[column]().PkgPath() {
		return t.Name()
	}
	return t.String()
}

// errClass is what an error has to match to count as the expected one.
type errClass string

const (
	noError       errClass = ""
	errNoRows     errClass = "ErrNoRows"
	errUnique     errClass = "ErrUnique"
	errNotNull    errClass = "ErrNotNull"
	errCheck      errClass = "ErrCheck"
	errForeignKey errClass = "ErrForeignKey"
	errUnfiltered errClass = "ErrUnfilteredWrite"
	errCallback   errClass = "the callback's error"
	errCanceled   errClass = "the context's error"
	errTwice      errClass = "a row is written twice"
	errEmptyTime  errClass = "MySQL makes an empty text of a time"
	errRefused    errClass = "an error from before the statement"
)
