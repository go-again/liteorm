package scan

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

type flagName bool

// TestNullIntoBool: NULL into a bool field or value is an error, as it is for
// every other type without a NULL; a *bool and a sql.NullBool hold it.
func TestNullIntoBool(t *testing.T) {
	null := func(col string) *valueRows { return &valueRows{cols: []string{col}, vals: [][]any{{nil}}} }
	refused := func(name string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "NULL") || !strings.Contains(err.Error(), "*bool") {
			t.Errorf("%s: %v; want an error naming NULL and *bool", name, err)
		}
	}

	type plain struct{ On bool }
	_, err := All[plain](null("on"), Mode{})
	refused("bool field", err)
	type named struct{ On flagName }
	_, err = All[named](null("on"), Mode{})
	refused("field of a named bool type", err)
	_, err = Scalars[bool](null("on"))
	refused("bool scalar", err)

	type nullable struct {
		Ptr  *bool
		Null sql.NullBool
	}
	on := true
	for _, col := range []string{"ptr", "null"} {
		got, err := All[nullable](null(col), Mode{})
		if err != nil || len(got) != 1 || got[0].Ptr != nil || got[0].Null.Valid {
			t.Errorf("%s: %+v, %v; want NULL kept", col, got, err)
		}
	}
	got := nullable{Ptr: &on}
	rows := null("ptr")
	rows.Next()
	if err := Into(rows, reflect.ValueOf(&got).Elem()); err != nil || got.Ptr != nil {
		t.Errorf("NULL into a set *bool = %v, %v; want nil", got.Ptr, err)
	}
	if ptrs, err := Scalars[*bool](null("on")); err != nil || len(ptrs) != 1 || ptrs[0] != nil {
		t.Errorf("Scalars[*bool] = %v, %v; want one nil", ptrs, err)
	}
}
