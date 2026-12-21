package scan

import "reflect"

// ReadColumnsOf is ReadColumns for a struct type known only at runtime: the
// columns of t that reads fill, in field order. It backs the reflection-based
// loaders (eager loads) that cannot name the target as a type parameter.
func ReadColumnsOf(t reflect.Type) []string {
	return planForType(t).columns(func(f *field) bool { return f.access.Read })
}
