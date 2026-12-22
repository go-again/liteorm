package orm_test

import (
	"fmt"
	"testing"

	"liteorm.org/orm"
)

// TestRelKindString: each kind prints its token; a value outside the set
// prints RelKind(n).
func TestRelKindString(t *testing.T) {
	for k, want := range map[orm.RelKind]string{
		orm.RelHasMany:    "has-many",
		orm.RelBelongsTo:  "belongs-to",
		orm.RelManyToMany: "many-to-many",
		orm.RelHasOne:     "has-one",
		orm.RelKind(7):    "RelKind(7)",
		orm.RelKind(-1):   "RelKind(-1)",
	} {
		if got := fmt.Sprint(k); got != want {
			t.Errorf("RelKind(%d) prints %q, want %q", int(k), got, want)
		}
	}
}
