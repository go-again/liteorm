package scan

import "reflect"

// ReadColumnsOf returns the columns of the struct type t that reads fill, in field order:
// the SELECT and RETURNING list for reading whole rows of it. A field that is not readable
// (orm writeonly, gorm ->:false) is left out.
func ReadColumnsOf(t reflect.Type) []string {
	return planForType(t).columns(func(f *field) bool { return f.access.Read })
}
