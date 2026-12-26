package orm

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"liteorm.org/internal/scan"
)

// optZeroValue is the key of a gorm tag that gives gorm.DeletedAt a time that marks a live
// row, in place of NULL.
const optZeroValue scan.OptKey = "zerovalue"

// elemType returns the type t points to through any number of pointers, or t itself.
func elemType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// gormClauses returns the name of a method by which a field of type t changes every delete,
// read, update or insert of its model under GORM, or "" for a type without one. A type that
// marks deleted rows has DeleteClauses or QueryClauses, whatever else it has.
func gormClauses(t reflect.Type) string {
	pt := reflect.PointerTo(elemType(t))
	is := func(m reflect.Method, ok bool) bool { return ok && isGormClauses(m.Type) }
	switch { // the names are constants, as in hookMethods
	case is(pt.MethodByName("DeleteClauses")):
		return "DeleteClauses"
	case is(pt.MethodByName("QueryClauses")):
		return "QueryClauses"
	case is(pt.MethodByName("UpdateClauses")):
		return "UpdateClauses"
	case is(pt.MethodByName("CreateClauses")):
		return "CreateClauses"
	}
	return ""
}

// isGormClauses reports whether m, a method with its receiver, has the form
// func(*schema.Field) []clause.Interface.
func isGormClauses(m reflect.Type) bool {
	return m.NumIn() == 2 && m.In(1).Kind() == reflect.Pointer && m.In(1).Elem().Name() == "Field" &&
		m.NumOut() == 1 && m.Out(0).Kind() == reflect.Slice && m.Out(0).Elem().Kind() == reflect.Interface
}

// resolveSoftDelete settles whether the column col, of field sf, is s's soft-delete column.
// The soft_delete option decides, on or off. Without one, a gorm.DeletedAt is, and so is a
// column in which a hidden field of that type is (see scan.HiddenSoftDeletes). A type that
// changes GORM's statements in another way is an error: as an ordinary column its rows
// would be deleted for good and the deleted ones read, or a newer row overwritten from a
// stale copy.
func resolveSoftDelete(s *Schema, sf reflect.StructField, col string, ci scan.ColumnInfo, m *fieldMeta) error {
	if !m.softDeleteSet {
		own := scan.IsGormDeletedAt(sf.Type)
		if method := gormClauses(sf.Type); method != "" && !own {
			instead := "a nullable time with soft_delete for a soft delete"
			if method == "UpdateClauses" || method == "CreateClauses" {
				instead = "an int64 for a version, with a condition on it in each update"
			}
			return fmt.Errorf("orm: model %s: field %s: gorm calls the %s method of %s to change the statements of the model, and orm does not: use %s, or soft_delete:false for an ordinary column", s.Type.Name(), sf.Name, method, sf.Type, instead)
		}
		m.softDelete = own || slices.ContainsFunc(s.hiddenSoftDeletes, func(c string) bool { return strings.EqualFold(c, col) })
	}
	if !m.softDelete {
		return nil
	}
	if m.zeroValue != "" && scan.IsGormDeletedAt(sf.Type) {
		return fmt.Errorf("orm: model %s: soft-delete field %s: zeroValue:%s marks live rows with that time, and orm finds them by NULL only", s.Type.Name(), sf.Name, m.zeroValue)
	}
	err := checkSoftDeleteField(s, sf, ci)
	if err != nil && !m.softDeleteSet && !scan.IsGormDeletedAt(sf.Type) {
		return fmt.Errorf("%w; its column is the soft-delete one because it hides a gorm.DeletedAt of an embedded struct: soft_delete:false makes it an ordinary column", err)
	}
	return err
}

// softDeleteTypes are the soft-delete field types that store the deletion time as it is.
var softDeleteTypes = []reflect.Type{
	reflect.TypeFor[sql.NullTime](),
	reflect.TypeFor[*time.Time](),
	reflect.TypeFor[sql.Null[time.Time]](),
}

// checkSoftDeleteField rejects a soft-delete field that is not a nullable time,
// or that names a codec. A live row is one whose soft-delete column is NULL and
// Delete binds the deletion time to it as is, so any other type either writes a
// non-NULL value on insert (every row would read as deleted) or can't hold the
// time.
func checkSoftDeleteField(s *Schema, sf reflect.StructField, ci scan.ColumnInfo) error {
	if !scan.HoldsTime(sf.Type) || !scan.HoldsNoTime(sf.Type) {
		return fmt.Errorf("orm: model %s: soft-delete field %s has type %s; it must be a nullable time: sql.NullTime, *time.Time, sql.Null[time.Time] or a type like them", s.Type.Name(), sf.Name, sf.Type)
	}
	if ci.Codec != "" {
		return fmt.Errorf("orm: model %s: soft-delete field %s cannot use codec %q (the column is written and filtered raw)", s.Type.Name(), sf.Name, ci.Codec)
	}
	return nil
}
