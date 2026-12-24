package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// ireBare is the table of ireItem without indexes: each case adds the live one
// by hand.
type ireBare struct {
	ID        int64
	Grp       *int64
	Score     *int64
	Name      string `gorm:"type:varchar(50)"`
	DeletedAt sql.NullTime
}

func (ireBare) TableName() string { return "ire_item" }

// ireItem declares ire_pair with another definition than every live one below.
type ireItem struct {
	ID        int64
	Grp       *int64 `gorm:"index:ire_pair"`
	Score     *int64 `gorm:"index:ire_pair"`
	Name      string `gorm:"type:varchar(50);index:ire_pair"`
	DeletedAt sql.NullTime
}

func (ireItem) TableName() string { return "ire_item" }

// TestReplacedIndexIsRestored: the down side of a generated migration restores a
// replaced index with its definition as it was: the columns, the direction and
// NULL order of each, the uniqueness, the predicate, and the properties no model
// index has: a collation, an operator class, a prefix length, INCLUDE columns, the
// treatment of NULLs, a constraint's deferral and SQL Server's clustering.
func TestReplacedIndexIsRestored(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db, d := b.db, b.db.Dialect()
		has := d.Features().Has
		placesNulls := has(dialect.FeatNullsSortHigh | dialect.FeatNullsOrder)
		includes := has(dialect.FeatPartialIndex) && has(dialect.FeatAlterUniqueConstraint)
		clusters := has(dialect.FeatUniqueNullsNotDistinct)
		descends := has(dialect.FeatDescendingIndex)
		t.Cleanup(func() { dropTables(t, db, "ire_item") })
		for _, c := range []struct {
			name string
			live string // creates ire_pair
			runs bool   // the server has what live uses
			desc []bool // the direction of each live key column
			down string // what the down side says of the index's properties
		}{
			{"Descending", "CREATE INDEX ire_pair ON ire_item (grp, score DESC)", descends, []bool{false, true}, ""},
			{"UniqueDescending", "CREATE UNIQUE INDEX ire_pair ON ire_item (grp DESC, score)", descends, []bool{true, false}, ""},
			{"PartialDescending", "CREATE INDEX ire_pair ON ire_item (grp DESC, score DESC) WHERE score > 0", has(dialect.FeatPartialIndex), []bool{true, true}, ""},
			{"LiveRowsDescending", "CREATE UNIQUE INDEX ire_pair ON ire_item ((CASE WHEN deleted_at IS NULL THEN grp ELSE NULL END), (CASE WHEN deleted_at IS NULL THEN score ELSE NULL END) DESC)",
				has(dialect.FeatFunctionalIndex) && !has(dialect.FeatPartialIndex), []bool{false, true}, ""},
			{"NullOrder", "CREATE INDEX ire_pair ON ire_item (grp DESC NULLS LAST, score NULLS FIRST)", placesNulls, []bool{true, false}, ""},
			{"DefaultNullOrder", "CREATE INDEX ire_pair ON ire_item (grp DESC, score)", placesNulls, []bool{true, false}, ""},
			{"Constraint", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE (grp, score)", has(dialect.FeatAlterUniqueConstraint), []bool{false, false}, ""},
			// A server that can place NULLs in an index takes no direction in a constraint,
			// whose index keeps the default order.
			{"ConstraintDescending", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE (grp, score DESC)",
				has(dialect.FeatAlterUniqueConstraint) && !has(dialect.FeatNullsOrder), []bool{false, true}, ""},
			{"Collation", "CREATE INDEX ire_pair ON ire_item (name COLLATE NOCASE DESC, grp)", has(dialect.FeatRegexp), []bool{true, false}, `COLLATE "NOCASE" DESC`},
			{"OperatorClass", `CREATE INDEX ire_pair ON ire_item (name COLLATE "C" varchar_pattern_ops DESC, grp)`, placesNulls, []bool{true, false}, `COLLATE "C" varchar_pattern_ops DESC`},
			{"PrefixLength", "CREATE UNIQUE INDEX ire_pair ON ire_item (name(10), grp)", has(dialect.FeatAlterTableIndexes), []bool{false, false}, "`name` (10), "},
			{"PrefixLengthDescending", "CREATE UNIQUE INDEX ire_pair ON ire_item (name(10) DESC, grp)", descends && has(dialect.FeatAlterTableIndexes), []bool{true, false}, "`name` (10) DESC"},
			{"Include", "CREATE UNIQUE INDEX ire_pair ON ire_item (grp) INCLUDE (score, name) WHERE score > 0", includes, []bool{false}, "INCLUDE ("},
			{"NullsNotDistinct", "CREATE UNIQUE INDEX ire_pair ON ire_item (grp, score DESC) INCLUDE (name) NULLS NOT DISTINCT WITH (fillfactor = 70) WHERE score > 0", placesNulls, []bool{false, true},
				"INCLUDE (name) NULLS NOT DISTINCT WITH (fillfactor=70)"},
			{"ConstraintProperties", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE NULLS NOT DISTINCT (grp, score) INCLUDE (name) WITH (fillfactor = 70) DEFERRABLE INITIALLY DEFERRED", placesNulls, []bool{false, false},
				`UNIQUE NULLS NOT DISTINCT ("grp", "score") INCLUDE (name) WITH (fillfactor=70) DEFERRABLE INITIALLY DEFERRED`},
			{"Clustered", "CREATE UNIQUE CLUSTERED INDEX ire_pair ON ire_item (grp, score DESC)", clusters, []bool{false, true}, "CREATE UNIQUE CLUSTERED INDEX"},
			{"ClusteredNotUnique", "CREATE CLUSTERED INDEX ire_pair ON ire_item (grp)", clusters, []bool{false}, "CREATE CLUSTERED INDEX"},
			{"ClusteredConstraint", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE CLUSTERED (grp, score)", clusters, []bool{false, false}, "UNIQUE CLUSTERED ("},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				if !c.runs {
					t.Skip("the server has no such index")
				}
				dropTables(t, db, "ire_item")
				if err := orm.AutoMigrate[ireBare](ctx, db); err != nil {
					t.Fatal(err)
				}
				if clusters {
					// A table has one clustered index, which is the primary key's by default.
					execAll(t, db, "DROP TABLE ire_item",
						"CREATE TABLE ire_item (id BIGINT IDENTITY(1,1) PRIMARY KEY NONCLUSTERED, grp BIGINT, score BIGINT, name VARCHAR(50), deleted_at DATETIME2)")
				}
				execAll(t, db, c.live)
				before := indexKeyRows(t, db, "ire_item")
				up, down, err := orm.GenerateMigration[ireItem](ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				descending := 0
				for i, r := range before {
					if want := map[bool]string{true: "1", false: "0"}[c.desc[i]]; r["descending"] != want {
						t.Errorf("key column %d is read as %v, want descending = %s", i+1, r, want)
					}
					if c.desc[i] {
						descending++
					}
				}
				if n := strings.Count(down, " DESC"); n != descending {
					t.Errorf("down has %d descending columns, want %d:\n%s", n, descending, down)
				}
				if !strings.Contains(down, c.down) {
					t.Errorf("down does not say %q:\n%s", c.down, down)
				}
				runMigrationSQL(t, db, up)
				if ch, err := orm.Diff[ireItem](ctx, db); err != nil || !ch.Empty() {
					t.Fatalf("Diff after up = %+v, %v; want no changes\n%s", ch, err, up)
				}
				runMigrationSQL(t, db, down)
				if after := indexKeyRows(t, db, "ire_item"); !slices.EqualFunc(after, before, equalRows) {
					t.Errorf("after down the index is\n%v\nwant\n%v\ndown:\n%s", after, before, down)
				}
			})
		}
	}
}

// runMigrationSQL runs the statements of a generated migration, one a line,
// leaving out its comments.
func runMigrationSQL(t *testing.T, db *liteorm.DB, script string) {
	t.Helper()
	for line := range strings.SplitSeq(script, "\n") {
		if line != "" && !strings.HasPrefix(line, "--") {
			execAll(t, db, strings.TrimSuffix(line, ";"))
		}
	}
}

// indexKeyRows returns the catalog's description of every index key column of
// table, by column name, with each value as text.
func indexKeyRows(t *testing.T, db *liteorm.DB, table string) []map[string]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), db.Dialect().(dialect.IndexDefinitionIntrospector).IndexDefinitionsQuery(table))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		r := map[string]string{}
		for i, v := range vals {
			if raw, ok := v.([]byte); ok {
				v = string(raw)
			}
			r[cols[i]] = fmt.Sprint(v)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func equalRows(a, b map[string]string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }
