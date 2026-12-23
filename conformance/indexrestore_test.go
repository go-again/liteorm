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
// NULL order of each, the uniqueness and the predicate.
func TestReplacedIndexIsRestored(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db, d := b.db, b.db.Dialect()
		has := d.Features().Has
		t.Cleanup(func() { dropTables(t, db, "ire_item") })
		for _, c := range []struct {
			name string
			live string // creates ire_pair
			runs bool   // the server has what live uses
			desc []bool // the direction of each live key column
		}{
			{"Descending", "CREATE INDEX ire_pair ON ire_item (grp, score DESC)", true, []bool{false, true}},
			{"UniqueDescending", "CREATE UNIQUE INDEX ire_pair ON ire_item (grp DESC, score)", true, []bool{true, false}},
			{"PartialDescending", "CREATE INDEX ire_pair ON ire_item (grp DESC, score DESC) WHERE score > 0", has(dialect.FeatPartialIndex), []bool{true, true}},
			{"LiveRowsDescending", "CREATE UNIQUE INDEX ire_pair ON ire_item ((CASE WHEN deleted_at IS NULL THEN grp ELSE NULL END), (CASE WHEN deleted_at IS NULL THEN score ELSE NULL END) DESC)",
				has(dialect.FeatFunctionalIndex) && !has(dialect.FeatPartialIndex), []bool{false, true}},
			{"NullOrder", "CREATE INDEX ire_pair ON ire_item (grp DESC NULLS LAST, score NULLS FIRST)", has(dialect.FeatNullsSortHigh | dialect.FeatNullsOrder), []bool{true, false}},
			{"DefaultNullOrder", "CREATE INDEX ire_pair ON ire_item (grp DESC, score)", has(dialect.FeatNullsSortHigh | dialect.FeatNullsOrder), []bool{true, false}},
			{"Constraint", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE (grp, score)", has(dialect.FeatAlterUniqueConstraint), []bool{false, false}},
			// A server that can place NULLs in an index takes no direction in a constraint,
			// whose index keeps the default order.
			{"ConstraintDescending", "ALTER TABLE ire_item ADD CONSTRAINT ire_pair UNIQUE (grp, score DESC)",
				has(dialect.FeatAlterUniqueConstraint) && !has(dialect.FeatNullsOrder), []bool{false, true}},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				if !c.runs {
					t.Skip("the server has no such index")
				}
				dropTables(t, db, "ire_item")
				if err := orm.AutoMigrate[ireBare](ctx, db); err != nil {
					t.Fatal(err)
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
