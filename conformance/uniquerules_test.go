package conformance_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// urlBare is the table of urlItem without indexes.
type urlBare struct {
	ID    int64
	Code  string `gorm:"type:varchar(20);not null"`
	Score *int64
}

func (urlBare) TableName() string { return "url_item" }

type urlItem struct {
	ID    int64
	Code  string `gorm:"type:varchar(20);not null;uniqueIndex:url_key"`
	Score *int64 `gorm:"uniqueIndex:url_key"`
}

func (urlItem) TableName() string { return "url_item" }

// TestUniqueIndexRules: a live unique index that refuses other rows than a plain one
// on the same columns, by a prefix length or by counting NULLs as equal, is not the
// model's index. It is reported, naming the property, and it is never replaced: the
// table goes on refusing the rows it refused.
func TestUniqueIndexRules(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "url.db"), log.options()...) {
		db, has := b.db, b.db.Dialect().Features().Has
		rules := sqlgen.SchemaRules(b.db.Dialect())
		// These two flags come with the servers that have each property.
		prefixes, notDistinct := rules.AlterTableIndexes, has(dialect.FeatNullsSortHigh)
		t.Cleanup(func() { dropTables(t, db, "url_item") })
		for _, c := range []struct {
			name     string
			runs     bool
			live     string
			property string // empty when the index is the model's
			rows     [2]string
		}{
			{"Prefix", prefixes, "CREATE UNIQUE INDEX url_key ON url_item (code(3), score)", "prefix length code(3)", [2]string{"(1, 'abc1', 1)", "(2, 'abc2', 1)"}},
			{"PrefixOtherName", prefixes, "CREATE UNIQUE INDEX old_key ON url_item (code(3), score)", "prefix length code(3)", [2]string{"(1, 'abc1', 1)", "(2, 'abc2', 1)"}},
			{"WholeColumn", prefixes, "CREATE UNIQUE INDEX url_key ON url_item (code(20), score)", "", [2]string{}},
			{"NullsNotDistinct", notDistinct, "CREATE UNIQUE INDEX url_key ON url_item (code, score NULLS FIRST) NULLS NOT DISTINCT", "NULLS NOT DISTINCT", [2]string{"(1, 'a', NULL)", "(2, 'a', NULL)"}},
			{"NullsNotDistinctConstraint", notDistinct, "ALTER TABLE url_item ADD CONSTRAINT url_key UNIQUE NULLS NOT DISTINCT (code, score)", "NULLS NOT DISTINCT", [2]string{"(1, 'a', NULL)", "(2, 'a', NULL)"}},
			{"NullsDistinct", notDistinct, "CREATE UNIQUE INDEX url_key ON url_item (code, score NULLS FIRST)", "", [2]string{}},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				if !c.runs {
					t.Skip("the server has no such index")
				}
				dropTables(t, db, "url_item")
				if err := orm.AutoMigrate[urlBare](ctx, db); err != nil {
					t.Fatal(err)
				}
				execAll(t, db, c.live)
				if c.property == "" {
					wantSettled[urlItem](t, db, &log)
					return
				}
				before := indexKeyRows(t, db, "url_item")
				ch, err := orm.Diff[urlItem](ctx, db)
				if err != nil || len(ch.ChangedIndexes) != 1 || len(ch.AddedIndexes)+len(ch.RemovedIndexes) > 0 {
					t.Fatalf("Diff = %+v, %v; want one changed index", ch, err)
				}
				if ic := ch.ChangedIndexes[0]; !strings.Contains(ic.Difference, c.property) || !strings.Contains(ic.Kept, c.property) {
					t.Errorf("Difference = %q, Kept = %q; want both to name %q", ic.Difference, ic.Kept, c.property)
				}
				up, down, err := orm.GenerateMigration[urlItem](ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.SplitSeq(up+"\n"+down, "\n") {
					if line != "" && !strings.HasPrefix(line, "--") {
						t.Errorf("the migration changes the index: %s", line)
					}
				}
				if !strings.Contains(up, c.property) {
					t.Errorf("the migration does not say why it leaves the index:\n%s", up)
				}
				for name, opts := range map[string][]orm.MigrateOption{"default": nil, "replacing": {orm.WithReplaceChangedIndexes()}} {
					log.logged.Reset()
					var reported []orm.IndexChange
					opts = append(opts, orm.WithChangedIndexReport(func(ic orm.IndexChange) { reported = append(reported, ic) }))
					if err := orm.AutoMigrate[urlItem](ctx, db, opts...); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if len(reported) != 1 || reported[0].Kept == "" || strings.Count(log.logged.String(), c.property) != 2 { // the difference and the reason
						t.Errorf("%s: reported %+v and logged %s", name, reported, log.logged.String())
					}
				}
				if after := indexKeyRows(t, db, "url_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("the indexes changed: %v -> %v", before, after)
				}
				execAll(t, db, "INSERT INTO url_item (id, code, score) VALUES "+c.rows[0])
				if _, err := db.Exec(ctx, "INSERT INTO url_item (id, code, score) VALUES "+c.rows[1]); err == nil {
					t.Error("the table took a row the live index refuses")
				}
			})
		}
	}
}
