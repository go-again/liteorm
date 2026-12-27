package scan

import (
	"fmt"
	"reflect"
	"strings"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/typedarg"
)

// Fields are the fields of a model by the column each belongs to, those that are
// not readable included. A statement gets them once and looks up every column it
// names in them.
type Fields struct{ p *plan }

// FieldsOfType returns the fields of the model t.
func FieldsOfType(t reflect.Type) Fields { return Fields{planForType(t)} }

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

// IsKey reports whether the field is the model's primary key or part of it.
func (c ColumnField) IsKey() bool { return c.f.pk }

// Updatable reports whether updates write the field, by its permissions (see
// UpdateColumns).
func (c ColumnField) Updatable() bool { return c.f.access.Update }

// CodecStorage returns the storage kind of the field's codec; ok is false when
// it has none.
func (c ColumnField) CodecStorage() (kind codec.StorageKind, ok bool) {
	if c.f.codec == nil {
		return codec.StorageText, false
	}
	return codec.StorageKindOf(c.f.codec), true
}

// TakesNull reports whether an update may set the column to NULL: a read gives one back,
// since the field has a value for it (see readsNull) or the handle reads it as zero
// (nullAsZero), or an insert of the model stores one, by default:null. The last two don't
// count for a column that is NOT NULL. It is false for a primary key.
func (c ColumnField) TakesNull(nullAsZero bool) bool {
	return !c.IsKey() && (c.f.readsNull() || !c.f.notNull && (nullAsZero || c.f.nullDefault))
}

// NotNull reports whether the column is NOT NULL, by its tag or as one of the primary key.
func (c ColumnField) NotNull() bool { return c.f.notNull }

// Encode returns v as a statement compares it with the column: encoded by the
// field's codec, if it has one, and marked for the column type the field
// declares. For a codec v is first converted to the field's own type, through
// pointers and sql.Null wrappers; a value the field could not hold is an error.
// A nil pointer or an invalid sql.Null is NULL.
func (c ColumnField) Encode(d dialect.Dialect, v any) (any, error) {
	v, err := c.f.encode(v)
	if err != nil {
		return nil, err
	}
	return c.Mark(d, v), nil
}

// Store returns v as an insert would bind it into the column. It is Encode, except that a
// value the codec encodes as nothing, such as the null of JSON, is NULL where the column
// and the field can hold one. A comparison keeps the encoded form, since no row compares
// equal or unequal to NULL.
func (c ColumnField) Store(d dialect.Dialect, v any) (any, error) {
	v, err := c.f.encodeFor(v, true)
	if err != nil {
		return nil, err
	}
	return c.Mark(d, v), nil
}

// encode is ColumnField.Encode without the mark.
func (f *field) encode(v any) (any, error) { return f.encodeFor(v, false) }

// encodeFor is ColumnField.Store without the mark when store is set, else encode.
func (f *field) encodeFor(v any, store bool) (any, error) {
	if f.codec == nil {
		return v, nil
	}
	fv := reflect.New(f.typ).Elem()
	null, err := assign(fv, v)
	if err == nil && !null {
		if v, err = f.codec.Encode(fv.Interface()); store {
			v = f.stored(fv.Interface(), v)
		}
	}
	switch {
	case err != nil:
		return nil, fmt.Errorf("liteorm: encode column %q: %w", f.db, err)
	case null:
		return nil, nil
	}
	return v, nil
}

// Mark returns v marked for the column type the field declares and put in the
// zone it declares. It applies no codec.
func (c ColumnField) Mark(d dialect.Dialect, v any) any { return c.f.mark(d, v) }

// ArgKind returns the kind d gives the field's values (see [typedarg.Typer] and
// [typedarg.DeclaredTyper]).
func (c ColumnField) ArgKind(d dialect.Dialect) typedarg.Kind { return c.f.argKind(d) }

