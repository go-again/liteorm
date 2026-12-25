package orm

import (
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// TestJoinedSessionSettings: the session of a view with Preload has every yes-or-no
// setting that a handle has, with its value, since the query front-end looks for them on
// the session it is given.
func TestJoinedSessionSettings(t *testing.T) {
	for _, on := range []bool{false, true} {
		db := liteorm.New(nil, sqlgen.SQLite, liteorm.WithStrictScan(on), liteorm.WithNullAsZero(on), liteorm.WithOptionalRowLocks(on))
		inner, outer := reflect.ValueOf(db), reflect.ValueOf(joinedSession{Session: db})
		found := 0
		for m := range inner.Type().Methods() {
			is, ok := reflect.TypeAssert[func() bool](inner.MethodByName(m.Name))
			if !ok || m.Name == "LogArgs" { // what logs a statement is the handle itself
				continue
			}
			found++
			own := outer.MethodByName(m.Name)
			if !own.IsValid() {
				t.Errorf("the session doesn't pass on %s", m.Name)
			} else if got := own.Interface().(func() bool)(); got != is() || got != on {
				t.Errorf("%s is %v, want %v", m.Name, got, on)
			}
		}
		if found < 3 {
			t.Errorf("found %d settings", found)
		}
	}
}
