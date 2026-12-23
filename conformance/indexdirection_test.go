package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// idrBare is the table of idrItem without indexes.
type idrBare struct {
	ID    int64
	Grp   int64
	Score int64
	Code  string `gorm:"type:varchar(20);not null"`
}

func (idrBare) TableName() string { return "idr_item" }

type idrItem struct {
	ID    int64
	Grp   int64  `gorm:"index:idr_pair"`
	Score int64  `gorm:"index:idr_pair"`
	Code  string `gorm:"type:varchar(20);not null;uniqueIndex:idr_code"`
}

func (idrItem) TableName() string { return "idr_item" }

// TestDescendingIndexIsChanged: an ascending model index and a live one with a
// descending key column are two indexes: the live one is left and reported by
// default, and rebuilt ascending when asked, whatever its name.
func TestDescendingIndexIsChanged(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "idr.db"), log.options()...) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatDescendingIndex) {
			continue // the server builds every index ascending
		}
		t.Cleanup(func() { dropTables(t, db, "idr_item") })
		for _, c := range []struct {
			name, pair, code string // the live indexes
			changed          []string
		}{
			{"Ascending", "CREATE INDEX idr_pair ON idr_item (grp ASC, score ASC)", "CREATE UNIQUE INDEX idr_code ON idr_item (code)", nil},
			{"LastColumn", "CREATE INDEX idr_pair ON idr_item (grp, score DESC)", "CREATE UNIQUE INDEX idr_code ON idr_item (code)", []string{"idr_pair"}},
			{"EveryColumn", "CREATE INDEX idr_pair ON idr_item (grp DESC, score DESC)", "CREATE UNIQUE INDEX idr_code ON idr_item (code DESC)", []string{"idr_code", "idr_pair"}},
			{"OtherNames", "CREATE INDEX old_pair ON idr_item (grp DESC, score)", "CREATE UNIQUE INDEX old_code ON idr_item (code DESC)", []string{"old_code", "old_pair"}},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				dropTables(t, db, "idr_item")
				if err := orm.AutoMigrate[idrBare](ctx, db); err != nil {
					t.Fatal(err)
				}
				execAll(t, db, c.pair, c.code)
				ch, err := orm.Diff[idrItem](ctx, db)
				if err != nil || len(ch.AddedIndexes) > 0 || len(ch.RemovedIndexes) > 0 {
					t.Errorf("Diff = %+v, %v; want changed indexes only", ch, err)
				}
				var diffed, reported []string
				for _, ic := range ch.ChangedIndexes {
					diffed = append(diffed, ic.Live.Name)
					if !strings.HasPrefix(ic.Difference, "direction: live (") || !strings.Contains(ic.Difference, " DESC") {
						t.Errorf("difference of %s = %q, want its direction", ic.Live.Name, ic.Difference)
					}
				}
				if err := orm.AutoMigrate[idrItem](ctx, db, orm.WithChangedIndexReport(func(ic orm.IndexChange) { reported = append(reported, ic.Live.Name) })); err != nil {
					t.Fatal(err)
				}
				slices.Sort(diffed)
				slices.Sort(reported)
				if !slices.Equal(diffed, c.changed) || !slices.Equal(reported, c.changed) {
					t.Errorf("Diff reports %q and AutoMigrate %q, want %q", diffed, reported, c.changed)
				}
				if err := orm.AutoMigrate[idrItem](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
					t.Fatal(err)
				}
				for _, r := range indexKeyRows(t, db, "idr_item") {
					if r["descending"] != "0" || !strings.HasPrefix(r["name"], "idr_") {
						t.Errorf("after replacing, key column %v; want the model's index, ascending", r)
					}
				}
				wantSettled[idrItem](t, db, &log)
			})
		}
	}
}

// iddOrm and iddGorm declare the same descending columns over the table of iddBare.
type (
	iddBare struct {
		ID        int64
		Grp       int64
		Due       *int64
		Code      string       `gorm:"type:varchar(20);not null"`
		DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	}
	iddOrm struct {
		ID        int64
		Grp       int64        `orm:"grp,index:idd_pair:1"`
		Due       *int64       `orm:"due,index:idd_pair:2:desc,index::desc"`
		Code      string       `orm:"code,type:varchar(20),notnull,uniqueindex:idd_code:desc"`
		DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	}
	iddGorm struct {
		ID        int64
		Grp       int64        `gorm:"index:idd_pair,priority:1"`
		Due       *int64       `gorm:"index:idd_pair,priority:2,sort:desc;index:,sort:desc"`
		Code      string       `gorm:"type:varchar(20);not null;uniqueIndex:idd_code,sort:desc"`
		DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	}
)

