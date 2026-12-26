package scan

import (
	"context"
	"iter"
	"reflect"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// The tests name a model by a type parameter where the package takes its reflect.Type.

func planFor[T any]() *plan {
	return planForType(reflect.TypeFor[T]())
}

func FieldsOf[T any]() Fields { return FieldsOfType(reflect.TypeFor[T]()) }

func ModelError[T any](d dialect.Dialect) error { return ModelErrorOf(reflect.TypeFor[T](), d) }

func Columns[T any](skipAuto bool) []string { return ColumnsOf(reflect.TypeFor[T](), skipAuto) }

func ReadColumns[T any]() []string { return ReadColumnsOf(reflect.TypeFor[T]()) }

func CreateColumns[T any]() []string { return CreateColumnsOf(reflect.TypeFor[T]()) }

func UpdateColumns[T any]() []string { return UpdateColumnsOf(reflect.TypeFor[T]()) }

func PrimaryKey[T any]() (string, bool) {
	pks := PrimaryKeysOf(reflect.TypeFor[T]())
	if len(pks) == 0 {
		return "", false
	}
	return pks[0], true
}

func PrimaryKeys[T any]() []string { return PrimaryKeysOf(reflect.TypeFor[T]()) }

func Values[T any](v *T, cols []string) []any { return ValuesOf(reflect.ValueOf(v).Elem(), cols) }

func EncodeValues[T any](d dialect.Dialect, v *T, cols []string) ([]any, error) {
	return EncodeValuesOf(d, reflect.ValueOf(v).Elem(), cols)
}

func StorageType[T any](d dialect.Dialect, col string) (goType, sqlType string, ok bool) {
	return StorageTypeOf(d, reflect.TypeFor[T](), col)
}

func HoldsNull[T any](col string) bool { return HoldsNullOf(reflect.TypeFor[T](), col) }

func ArgKind[T any](d dialect.Dialect, col string) typedarg.Kind {
	return ArgKindOf(d, reflect.TypeFor[T](), col)
}

func MarkArg[T any](d dialect.Dialect, col string, v any) any {
	return MarkArgOf(d, reflect.TypeFor[T](), col, v)
}

func MarkArgs[T any](d dialect.Dialect, cols []string, vals []any) []any {
	return MarkRowOf(d, reflect.TypeFor[T](), cols, vals)
}

func Iter[T any](ctx context.Context, rows Rows, mode Mode) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		var v T
		Each(ctx, rows, &v, mode, func(err error) bool { return yield(v, err) })
	}
}
