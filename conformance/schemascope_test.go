package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/gen"
	"liteorm.org/orm"
)

// ssItem maps a table whose name another schema also uses.
type ssItem struct {
	ID    int64  `orm:"id,pk,noauto"`
	Alpha string `orm:"alpha,size:32"`
	Note  string `orm:"note,size:32"`
}

func (ssItem) TableName() string { return "ss_items" }

// TestIntrospectionScope: reading a table's columns and indexes ignores a table
// of the same name in another schema (another database on MySQL), and columns
// come back in table order.
func TestIntrospectionScope(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // one schema
		}
		t.Run(string(b.id), func(t *testing.T) {
			reset := func() {
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS ss_items")
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS ss_other.ss_items")
				_, _ = b.db.ExecContext(ctx, "DROP SCHEMA IF EXISTS ss_other")
			}
			reset()
			t.Cleanup(reset)
			execAll(t, b.db, "CREATE SCHEMA ss_other",
				"CREATE TABLE ss_other.ss_items (id BIGINT NOT NULL PRIMARY KEY, alpha VARCHAR(32), note VARCHAR(32), extra INT)",
				"CREATE INDEX ss_other_note ON ss_other.ss_items (note)")

			if cols, err := orm.IntrospectColumns(ctx, b.db, "ss_items"); err != nil || len(cols) != 0 {
				t.Errorf("columns of a table only the other schema has = %v, %v; want none", cols, err)
			}
			if idx, err := orm.IntrospectIndexes(ctx, b.db, "ss_items"); err != nil || len(idx) != 0 {
				t.Errorf("indexes of a table only the other schema has = %v, %v; want none", idx, err)
			}

			execAll(t, b.db, "CREATE TABLE ss_items (zeta INT, id BIGINT NOT NULL PRIMARY KEY, alpha VARCHAR(32))")
			models, err := gen.FromDB(ctx, b.db, "ss_items")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range models[0].Fields {
				got = append(got, f.Column)
			}
			if want := []string{"zeta", "id", "alpha"}; !slices.Equal(got, want) {
				t.Errorf("FromDB columns = %v, want %v", got, want)
			}
			idx, err := orm.IntrospectIndexes(ctx, b.db, "ss_items")
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(idx, func(ix orm.IndexInfo) bool { return ix.Name == "ss_other_note" }) {
				t.Errorf("indexes = %v, want none of the other schema's", idx)
			}

			if err := orm.AutoMigrate[ssItem](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ssItem](b.db).Create(ctx, &ssItem{ID: 1, Alpha: "a", Note: "n"}); err != nil {
				t.Errorf("create after AutoMigrate added the missing column: %v", err)
			}
		})
	}
}
