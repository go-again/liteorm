package scan

import (
	"fmt"
	"reflect"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// Fields are the fields of a model by the column each belongs to, those that are
// not readable included. A statement gets them once and looks up every column it
// names in them.
type Fields struct{ p *plan }

// FieldsOf returns the fields of T.
func FieldsOf[T any]() Fields { return Fields{planFor[T]()} }

// Has reports whether the model has the column col.
func (fs Fields) Has(col string) bool {
	_, ok := fs.p.byDB[col]
	return ok
}

// Of returns the field of the column col; ok is false when the model has no such
// column.
func (fs Fields) Of(col string) (cf ColumnField, ok bool) {
	i, ok := fs.p.byDB[col]
	if !ok {
		return ColumnField{}, false
	}
	return ColumnField{&fs.p.fields[i]}, true
}

// ColumnField is the field a column of a model belongs to, for checking and
// encoding the values a statement binds to the column.
type ColumnField struct{ f *field }

// Type returns the field's Go type.
func (c ColumnField) Type() reflect.Type { return c.f.typ }

// CodecStorage returns the storage kind of the field's codec; ok is false when
// it has none.
func (c ColumnField) CodecStorage() (kind codec.StorageKind, ok bool) {
	if c.f.codec == nil {
		return codec.StoreText, false
	}
	return codec.StorageKindOf(c.f.codec), true
}

// TakesNull reports whether the field has a Go value for NULL, so that a write
// of the model could store one and a read gives it back: a pointer, a slice, a
// map, an interface or a type that scans itself (the sql.Null types). It is
// false for a primary key.
func (c ColumnField) TakesNull() bool {
	if c.f.pk {
		return false
	}
	switch c.f.kind {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface:
		return true
	}
	return reflect.PointerTo(c.f.typ).Implements(scannerType)
}

// Encode returns v as an insert would bind it into the column: encoded by the
// field's codec, if it has one, and marked for the column type the field
// declares. For a codec v is first converted to the field's own type, through
// pointers and sql.Null wrappers; a value the field could not hold is an error.
// A nil pointer or an invalid sql.Null is NULL.
func (c ColumnField) Encode(d dialect.Dialect, v any) (any, error) {
	if c.f.codec != nil {
		fv := reflect.New(c.f.typ).Elem()
		null, err := assign(fv, v)
		if err != nil {
			return nil, fmt.Errorf("liteorm: encode column %q: %w", c.f.db, err)
		}
		if null {
			return nil, nil
		}
		if v, err = c.f.codec.Encode(fv.Interface()); err != nil {
			return nil, fmt.Errorf("liteorm: encode column %q: %w", c.f.db, err)
		}
	}
	return c.Mark(d, v), nil
}

// Mark returns v marked for the column type the field declares. It applies no
// codec.
func (c ColumnField) Mark(d dialect.Dialect, v any) any { return typedarg.Mark(c.f.argKind(d), v) }

// argKind returns the kind d gives the field's values, by the column type the
// field declares.
func (f *field) argKind(d dialect.Dialect) typedarg.Kind {
	if f.sqlType == "" {
		return typedarg.None
	}
	if t, ok := d.(typedarg.Typer); ok {
		return t.ArgKind(f.sqlType)
	}
	return typedarg.None
}
