package orm

import (
	"slices"
	"testing"
)

// TestDropOrderFoldsCase: dropOrder matches a foreign key's table names under the
// dialect's case rules. Where names fold (SQLite, SQL Server) Child's key to
// PARENT is a reference to parent, so child is dropped first; where they don't
// (Postgres, MySQL) Child and PARENT are other tables and the order stays.
func TestDropOrderFoldsCase(t *testing.T) {
	fks := map[string][]ForeignKey{"Child": {{FromColumn: "parent_id", RefTable: "PARENT", RefColumn: "id"}}}
	pending := []string{"parent", "child"}
	if got := dropOrder(pending, referencingTables(fks, true), true); !slices.Equal(got, []string{"child", "parent"}) {
		t.Errorf("folding: dropOrder = %v, want [child parent]", got)
	}
	if got := dropOrder(pending, referencingTables(fks, false), false); !slices.Equal(got, []string{"parent", "child"}) {
		t.Errorf("exact: dropOrder = %v, want [parent child]", got)
	}
}