func (iddBare) TableName() string { return "idd_item" }
func (iddOrm) TableName() string  { return "idd_item" }
func (iddGorm) TableName() string { return "idd_item" }

// iddCase is one of the two spellings of the model.
type iddCase struct {
	name    string
	migrate func(context.Context, liteorm.Session, ...orm.MigrateOption) error
	diff    func(context.Context, liteorm.Session) (orm.Changes, error)
	script  func(context.Context, liteorm.Session) (string, string, error)
	settled func(*testing.T, *liteorm.DB, *statementLog)
}

// TestDeclaredDescendingIndex: a column the model declares descending is built so
// with the table, on an existing table, by a generated migration and in place of an
// ascending index, and is what the live index is compared with. A server that would
// build it ascending refuses the model before any change.
func TestDeclaredDescendingIndex(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	want := map[string]bool{"idd_pair.grp": false, "idd_pair.due": true, "ix_idd_item_due.due": true, "idd_code.code": true, "ix_idd_item_deleted_at.deleted_at": false}
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "idd.db"), log.options()...) {
		db := b.db
		t.Cleanup(func() { dropTables(t, db, "idd_item") })
		// check compares the direction of every index column of the table.
		check := func(t *testing.T) {
			t.Helper()
			got := map[string]bool{}
			ixs := indexNames(t, db, "idd_item")
			for _, r := range indexKeyRows(t, db, "idd_item") {
				pos := 0
				for _, c := range ixs[r["name"]].Columns {
					if _, seen := got[r["name"]+"."+c]; !seen {
						break
					}
					pos++
				}
				got[r["name"]+"."+ixs[r["name"]].Columns[pos]] = r["descending"] == "1"
			}
			if !maps.Equal(got, want) {
				t.Errorf("descending columns = %v, want %v", got, want)
			}
		}
		for _, c := range []iddCase{
			{"Orm", orm.AutoMigrate[iddOrm], orm.Diff[iddOrm], orm.GenerateMigration[iddOrm], wantSettled[iddOrm]},
			{"Gorm", orm.AutoMigrate[iddGorm], orm.Diff[iddGorm], orm.GenerateMigration[iddGorm], wantSettled[iddGorm]},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				dropTables(t, db, "idd_item")
				if !db.Dialect().Features().Has(dialect.FeatDescendingIndex) {
					err := c.migrate(ctx, db)
					if !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), "descending column") {
						t.Errorf("AutoMigrate = %v, want ErrUnsupported naming the descending column", err)
					}
					assertTables(t, db, map[string]bool{"idd_item": false})
					if _, err := c.diff(ctx, db); !errors.Is(err, liteorm.ErrUnsupported) {
						t.Errorf("Diff = %v, want ErrUnsupported", err)
					}
					return
				}
				if err := c.migrate(ctx, db); err != nil { // with the table
					t.Fatal(err)
				}
				check(t)
				c.settled(t, db, &log)

				dropTables(t, db, "idd_item")
				if err := orm.AutoMigrate[iddBare](ctx, db); err != nil {
					t.Fatal(err)
				}
				before := indexKeyRows(t, db, "idd_item")
				up, down, err := c.script(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				runMigrationSQL(t, db, up)
				check(t)
				runMigrationSQL(t, db, down)
				if after := indexKeyRows(t, db, "idd_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("after down the indexes are %v, want %v", after, before)
				}
				if err := c.migrate(ctx, db); err != nil { // on an existing table
					t.Fatal(err)
				}
				check(t)
				c.settled(t, db, &log)

				d := db.Dialect() // an ascending index in the place of a descending one
				drop := "DROP INDEX idd_pair"
				if d.Features().Has(dialect.FeatDropIndexOnTable) {
					drop += " ON idd_item"
				}
				execAll(t, db, drop, "CREATE INDEX idd_pair ON idd_item (grp, due)")
				ch, err := c.diff(ctx, db)
				if err != nil || len(ch.ChangedIndexes) != 1 || !strings.Contains(ch.ChangedIndexes[0].Difference, "direction") || !strings.Contains(ch.ChangedIndexes[0].Difference, "due DESC") {
					t.Errorf("Diff = %+v, %v; want the direction of idd_pair", ch, err)
				}
				if err := c.migrate(ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
					t.Fatal(err)
				}
				check(t)
				c.settled(t, db, &log)
			})
		}
	}
}

