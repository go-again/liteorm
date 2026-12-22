package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/orm"
)

type prefixedTable struct {
	ID   int64
	Name string
}

func (prefixedTable) TableName() string { return "sqlitedata" }

// TestTableNamedLikeCatalogAllBackends: a table whose name only starts like
// SQLite's own sqlite_ tables is introspected as any other.
func TestTableNamedLikeCatalogAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS sqlitedata")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS sqlitedata") })
			if err := orm.AutoMigrate[prefixedTable](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			tables, err := orm.IntrospectTables(ctx, b.db)
			if err != nil || !slices.Contains(tables, "sqlitedata") {
				t.Errorf("IntrospectTables = %v, %v; want sqlitedata among them", tables, err)
			}
			for _, name := range tables {
				if name == "sqlite_sequence" {
					t.Error("SQLite's own sqlite_sequence is listed")
				}
			}
		})
	}
}
