package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// The models declare fki_ix over two columns, led by the foreign key's column or
// not.
type (
	fkiChildLed struct {
		ID         int64
		ParentCode string `gorm:"type:varchar(20);index:fki_ix"`
		Region     string `gorm:"type:varchar(20);index:fki_ix"`
	}
	fkiChildNotLed struct {
		ID         int64
		Region     string `gorm:"type:varchar(20);index:fki_ix"`
		ParentCode string `gorm:"type:varchar(20);index:fki_ix"`
	}
	fkiParentLed struct {
		ID     int64
		Code   string `gorm:"type:varchar(20);index:fki_ix"`
		Region string `gorm:"type:varchar(20);index:fki_ix"`
	}
	fkiParentUnique struct {
		ID     int64
		Code   string `gorm:"type:varchar(20);not null;uniqueIndex:fki_ix"`
		Region string `gorm:"type:varchar(20)"`
	}
)

func (fkiChildLed) TableName() string     { return "fki_child" }
func (fkiChildNotLed) TableName() string  { return "fki_child" }
func (fkiParentLed) TableName() string    { return "fki_parent" }
func (fkiParentUnique) TableName() string { return "fki_parent" }

// fkiCase is a live schema with an index fki_ix, and whether replacing that index
// with the model's is refused.
type fkiCase struct {
	name    string
	refused bool
	oneWay  bool   // the server may refuse the live index back, so down is not run
	needs   string // what a refusal says of the foreign key
	columns []string
	migrate func(context.Context, liteorm.Session, ...orm.MigrateOption) error
	script  func(context.Context, liteorm.Session) (string, string, error)
}

// run checks the replacement of fki_ix on table:
// AutoMigrate and the generated migration both make it, up and down, or both
// refuse it and leave the index alone.
func (c fkiCase) run(t *testing.T, db *liteorm.DB, table string) {
	t.Helper()
	ctx := context.Background()
	before := indexKeyRows(t, db, table)
	up, down, err := c.script(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	replaces := slices.ContainsFunc(strings.Split(up+"\n"+down, "\n"), func(line string) bool {
		return strings.Contains(line, "fki_ix") && !strings.HasPrefix(line, "--")
	})
	if replaces == c.refused {
		t.Fatalf("the migration replaces fki_ix = %v, want %v\nup:\n%s\ndown:\n%s", replaces, !c.refused, up, down)
	}
	runMigrationSQL(t, db, up)
	if !c.refused {
		if got := indexNames(t, db, table)["fki_ix"].Columns; !slices.Equal(got, c.columns) {
			t.Errorf("after up, fki_ix is over %v, want %v", got, c.columns)
		}
	}
	if c.oneWay {
		return
	}
	runMigrationSQL(t, db, down)
	if after := indexKeyRows(t, db, table); !slices.EqualFunc(after, before, equalRows) {
		t.Errorf("after up and down the indexes are %v, want %v", after, before)
	}

	err = c.migrate(ctx, db, orm.WithReplaceChangedIndexes())
	if !c.refused {
		if got := indexNames(t, db, table)["fki_ix"].Columns; err != nil || !slices.Equal(got, c.columns) {
			t.Errorf("AutoMigrate = %v, fki_ix is over %v; want %v", err, got, c.columns)
		}
		return
	}
	for what, text := range map[string]string{"AutoMigrate's error": errText(err), "the migration": up} {
		for _, part := range []string{"cannot replace index fki_ix", c.needs} {
			if !strings.Contains(text, part) {
				t.Errorf("%s does not mention %q:\n%s", what, part, text)
			}
		}
	}
	if after := indexKeyRows(t, db, table); !slices.EqualFunc(after, before, equalRows) {
		t.Errorf("the refused call changed the indexes: %v -> %v", before, after)
	}
}

// TestReplaceIndexOfOwnForeignKey: where a foreign key needs an index on its own
// columns, the last index led by them is replaced only by another such index.
// Elsewhere the foreign key doesn't matter.
func TestReplaceIndexOfOwnForeignKey(t *testing.T) {
	const own = "needed by its table's own foreign key fki_child_fk"
	for _, b := range liveBackends(t) {
		db := b.db
		needsIndex := db.Dialect().Features().Has(dialect.FeatAlterTableIndexes)
		t.Cleanup(func() { dropTables(t, db, "fki_child", "fki_parent") })
		for _, c := range []struct {
			fkiCase
			indexes []string
		}{
			{fkiCase{"NotLed", needsIndex, false, own, []string{"region", "parent_code"}, orm.AutoMigrate[fkiChildNotLed], orm.GenerateMigration[fkiChildNotLed]},
				[]string{"CREATE INDEX fki_ix ON fki_child (parent_code)"}},
			{fkiCase{"Led", false, false, "", []string{"parent_code", "region"}, orm.AutoMigrate[fkiChildLed], orm.GenerateMigration[fkiChildLed]},
				[]string{"CREATE INDEX fki_ix ON fki_child (parent_code)"}},
			{fkiCase{"AnotherIndex", false, false, "", []string{"region", "parent_code"}, orm.AutoMigrate[fkiChildNotLed], orm.GenerateMigration[fkiChildNotLed]},
				[]string{"CREATE INDEX fki_kept ON fki_child (parent_code, id)", "CREATE INDEX fki_ix ON fki_child (parent_code)"}},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				dropTables(t, db, "fki_child", "fki_parent")
				execAll(t, db, "CREATE TABLE fki_parent (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20) NOT NULL UNIQUE)",
					"CREATE TABLE fki_child (id BIGINT NOT NULL PRIMARY KEY, parent_code VARCHAR(20), region VARCHAR(20), CONSTRAINT fki_child_fk FOREIGN KEY (parent_code) REFERENCES fki_parent (code))")
				execAll(t, db, c.indexes...)
				c.run(t, db, "fki_child")
			})
		}
	}
}

