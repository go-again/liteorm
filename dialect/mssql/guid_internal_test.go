package mssql

import (
	"database/sql"
	"reflect"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"
)

// TestGUIDs: the text of an id is the same in both orders of its bytes, and under guid
// conversion the driver's own types keep the bytes.
func TestGUIDs(t *testing.T) {
	const id = "00112233-4455-6677-8899-aabbccddeeff"
	inOrder := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	if got := (guids{inOrder: true}).text(inOrder); got != id {
		t.Errorf("text in order = %s, want %s", got, id)
	}
	if got := (guids{}).text(reversed(inOrder)); got != id {
		t.Errorf("text of the server's bytes = %s, want %s", got, id)
	}
	if (guids{}).readText("VARBINARY") != nil {
		t.Error("a VARBINARY is read as text")
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[mssqldriver.UniqueIdentifier](), reflect.TypeFor[mssqldriver.NullUniqueIdentifier]()} {
		if (guids{}).keepBytes(typ) || !(guids{inOrder: true}).keepBytes(typ) {
			t.Errorf("a %s keeps the bytes without guid conversion, or not with it", typ)
		}
	}
	if (guids{inOrder: true}).keepBytes(reflect.TypeFor[sql.NullString]()) {
		t.Error("a sql.NullString keeps the bytes")
	}
}
