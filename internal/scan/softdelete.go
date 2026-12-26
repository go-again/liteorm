package scan

import (
	"reflect"
	"slices"
	"strings"
)

// TypeName names a Go type by its package's import path and its own name, for a type of a
// package this module doesn't import.
type TypeName struct{ PkgPath, Name string }

// GormDeletedAt is the field type that makes a column the soft-delete column without an
// option: a nullable time whose methods add the condition and the update to the statements
// of GORM. Tests of this module, which can't import GORM, put a type of their own here.
var GormDeletedAt = TypeName{"gorm.io/gorm", "DeletedAt"}

// IsGormDeletedAt reports whether a field of type t is a gorm.DeletedAt or points to one.
func IsGormDeletedAt(t reflect.Type) bool {
	t = derefType(t)
	return TypeName{t.PkgPath(), t.Name()} == GormDeletedAt
}

// HiddenSoftDeletes returns the columns of the gorm.DeletedAt fields of t that Go hides
// behind a less nested field of the same name and column (see Shadowed). The column stays
// the soft-delete one whatever the type of the field that hides it.
func HiddenSoftDeletes(t reflect.Type) []string {
	var cols []string
	for _, index := range ShadowedIn(t) {
		at, prefix := t, ""
		for i, x := range index {
			sf := derefType(at).Field(x)
			at = sf.Type
			if i < len(index)-1 {
				p, _ := EmbeddedInfo(sf)
				prefix += p
				continue
			}
			if !softDeletes(sf, "", nil) {
				break
			}
			if ci, err := ResolveColumn(sf); err == nil && !ci.Skip {
				cols = append(cols, prefix+ci.Name)
			}
		}
	}
	return cols
}

// softDeletes reports whether the column col, of field sf, marks deleted rows, in a model
// whose hidden soft-delete columns are given: by the soft_delete option, on or off, else by
// the field's type or the one it hides.
func softDeletes(sf reflect.StructField, col string, hidden []string) bool {
	opts := schemaOptions(sf)
	if opts.has(OptSoftDelete) {
		return opts.on(OptSoftDelete)
	}
	return IsGormDeletedAt(sf.Type) || slices.ContainsFunc(hidden, func(c string) bool { return strings.EqualFold(c, col) })
}
