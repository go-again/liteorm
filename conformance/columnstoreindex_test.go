package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

type (
	// csxBare declares no index on csx_item.
	csxBare struct {
		ID int64
		A  int64
		B  int64
	}
	// csxKeyed declares a b-tree index over the columns of the columnstore index.
	csxKeyed struct {
		ID int64
		A  int64 `gorm:"index:csx_item_ab"`
		B  int64 `gorm:"index:csx_item_ab"`
	}
	// csxNamesake declares an index with the columnstore index's name.
	csxNamesake struct {
		ID int64
		A  int64 `gorm:"index:csx_item_store"`
		B  int64
	}
	// csxFact is a table stored as a clustered columnstore index, with a b-tree
	// index the model declares.
	csxFact struct {
		ID int64
		A  int64 `gorm:"index:csx_fact_a"`
		B  int64
	}
)

func (csxBare) TableName() string     { return "csx_item" }
func (csxKeyed) TableName() string    { return "csx_item" }
func (csxNamesake) TableName() string { return "csx_item" }
func (csxFact) TableName() string     { return "csx_fact" }

// sqlServerBackends are the live backends with SQL Server's index types.
func sqlServerBackends(t *testing.T) []liveDB {
	var out []liveDB
	for _, b := range liveBackends(t) {
		if b.db.Dialect().Features().Has(dialect.FeatUniqueNullsNotDistinct) {
			out = append(out, b)
		}
	}
	return out
}

// TestColumnstoreIndexIsListed: a nonclustered columnstore index, whose columns are
// no key columns, is an index of the table, listed with its columns. It never
// equals a model index, so one over the same columns is created beside it, and it
// is reported for review, even where its first column holds a foreign key; one with
// the model index's name is reported as changed and never replaced.
func TestColumnstoreIndexIsListed(t *testing.T) {
	ctx := context.Background()
	for _, b := range sqlServerBackends(t) {
		db := b.db
		setup := func(t *testing.T) {
			clean := func() { dropTables(t, db, "csx_item", "csx_parent") }
			clean()
			t.Cleanup(clean)
			execAll(t, db, "CREATE TABLE csx_parent (id BIGINT NOT NULL PRIMARY KEY)",
				// a references csx_parent, so the columnstore index leads with a foreign-key column.
				"CREATE TABLE csx_item (id BIGINT NOT NULL PRIMARY KEY, a BIGINT NOT NULL REFERENCES csx_parent (id), b BIGINT NOT NULL)",
				"CREATE NONCLUSTERED COLUMNSTORE INDEX csx_item_store ON csx_item (a, b)")
		}
		t.Run(string(b.id)+"/Listed", func(t *testing.T) {
			setup(t)
			store, ok := indexNames(t, db, "csx_item")["csx_item_store"]
			if !ok || !slices.Equal(store.Columns, []string{"a", "b"}) || store.Unique {
				t.Fatalf("csx_item_store = %+v, %v; want it listed over a, b", store, ok)
			}
			ch, err := orm.Diff[csxBare](ctx, db)
			if err != nil || !removedIndex(ch, "csx_item_store") || len(ch.ChangedIndexes) > 0 {
				t.Errorf("Diff = %+v, %v; want csx_item_store removed", ch, err)
			}
			if up, _, err := orm.GenerateMigration[csxBare](ctx, db); err != nil || !strings.Contains(up, "csx_item_store") {
				t.Errorf("GenerateMigration = %q, %v; want the columnstore index dropped, commented out", up, err)
			}
		})
		t.Run(string(b.id)+"/SameColumns", func(t *testing.T) {
			setup(t)
			ch, err := orm.Diff[csxKeyed](ctx, db)
			if err != nil || len(ch.AddedIndexes) != 1 || ch.AddedIndexes[0].Name != "csx_item_ab" || !removedIndex(ch, "csx_item_store") || len(ch.ChangedIndexes) > 0 {
				t.Fatalf("Diff = %+v, %v; want csx_item_ab added and csx_item_store removed", ch, err)
			}
			if err := orm.AutoMigrate[csxKeyed](ctx, db); err != nil {
				t.Fatal(err)
			}
			live := indexNames(t, db, "csx_item")
			if _, ok := live["csx_item_store"]; !ok || !slices.Equal(live["csx_item_ab"].Columns, []string{"a", "b"}) {
				t.Errorf("indexes after AutoMigrate = %+v; want csx_item_ab beside csx_item_store", live)
			}
			if ch, err := orm.Diff[csxKeyed](ctx, db); err != nil || len(ch.AddedIndexes) > 0 || len(ch.ChangedIndexes) > 0 || !removedIndex(ch, "csx_item_store") {
				t.Errorf("Diff after AutoMigrate = %+v, %v; want only csx_item_store removed", ch, err)
			}
		})
		t.Run(string(b.id)+"/SameName", func(t *testing.T) {
			setup(t)
			ch, err := orm.Diff[csxNamesake](ctx, db)
			if err != nil || len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "csx_item_store" || len(ch.AddedIndexes) > 0 {
				t.Fatalf("Diff = %+v, %v; want csx_item_store changed", ch, err)
			}
			before := indexKeyRows(t, db, "csx_item")
			if err := orm.AutoMigrate[csxNamesake](ctx, db, orm.WithReplaceChangedIndexes()); err == nil || !strings.Contains(err.Error(), "columnstore") {
				t.Errorf("replacing a columnstore index = %v, want an error naming its type", err)
			}
			if after := indexKeyRows(t, db, "csx_item"); !slices.EqualFunc(after, before, equalRows) {
				t.Errorf("the refused call changed the index: %v -> %v", before, after)
			}
		})
	}
}

// TestClusteredColumnstoreTable: a table stored as a clustered columnstore index
// migrates without error: the model's b-tree index is created beside it, and the
// columnstore index, listed over every column, is reported for review.
func TestClusteredColumnstoreTable(t *testing.T) {
	ctx := context.Background()
	for _, b := range sqlServerBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "csx_fact")
			t.Cleanup(func() { dropTables(t, db, "csx_fact") })
			execAll(t, db, "CREATE TABLE csx_fact (id BIGINT NOT NULL, a BIGINT NOT NULL, b BIGINT NOT NULL, INDEX csx_fact_store CLUSTERED COLUMNSTORE)")
			if err := orm.AutoMigrate[csxFact](ctx, db); err != nil {
				t.Fatal(err)
			}
			live := indexNames(t, db, "csx_fact")
			if !slices.Equal(live["csx_fact_store"].Columns, []string{"id", "a", "b"}) || !slices.Equal(live["csx_fact_a"].Columns, []string{"a"}) {
				t.Errorf("indexes = %+v; want csx_fact_store over every column and csx_fact_a", live)
			}
			ch, err := orm.Diff[csxFact](ctx, db)
			if err != nil || len(ch.AddedIndexes) > 0 || len(ch.ChangedIndexes) > 0 || !removedIndex(ch, "csx_fact_store") {
				t.Errorf("Diff = %+v, %v; want only csx_fact_store removed", ch, err)
			}
			if _, _, err := orm.GenerateMigration[csxFact](ctx, db); err != nil {
				t.Errorf("GenerateMigration: %v", err)
			}
		})
	}
}

// removedIndex reports whether ch lists the live index name as removed.
func removedIndex(ch orm.Changes, name string) bool {
	return slices.ContainsFunc(ch.RemovedIndexes, func(ix orm.IndexInfo) bool { return ix.Name == name })
}