// TestReplaceReferencedPlainIndex: where a foreign key may reference columns
// without a unique index, the last index led by them is replaced only by a unique
// index over exactly them, which a server that restricts such foreign keys (MySQL's
// restrict_fk_on_non_standard_key) takes too, though not the way back.
func TestReplaceReferencedPlainIndex(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatAlterTableIndexes) {
			continue // the server takes no such foreign key
		}
		t.Cleanup(func() { dropTables(t, db, "fki_child", "fki_parent") })
		for _, c := range []fkiCase{
			{"Led", true, false, "referenced by foreign key fki_child_fk of table fki_child", nil, orm.AutoMigrate[fkiParentLed], orm.GenerateMigration[fkiParentLed]},
			{"Unique", false, true, "", []string{"code"}, orm.AutoMigrate[fkiParentUnique], orm.GenerateMigration[fkiParentUnique]},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				dropTables(t, db, "fki_child", "fki_parent")
				if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
					var name, value string
					row := p.QueryRowContext(ctx, "SHOW VARIABLES LIKE 'restrict_fk_on_non_standard_key'")
					if row.Scan(&name, &value) == nil { // a server that has the setting refuses such a key by default
						execAll(t, p, "SET SESSION restrict_fk_on_non_standard_key = OFF")
						defer execAll(t, p, "SET SESSION restrict_fk_on_non_standard_key = "+value)
					}
					execAll(t, p, "CREATE TABLE fki_parent (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20) NOT NULL, region VARCHAR(20), KEY fki_ix (code))",
						"CREATE TABLE fki_child (id BIGINT NOT NULL PRIMARY KEY, parent_code VARCHAR(20), CONSTRAINT fki_child_fk FOREIGN KEY (parent_code) REFERENCES fki_parent (code))")
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				c.run(t, db, "fki_parent")
			})
		}
	}
}

// TestReplaceReferencedDescendingIndex: a unique index with a descending column
// serves a foreign key as well as the model's ascending one, which takes over where
// the foreign key is bound to no index in particular.
func TestReplaceReferencedDescendingIndex(t *testing.T) {
	for _, b := range liveBackends(t) {
		db, has := b.db, b.db.Dialect().Features().Has
		if !has(dialect.FeatDescendingIndex) {
			continue
		}
		bound := has(dialect.FeatAlterUniqueConstraint)
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "fki_child", "fki_parent")
			t.Cleanup(func() { dropTables(t, db, "fki_child", "fki_parent") })
			execAll(t, db, "CREATE TABLE fki_parent (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20) NOT NULL, region VARCHAR(20))",
				"CREATE UNIQUE INDEX fki_ix ON fki_parent (code DESC)",
				"CREATE TABLE fki_child (id BIGINT NOT NULL PRIMARY KEY, parent_code VARCHAR(20), CONSTRAINT fki_child_fk FOREIGN KEY (parent_code) REFERENCES fki_parent (code))")
			fkiCase{"", bound, false, "referenced by foreign key", []string{"code"}, orm.AutoMigrate[fkiParentUnique], orm.GenerateMigration[fkiParentUnique]}.run(t, db, "fki_parent")
			execAll(t, db, "INSERT INTO fki_parent (id, code) VALUES (1, 'a')", "INSERT INTO fki_child (id, parent_code) VALUES (1, 'a')")
		})
	}
}
