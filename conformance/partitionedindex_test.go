package conformance_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// ptiItem declares the partitioned index by its key, ptiWider over one column more.
type (
	ptiItem struct {
		ID     int64
		Region int64
		Code   int64 `gorm:"index:pti_code"`
		Extra  int64
	}
	ptiWider struct {
		ID     int64
		Region int64
		Code   int64 `gorm:"index:pti_code"`
		Extra  int64 `gorm:"index:pti_code"`
	}
)

func (ptiItem) TableName() string  { return "pti_item" }
func (ptiWider) TableName() string { return "pti_item" }

// TestPartitionedIndexKey: the column a SQL Server index is partitioned by is no key
// column unless the index names it as one, so the index equals the model's; replacing
// a partitioned index is refused.
func TestPartitionedIndexKey(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "pti.db"), log.options()...) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatUniqueNullsNotDistinct) {
			continue // SQL Server's partition schemes
		}
		clean := func() {
			dropTables(t, db, "pti_item")
			execAll(t, db, "IF EXISTS (SELECT 1 FROM sys.partition_schemes WHERE name = 'pti_scheme') DROP PARTITION SCHEME pti_scheme",
				"IF EXISTS (SELECT 1 FROM sys.partition_functions WHERE name = 'pti_function') DROP PARTITION FUNCTION pti_function")
		}
		for _, c := range []struct {
			name, live string
			columns    []string
			settled    bool
		}{
			{"PartitionedByAnother", "CREATE INDEX pti_code ON pti_item (code) ON pti_scheme (region)", []string{"code"}, true},
			{"Clustered", "CREATE CLUSTERED INDEX pti_code ON pti_item (code) ON pti_scheme (region)", []string{"code"}, true},
			{"Included", "CREATE INDEX pti_code ON pti_item (code) INCLUDE (region) ON pti_scheme (region)", []string{"code"}, true},
			{"PartitionedByKey", "CREATE INDEX pti_code ON pti_item (code, region) ON pti_scheme (region)", []string{"code", "region"}, false},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				clean()
				t.Cleanup(clean)
				execAll(t, db, "CREATE PARTITION FUNCTION pti_function (BIGINT) AS RANGE LEFT FOR VALUES (10, 20)",
					"CREATE PARTITION SCHEME pti_scheme AS PARTITION pti_function ALL TO ([PRIMARY])",
					"CREATE TABLE pti_item (id BIGINT NOT NULL PRIMARY KEY NONCLUSTERED, region BIGINT NOT NULL, code BIGINT NOT NULL, extra BIGINT NOT NULL)",
					c.live)
				if got := indexNames(t, db, "pti_item")["pti_code"].Columns; !slices.Equal(got, c.columns) {
					t.Errorf("pti_code is read over %v, want %v", got, c.columns)
				}
				if c.settled {
					wantSettled[ptiItem](t, db, &log)
				}
				before := indexKeyRows(t, db, "pti_item")
				if err := orm.AutoMigrate[ptiWider](ctx, db, orm.WithReplaceChangedIndexes()); err == nil || !strings.Contains(err.Error(), "partition scheme") {
					t.Errorf("replacing a partitioned index = %v, want an error naming the partition scheme", err)
				}
				if after := indexKeyRows(t, db, "pti_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("the refused call changed the index: %v -> %v", before, after)
				}
			})
		}
	}
}

// ptiDoc declares the name an XML index of the table has.
type ptiDoc struct {
	ID   int64
	Body string `gorm:"type:xml"`
	Code int64  `gorm:"index:pti_body"`
}

func (ptiDoc) TableName() string { return "pti_doc" }

// TestXMLIndexIsListed: an index whose columns have no key position, such as an XML
// index, is still an index of the table, so nothing is created under its name.
func TestXMLIndexIsListed(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatUniqueNullsNotDistinct) {
			continue // SQL Server's XML indexes
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "pti_doc")
			t.Cleanup(func() { dropTables(t, db, "pti_doc") })
			execAll(t, db, "CREATE TABLE pti_doc (id BIGINT NOT NULL PRIMARY KEY, body XML, code BIGINT NOT NULL)", "CREATE PRIMARY XML INDEX pti_body ON pti_doc (body)")
			ch, err := orm.Diff[ptiDoc](ctx, db)
			if err != nil || len(ch.ChangedIndexes) != 1 || ch.ChangedIndexes[0].Live.Name != "pti_body" || len(ch.AddedIndexes) > 0 {
				t.Errorf("Diff = %+v, %v; want pti_body changed", ch, err)
			}
		})
	}
}
