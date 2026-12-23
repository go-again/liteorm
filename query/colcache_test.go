package query

import (
	"fmt"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestColumnCacheBoundedByModels: the column cache holds one entry per model,
// however many table names and aliases the model is selected from, and each query
// is qualified by its own.
func TestColumnCacheBoundedByModels(t *testing.T) {
	type tenantEvent struct {
		ID   int64
		Kind string
	}
	sess := mockSession{d: sqlgen.SQLite}
	_ = Select[tenantEvent](sess)
	before := readColCache.Len()
	for i := range 200 {
		name := fmt.Sprintf("events_%d", i)
		for _, c := range []struct {
			b    *SelectBuilder[tenantEvent]
			from string
		}{
			{Select[tenantEvent](sess).From(name), `"` + name + `"`},
			{FromSubquery[tenantEvent](sess, name, Select[tenantEvent](sess)), `(SELECT "tenant_event"."id", "tenant_event"."kind" FROM "tenant_event") AS "` + name + `"`},
		} {
			want := fmt.Sprintf(`SELECT "%s"."id", "%s"."kind" FROM %s`, name, name, c.from)
			if q, _, err := c.b.buildSQL(); err != nil || q != want {
				t.Fatalf("built %s, %v\nwant %s", q, err, want)
			}
		}
	}
	if after := readColCache.Len(); after != before {
		t.Errorf("the cache grew from %d to %d entries over 200 names", before, after)
	}
}
