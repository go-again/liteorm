package dialect_test

import (
	"testing"

	"liteorm.org/dialect"
)

// TestRowidKeyed: a sidecar is rowid-keyed for every integer primary-key type
// and for no other.
func TestRowidKeyed(t *testing.T) {
	for pk, want := range map[string]bool{
		"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
		"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
		"bool": false, "float64": false, "string": false, "[]byte": false, "time.Time": false, "": false, "Int64": false,
	} {
		if got := (dialect.SearchSpec{PKType: pk}).RowidKeyed(); got != want {
			t.Errorf("RowidKeyed with PK %q = %v, want %v", pk, got, want)
		}
	}
}
