package orm

import (
	"reflect"
	"testing"
)

// TestLostDeletes: which live constraints a server with that fault can fail to act on.
func TestLostDeletes(t *testing.T) {
	const cascade, null, none = ForeignKeyCascade, ForeignKeySetNull, ForeignKeyNoAction
	fk := func(name, ref string, a ForeignKeyAction) ForeignKey {
		return ForeignKey{Name: name, FromColumn: name + "_id", RefTable: ref, RefColumn: "id", OnDelete: a}
	}
	third := []ForeignKey{fk("post", "posts", cascade)}
	lost := []lostDelete{{table: "posts", refTable: "users", referredBy: []string{"comments"}}}
	for _, c := range []struct {
		name string
		live map[string][]ForeignKey
		want []lostDelete
	}{
		{"cascade and set null", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", null)}, "comments": third}, lost},
		{"the other order", map[string][]ForeignKey{"posts": {fk("a", "users", null), fk("b", "users", cascade)}, "comments": third}, lost},
		{"two cascades", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", cascade)}, "comments": {fk("post", "Posts", null)}}, lost},
		{"two set null", map[string][]ForeignKey{"posts": {fk("a", "users", null), fk("b", "users", null)}, "comments": third}, nil},
		{"one without an action", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", none)}, "comments": third}, nil},
		{"to two tables", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "teams", cascade)}, "comments": third}, nil},
		{"one key of two columns", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("a", "users", cascade)}, "comments": third}, nil},
		{"no third table", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", null)}}, nil},
		{"a third table without an action", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", null)}, "comments": {fk("post", "posts", none)}}, nil},
		{"only itself", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", null), fk("p", "posts", cascade)}}, nil},
		{"a circle", map[string][]ForeignKey{"posts": {fk("a", "users", cascade), fk("b", "users", null)}, "users": {fk("top", "posts", null)}}, nil},
		{"two to itself", map[string][]ForeignKey{"posts": {fk("a", "posts", cascade), fk("b", "posts", null)}, "comments": third}, nil},
	} {
		if got := lostDeletes(c.live); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