// irpItem declares irp_pair over other columns than the live indexes below, and a
// column the live table lacks.
type irpItem struct {
	ID    int64
	Name  string `gorm:"type:varchar(50);index:irp_pair"`
	Score int64  `gorm:"index:irp_pair"`
	Added *int64
}

func (irpItem) TableName() string { return "irp_item" }

// TestReplaceUnrestorableIndex: an index with a property no down migration can
// restore is not replaced. AutoMigrate refuses before it changes the table, and
// GenerateMigration comments the replacement out; both name the index and the
// property.
func TestReplaceUnrestorableIndex(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db, has := b.db, b.db.Dialect().Features().Has
		t.Cleanup(func() { dropTables(t, db, "irp_item") })
		postgres, sqlServer := has(dialect.FeatNullsSortHigh), has(dialect.FeatUniqueNullsNotDistinct)
		for _, c := range []struct {
			name     string
			runs     bool
			live     string
			property string
		}{
			{"AccessMethod", postgres, "CREATE INDEX irp_pair ON irp_item USING hash (name)", "hash access method"},
			{"ExclusionConstraint", postgres, "ALTER TABLE irp_item ADD CONSTRAINT irp_pair EXCLUDE USING btree (name WITH =)", "exclusion constraint"},
			{"ReplicaIdentity", postgres, "CREATE UNIQUE INDEX irp_pair ON irp_item (score); ALTER TABLE irp_item REPLICA IDENTITY USING INDEX irp_pair", "REPLICA IDENTITY setting"},
			{"Clustering", postgres, "CREATE INDEX irp_pair ON irp_item (score); ALTER TABLE irp_item CLUSTER ON irp_pair", "CLUSTER setting"},
			{"FullText", has(dialect.FeatAlterTableIndexes), "CREATE FULLTEXT INDEX irp_pair ON irp_item (name)", "FULLTEXT index type"},
			{"IgnoreDuplicates", sqlServer, "CREATE UNIQUE INDEX irp_pair ON irp_item (score) WITH (IGNORE_DUP_KEY = ON)", "IGNORE_DUP_KEY option"},
			{"Storage", sqlServer, "CREATE INDEX irp_pair ON irp_item (score) WITH (FILLFACTOR = 70, DATA_COMPRESSION = PAGE)", "fill factor, data compression"},
			{"CommentInPredicate", has(dialect.FeatRegexp), "CREATE INDEX irp_pair ON irp_item (score) WHERE score > 0 /* live */", "predicate"},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				if !c.runs {
					t.Skip("the server has no such index")
				}
				dropTables(t, db, "irp_item")
				execAll(t, db, "CREATE TABLE irp_item (id BIGINT NOT NULL PRIMARY KEY, name VARCHAR(50), score BIGINT NOT NULL)")
				execAll(t, db, strings.Split(c.live, "; ")...)
				before := indexKeyRows(t, db, "irp_item")

				up, down, err := orm.GenerateMigration[irpItem](ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.SplitSeq(up+"\n"+down, "\n") {
					if strings.Contains(line, "irp_pair") && !strings.HasPrefix(line, "--") {
						t.Errorf("the migration replaces the index: %s", line)
					}
				}
				err = orm.AutoMigrate[irpItem](ctx, db, orm.WithReplaceChangedIndexes())
				for what, text := range map[string]string{"AutoMigrate's error": errText(err), "up": up} {
					for _, part := range []string{"cannot replace index irp_pair", c.property} {
						if !strings.Contains(text, part) {
							t.Errorf("%s does not mention %q:\n%s", what, part, text)
						}
					}
				}
				if after := indexKeyRows(t, db, "irp_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("the refused call changed the indexes: %v -> %v", before, after)
				}
				if cols, err := orm.IntrospectColumns(ctx, db, "irp_item"); err != nil || len(cols) != 3 {
					t.Errorf("the refused call changed the columns: %+v, %v", cols, err)
				}
				reported := 0
				if err := orm.AutoMigrate[irpItem](ctx, db, orm.WithChangedIndexReport(func(orm.IndexChange) { reported++ })); err != nil || reported != 1 {
					t.Errorf("AutoMigrate without replacing = %v, %d reports; want the index left and reported", err, reported)
				}
			})
		}
	}
}
