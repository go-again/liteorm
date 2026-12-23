package conformance_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// rixParent declares rix_code over other columns than the live index of that
// name, and a column the live table lacks.
type rixParent struct {
	ID     int64
	Code   string `gorm:"type:varchar(20);not null;uniqueIndex:rix_code"`
	Region string `gorm:"type:varchar(20);not null;uniqueIndex:rix_code"`
	Zone   string `gorm:"type:varchar(20);not null;uniqueIndex:rix_code"`
	Added  *int64
}

func (rixParent) TableName() string { return "rix_parent" }

// TestReplaceReferencedIndex: an index a foreign key of any table needs is not
// replaced. AutoMigrate refuses before it changes the table and names the index
// and the foreign key, and GenerateMigration comments the replacement out. An
// index the foreign key can do without is replaced.
func TestReplaceReferencedIndex(t *testing.T) {
	ctx := context.Background()
	const (
		byCode   = "CONSTRAINT rix_child_fk FOREIGN KEY (parent_code) REFERENCES rix_parent (code)"
		byRegion = "CONSTRAINT rix_child_fk FOREIGN KEY (parent_code, parent_region) REFERENCES rix_parent (code, region)"
		byID     = "CONSTRAINT rix_child_fk FOREIGN KEY (parent_id) REFERENCES rix_parent (id)"
	)
	for _, b := range liveBackends(t) {
		db, f := b.db, b.db.Dialect().Features()
		drop := func(t *testing.T) { dropTables(t, db, "rix_child", "rix_parent") }
		t.Cleanup(func() { drop(t) })
		for _, c := range []struct {
			name       string
			constraint string // a UNIQUE table constraint of the parent
			indexes    []string
			fk         string
			fkColumns  string // how a database that keeps no foreign-key names shows fk
			refused    bool
		}{
			{"UniqueIndex", "", []string{"CREATE UNIQUE INDEX rix_code ON rix_parent (code)"}, byCode, "(parent_code)", true},
			{"UniqueConstraint", ", CONSTRAINT rix_code UNIQUE (code)", nil, byCode, "(parent_code)", true},
			{"CompositeIndex", "", []string{"CREATE UNIQUE INDEX rix_code ON rix_parent (code, region)"}, byRegion, "(parent_code, parent_region)", true},
			// A foreign key is bound to the first index that fits when it is created.
			{"AnotherUniqueIndex", "", []string{"CREATE UNIQUE INDEX rix_kept ON rix_parent (code)", "CREATE UNIQUE INDEX rix_code ON rix_parent (code)"}, byCode, "", false},
			{"PrimaryKey", "", []string{"CREATE UNIQUE INDEX rix_code ON rix_parent (code)"}, byID, "", false},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				if c.constraint != "" && !f.Has(dialect.FeatAlterUniqueConstraint) && !f.Has(dialect.FeatAlterTableIndexes) {
					t.Skip("the server can't drop a UNIQUE constraint in place")
				}
				drop(t)
				execAll(t, db, "CREATE TABLE rix_parent (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20) NOT NULL, region VARCHAR(20) NOT NULL, zone VARCHAR(20) NOT NULL"+c.constraint+")")
				execAll(t, db, c.indexes...)
				execAll(t, db,
					"CREATE TABLE rix_child (id BIGINT NOT NULL PRIMARY KEY, parent_id BIGINT, parent_code VARCHAR(20), parent_region VARCHAR(20), "+c.fk+")",
					"INSERT INTO rix_parent (id, code, region, zone) VALUES (1, 'a', 'r', 'z')")
				before := indexNames(t, db, "rix_parent")

				up, down, err := orm.GenerateMigration[rixParent](ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				replaces := slices.ContainsFunc(strings.Split(up+"\n"+down, "\n"), func(line string) bool {
					return strings.Contains(line, "rix_code") && !strings.HasPrefix(line, "--")
				})
				if replaces == c.refused {
					t.Errorf("the migration replaces rix_code = %v, want %v\nup:\n%s\ndown:\n%s", replaces, !c.refused, up, down)
				}
				err = orm.AutoMigrate[rixParent](ctx, db, orm.WithReplaceChangedIndexes())
				after := indexNames(t, db, "rix_parent")
				if !c.refused {
					if err != nil || !slices.Equal(after["rix_code"].Columns, []string{"code", "region", "zone"}) {
						t.Errorf("AutoMigrate = %v, indexes %+v; want rix_code replaced", err, after)
					}
				} else {
					fk := "rix_child_fk"
					if err != nil && !strings.Contains(err.Error(), fk) {
						fk = c.fkColumns
					}
					for what, text := range map[string]string{"AutoMigrate's error": errText(err), "the migration": up} {
						for _, part := range []string{"cannot replace", "rix_code", "foreign key", fk, "rix_child"} {
							if !strings.Contains(text, part) {
								t.Errorf("%s does not mention %q:\n%s", what, part, text)
							}
						}
					}
					if !reflect.DeepEqual(after, before) {
						t.Errorf("the refused call changed the indexes: %+v -> %+v", before, after)
					}
					if cols, err := orm.IntrospectColumns(ctx, db, "rix_parent"); err != nil || len(cols) != 4 {
						t.Errorf("the refused call changed the columns: %+v, %v", cols, err)
					}
					runMigrationSQL(t, db, up) // what is left to run runs
					reported := 0
					if err := orm.AutoMigrate[rixParent](ctx, db, orm.WithChangedIndexReport(func(orm.IndexChange) { reported++ })); err != nil || reported != 1 {
						t.Errorf("AutoMigrate without replacing = %v, %d reports; want the index left and reported", err, reported)
					}
				}
				if _, err := db.ExecContext(ctx, "INSERT INTO rix_child (id, parent_id, parent_code, parent_region) VALUES (1, 1, 'a', 'r')"); err != nil {
					t.Errorf("the foreign key accepts no child: %v", err)
				}
				if _, err := db.ExecContext(ctx, "DELETE FROM rix_parent WHERE id = 1"); !liteorm.IsForeignKeyViolation(err) {
					t.Errorf("deleting a referenced parent = %v, want a foreign-key violation", err)
				}
			})
		}
	}
}
