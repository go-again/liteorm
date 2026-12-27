package conformance_test

import (
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

type icItem struct {
	ID        int64
	Kind      string     `gorm:"size:20;index:ic_kind,where:kind = 'a' -- one"`
	Code      string     `gorm:"size:20;uniqueIndex:ic_code,where:code <> 'x' /* none */ -- two"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (icItem) TableName() string { return "ic_items" }

type icBare struct {
	ID        int64
	Kind      string     `orm:",size:20"`
	Code      string     `orm:",size:20"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (icBare) TableName() string { return "ic_items" }

// TestIndexPredicateWithComment: a comment in the predicate of an index is no part of it. It
// takes in nothing that stands behind it, and an index that has one in the catalog, or none,
// is the model's.
func TestIndexPredicateWithComment(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatPartialIndex) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			unchanged := func(when string) {
				t.Helper()
				if ch, err := orm.Diff[icItem](ctx, b.db); err != nil || !ch.Empty() {
					t.Errorf("Diff %s = %+v, %v; want no difference", when, ch, err)
				}
			}
			dropTables(t, b.db, "ic_items")
			t.Cleanup(func() { dropTables(t, b.db, "ic_items") })
			for range 2 {
				if err := orm.AutoMigrate[icItem](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				unchanged("after AutoMigrate")
			}
			execAll(t, b.db, "DROP TABLE ic_items")
			if err := orm.AutoMigrate[icBare](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			up, _, err := orm.GenerateMigration[icItem](ctx, b.db)
			if err != nil {
				t.Fatal(err)
			}
			execAll(t, b.db, up)
			unchanged("after the migration")
			execAll(t, b.db, "DROP INDEX ic_kind"+map[bool]string{true: " ON ic_items"}[b.id == "mssql"], "CREATE INDEX ic_kind ON ic_items (kind) WHERE /* old */ kind = 'a' -- old")
			unchanged("with a comment in the catalog")
		})
	}
}
