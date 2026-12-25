// Package goclass classifies canonical Go type names, as dialect.Field.GoType
// carries them ("int64", "[]byte", "time.Time" …), into the storage classes
// that decide a column's SQL type. Every dialect's column-type table is indexed
// by Class, so the set of Go types each class covers is defined once.
package goclass

// Class is the storage class of a Go type.
type Class uint8

// The storage classes. Text is the zero value: a Go type outside every other
// class (string, a named type, a slice other than []byte …) is stored as text.
const (
	Text      Class = iota // any type not in another class
	Bool                   // bool
	NarrowInt              // int8, int16, int32, uint8, uint16: what 32 bits with a sign hold
	WideInt                // int, int64, uint, uint32, uint64
	Float                  // float32, float64
	Bytes                  // []byte
	Time                   // time.Time
	// Count is the number of classes, the length of a table indexed by Class.
	Count
)

// Of returns the storage class of the canonical Go type name goType.
func Of(goType string) Class {
	switch goType {
	case "bool":
		return Bool
	case "int8", "int16", "int32", "uint8", "uint16":
		return NarrowInt
	case "int", "int64", "uint", "uint32", "uint64":
		return WideInt
	case "float32", "float64":
		return Float
	case "[]byte":
		return Bytes
	case "time.Time":
		return Time
	default:
		return Text
	}
}

// Integer reports whether c is an integer class (bool excluded).
func (c Class) Integer() bool { return c == NarrowInt || c == WideInt }
