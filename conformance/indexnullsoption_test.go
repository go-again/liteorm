package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
)

type nullsIndexed struct {
	ID    int64  `orm:"id,pk"`
	Due   *int64 `orm:"due,index:ix_ni_last:nullslast,index:ix_ni_first,index:ix_ni_pair:2:desc:nullsfirst"`
	Title string `orm:"title,notnull,size:50,index:ix_ni_pair:1"`
}

func (nullsIndexed) TableName() string { return "ni_rows" }

// TestIndexNulls: an index with nullslast or nullsfirst is the one that Postgres makes of a
// CREATE INDEX that places no NULLs, and has no form elsewhere.
func TestIndexNulls(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ni_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ni_rows") })
			err := orm.AutoMigrate[nullsIndexed](ctx, b.db)
			if b.db.Dialect().Name() != "postgres" {
				if err == nil || !strings.Contains(err.Error(), "nullsfirst or nullslast") {
					t.Errorf("AutoMigrate: %v", err)
				}
				if tables, err := orm.IntrospectTables(ctx, b.db); err != nil || strings.Contains(strings.Join(tables, " "), "ni_rows") {
					t.Errorf("the tables are %q, %v", tables, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[nullsIndexed](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff: %+v, %v", ch, err)
			}
			mustExec(t, b.db, "DROP INDEX ix_ni_last, ix_ni_first, ix_ni_pair", "CREATE INDEX ix_ni_last ON ni_rows (due)", "CREATE INDEX ix_ni_first ON ni_rows (due)", "CREATE INDEX ix_ni_pair ON ni_rows (title, due DESC)")
			ch, err := orm.Diff[nullsIndexed](ctx, b.db)
			if err != nil || len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Model.Name != "ix_ni_first" {
				t.Errorf("Diff with indexes that place no NULLs: %+v, %v", ch, err)
			}
		})
	}
}
