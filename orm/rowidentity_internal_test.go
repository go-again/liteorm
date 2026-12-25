package orm

import (
	"reflect"
	"testing"
)

type identityPair struct {
	A int64  `orm:"a,pk"`
	B string `orm:"b,pk"`
	N int
}

type identityHidden struct {
	ID int64 `orm:"id,pk,writeonly"`
}

type identityPointer struct {
	ID *int64 `orm:"id,pk"`
}

// TestRowIdentity: two rows are one when every column of their key is equal, and never
// when a read doesn't tell the key.
func TestRowIdentity(t *testing.T) {
	same := func(rows ...any) bool {
		t.Helper()
		s, err := SchemaOfType(reflect.TypeOf(rows[0]))
		if err != nil {
			t.Fatal(err)
		}
		identity := rowIdentity(s)
		if identity == nil {
			return false
		}
		a, b := identity(reflect.ValueOf(rows[0])), identity(reflect.ValueOf(rows[1]))
		return a != nil && a == b
	}
	if !same(identityPair{1, "x", 1}, identityPair{1, "x", 2}) {
		t.Error("rows with one key are two")
	}
	if same(identityPair{1, "x", 1}, identityPair{1, "y", 1}) || same(identityPair{1, "x", 1}, identityPair{2, "x", 1}) {
		t.Error("rows that differ in a column of the key are one")
	}
	if same(identityHidden{}, identityHidden{}) {
		t.Error("rows whose key isn't read are one")
	}
	if same(identityPointer{}, identityPointer{}) {
		t.Error("rows without a key are one")
	}
}