// NotJSON says why the column does not hold JSON, or "" when it may. It may when
// the field declares a JSON column type, when its codec stores text, and when it
// is a string or bytes, which hold JSON as it is written, or a type that converts
// itself.
func (c ColumnField) NotJSON() string {
	if len(c.f.sqlType) >= 4 && strings.EqualFold(c.f.sqlType[:4], "json") {
		return ""
	}
	if kind, ok := c.CodecStorage(); ok {
		if kind == codec.StorageText {
			return ""
		}
		return "its field is stored through a codec as " + kind.String()
	}
	switch familyOf(c.f.typ) {
	case familyUnknown, familyString, familyBytes:
		return ""
	}
	return "its field is a " + c.f.typ.String()
}

// NotArrayOf says why the column is not an array with elements of type elem, or
// "" when it may be. It may when the field is a slice or a fixed-size array whose
// elements, or those of its innermost arrays, elem matches (see KindsMatch), when
// it is a string, which holds the array as the server's text, or a type that
// converts itself, and when it is anything else but declares an array column type.
func (c ColumnField) NotArrayOf(elem reflect.Type) string {
	declared := strings.HasSuffix(c.f.sqlType, "]") || strings.Contains(strings.ToLower(c.f.sqlType), " array")
	if kind, ok := c.CodecStorage(); ok {
		if declared {
			return ""
		}
		return "its field is stored through a codec as " + kind.String()
	}
	t := nullBase(c.f.typ)
	if f := familyOf(t); f == familyUnknown || f == familyString {
		return ""
	}
	if !isList(t) || !declared && t.Elem().Kind() == reflect.Uint8 {
		if declared {
			return ""
		}
		return "its field is a " + c.f.typ.String()
	}
	for et := nullBase(t.Elem()); ; et = nullBase(et.Elem()) {
		if KindsMatch(elem, et) {
			return ""
		}
		if !isList(et) {
			return "its field is a " + c.f.typ.String() + ", whose elements a " + elem.String() + " does not fit"
		}
	}
}

// isList reports whether t is a slice or a fixed-size array.
func isList(t reflect.Type) bool { return t.Kind() == reflect.Slice || t.Kind() == reflect.Array }

// argKind returns the kind d gives the field's values, by the column type the
// field declares, else by whether its column stores bytes, or text that comes as bytes.
func (f *field) argKind(d dialect.Dialect) typedarg.Kind {
	t, ok := d.(typedarg.Typer)
	if !ok {
		if u, ok := d.(typedarg.DeclaredTyper); ok {
			return u.DeclaredKind(f.declaredType(d))
		}
		return typedarg.None
	}
	sqlType := f.declaredType(d)
	switch {
	case sqlType != "":
		return t.ArgKind(sqlType)
	case goclass.Of(f.columnGoType()) == goclass.Bytes:
		return typedarg.Binary
	case f.textBytes || f.codec != nil && goclass.Of(f.columnGoType()) == goclass.Text:
		return typedarg.NVarChar
	}
	return typedarg.None
}

// declaredType returns the SQL type of the field's column on d, by the field's tag, else
// by the field's Go type; "" when neither names one.
func (f *field) declaredType(d dialect.Dialect) string {
	if f.named {
		return NamedColumnType(d, f.typ)
	}
	if f.precise != nil {
		return ChosenColumnType(d, f.precise)
	}
	return f.sqlType
}

// columnGoType returns the canonical Go type name that decides the type of the
// field's column when the field declares no SQL type.
func (f *field) columnGoType() string {
	if f.goType == "" {
		return GoTypeName(storageGoType(codec.StorageKindOf(f.codec)))
	}
	return f.goType
}

// marks reports whether argKind may return anything but None for the field.
func (f *field) marks() bool {
	return f.sqlType != "" || f.named || f.precise != nil || f.textBytes || f.codec != nil || goclass.Of(f.goType) == goclass.Bytes
}

// mark returns v marked for the type of f's column (see argKind) and, for a field
// with a zone, as a wall clock in that zone.
func (f *field) mark(d dialect.Dialect, v any) any {
	if f.zone != nil {
		return typedarg.MarkWallClock(f.argKind(d), f.zone, v)
	}
	return typedarg.Mark(f.argKind(d), v)
}
