package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/dialect"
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

type longColumn struct {
	ID  int64
	Way string `orm:"the_way_from_the_warehouse_to_the_customer_as_the_carrier_planned_it"`
}

type longJoin struct {
	ID   int64
	Tags []longTag `orm:"m2m:join_of_long_join_and_long_tag_whose_name_has_more_than_sixty_three_bytes"`
}
type longTag struct{ ID int64 }

// TestNameTooLongForTheDatabase: Postgres cuts a longer name without an error, and then the
// next AutoMigrate doesn't find it. SQLite and SQL Server keep names of this length, and
// MySQL and MariaDB refuse them themselves.
func TestNameTooLongForTheDatabase(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
				t.Skip("the server refuses the name")
			}
			_, cuts := b.db.Dialect().(dialect.IdentifierLimiter)
			for table, model := range map[string]any{"long_column": longColumn{}, "long_join": longJoin{}} {
				drop := func() {
					dropTables(t, b.db, "join_of_long_join_and_long_tag_whose_name_has_more_than_sixty_three_bytes", table, "long_tag")
				}
				drop()
				t.Cleanup(drop)
				for range 2 {
					err := orm.AutoMigrateAll(ctx, b.db, []any{longTag{}, model})
					if cuts && (err == nil || !strings.Contains(err.Error(), "keeps 63")) {
						t.Errorf("%T: %v", model, err)
					}
					if !cuts && err != nil {
						t.Errorf("%T: %v", model, err)
					}
				}
				if cols, err := orm.IntrospectColumns(ctx, b.db, table); cuts && len(cols) > 0 {
					t.Errorf("%s was made: %v, %v", table, cols, err)
				}
			}
		})
	}
}

type noTableYet struct {
	ID   int64
	Name string
}

// TestGenerateMigrationWithoutTable: a model whose table doesn't exist has no script, which
// could only add columns to it, and one with a name that the database would cut none either.
func TestGenerateMigrationWithoutTable(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "no_table_yet", "long_column")
			t.Cleanup(func() { dropTables(t, b.db, "no_table_yet", "long_column") })
			if up, _, err := orm.GenerateMigration[noTableYet](ctx, b.db); err == nil || !strings.Contains(err.Error(), "no_table_yet") {
				t.Errorf("without a table: %v, script %q; want an error that names it", err, up)
			}
			if err := orm.AutoMigrate[noTableYet](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if up, _, err := orm.GenerateMigration[noTableYet](ctx, b.db); err != nil || up != "" {
				t.Errorf("with the table: %v, script %q; want none", err, up)
			}
			if _, cuts := b.db.Dialect().(dialect.IdentifierLimiter); !cuts {
				return
			}
			execAll(t, b.db, "CREATE TABLE long_column (id BIGINT PRIMARY KEY)")
			if up, _, err := orm.GenerateMigration[longColumn](ctx, b.db); err == nil {
				t.Errorf("a column name the database cuts: script %q, want an error", up)
			}
		})
	}
}
