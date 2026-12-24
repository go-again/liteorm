package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// inuItem declares each kind of index over columns that can and can't hold NULL.
type inuItem struct {
	ID        int64
	Nick      *string        `gorm:"type:varchar(50);index"`        // plain
	Email     sql.NullString `gorm:"type:varchar(50);unique"`       // unique, live rows
	Grp       int64          `gorm:"index:inu_grp_rank,priority:1"` // composite, first key not nullable
	Rank      *int64         `gorm:"index:inu_grp_rank,priority:2"` // composite, second key nullable
	Region    *string        `gorm:"type:varchar(50)"`
	Name      string         `gorm:"type:varchar(50);index"` // can't hold NULL
	Active    *bool          `gorm:"index"`                  // nullable, unlike a bool
	Ready     bool           `gorm:"index"`                  // can't hold NULL either
	DeletedAt sql.NullTime   `gorm:"softDelete"`             // the implied index
}

func (inuItem) TableName() string { return "inu_item" }

// inuPartial adds a partial index, which MySQL can't build.
type inuPartial struct {
	ID     int64
	Region *string `gorm:"type:varchar(50);index:inu_region,where:region <> 'x'"`
}

func (inuPartial) TableName() string { return "inu_partial" }

// inuBare is inuItem's table without its indexes.
type inuBare struct {
	ID        int64
	Nick      *string        `gorm:"type:varchar(50)"`
	Email     sql.NullString `gorm:"type:varchar(50)"`
	Grp       int64
	Rank      *int64
	Region    *string `gorm:"type:varchar(50)"`
	Name      string  `gorm:"type:varchar(50)"`
	Active    *bool
	Ready     bool
	DeletedAt sql.NullTime
}

func (inuBare) TableName() string { return "inu_item" }

// TestNullableIndexes: an index over columns that can hold NULL is built the way
// typed order terms sort, whatever its kind; one that isn't is a changed index,
// left and reported by default and replaced when asked; and a table AutoMigrate
// has finished with needs nothing more.
func TestNullableIndexes(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "inu.db"), log.options()...) {
		db := b.db
		sortsHigh := db.Dialect().Features().Has(dialect.FeatNullsSortHigh)
		t.Cleanup(func() { dropTables(t, db, "inu_item") })

		t.Run(string(b.id)+"/Create", func(t *testing.T) {
			dropTables(t, db, "inu_item")
			if err := orm.AutoMigrate[inuItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			wantSettled[inuItem](t, db, &log)
			if sortsHigh {
				wantIndexDefs(t, db, "inu_item", map[string]string{
					"ix_inu_item_nick":       "(nick NULLS FIRST)",
					"ux_inu_item_email":      "(email NULLS FIRST) WHERE (deleted_at IS NULL)",
					"inu_grp_rank":           "(grp, rank NULLS FIRST)",
					"ix_inu_item_name":       "(name)",
					"ix_inu_item_active":     "(active NULLS FIRST)",
					"ix_inu_item_ready":      "(ready)",
					"ix_inu_item_deleted_at": "(deleted_at NULLS FIRST)",
				})
			}
		})

		t.Run(string(b.id)+"/Partial", func(t *testing.T) {
			if !db.Dialect().Features().Has(dialect.FeatPartialIndex) {
				t.Skip("the server has no partial indexes")
			}
			dropTables(t, db, "inu_partial")
			t.Cleanup(func() { dropTables(t, db, "inu_partial") })
			if err := orm.AutoMigrate[inuPartial](ctx, db); err != nil {
				t.Fatal(err)
			}
			wantSettled[inuPartial](t, db, &log)
			if sortsHigh {
				wantIndexDefs(t, db, "inu_partial", map[string]string{
					"inu_region": "(region NULLS FIRST) WHERE ((region)::text <> 'x'::text)",
				})
			}
		})

		t.Run(string(b.id)+"/Existing", func(t *testing.T) {
			dropTables(t, db, "inu_item")
			if err := orm.AutoMigrate[inuBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			// The live indexes have the model's columns and the server's own NULL
			// order, but for old_deleted: read backwards it sorts as the model's, so
			// only its direction differs.
			execAll(t, db,
				"CREATE INDEX old_nick ON inu_item (nick)",
				"CREATE INDEX old_active ON inu_item (active DESC)",
				"CREATE INDEX old_name ON inu_item (name)",
			)
			if sortsHigh {
				execAll(t, db, "CREATE INDEX old_deleted ON inu_item (deleted_at DESC NULLS LAST)")
			} else {
				execAll(t, db, "CREATE INDEX old_deleted ON inu_item (deleted_at DESC)")
			}
			want := map[string]string{"old_active": "direction: ", "old_deleted": "direction: "}
			if sortsHigh {
				want["old_active"], want["old_nick"] = "direction and NULL order: ", "NULL order: "
			}
			if !db.Dialect().Features().Has(dialect.FeatDescendingIndex) {
				clear(want) // the server builds a DESC column ascending, as the model's
			}
			log.logged.Reset()
			var got []string
			err := orm.AutoMigrate[inuItem](ctx, db, orm.WithChangedIndexReport(func(c orm.IndexChange) {
				got = append(got, c.Live.Name)
				if !strings.HasPrefix(c.Difference, want[c.Live.Name]) {
					t.Errorf("difference of %s = %q, want its %s", c.Live.Name, c.Difference, want[c.Live.Name])
				}
			}))
			slices.Sort(got)
			if err != nil || !slices.Equal(got, slices.Sorted(maps.Keys(want))) {
				t.Fatalf("AutoMigrate reported %q, %v; want %v", got, err, want)
			}
			// Another order of NULLs alone is no warning.
			for line := range strings.Lines(log.logged.String()) {
				for name, difference := range want {
					level := "level=WARN"
					if strings.HasPrefix(difference, "NULL order") {
						level = "level=INFO"
					}
					if strings.Contains(line, "live_index="+name+" ") && !strings.Contains(line, level) {
						t.Errorf("want %s for %s: %s", level, name, line)
					}
				}
			}
			if n := strings.Count(log.logged.String(), "live_index="); n != len(want) {
				t.Errorf("%d lines, want %d:\n%s", n, len(want), log.logged.String())
			}
			up, down, err := orm.GenerateMigration[inuItem](ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if sortsHigh && (!strings.Contains(up, `"nick" NULLS FIRST)`) || !strings.Contains(down, `CREATE INDEX "old_nick" ON "inu_item" ("nick");`)) {
				t.Errorf("migration up:\n%s\ndown:\n%s\nwant nick rebuilt NULLS FIRST, and restored without", up, down)
			}
			if err := orm.AutoMigrate[inuItem](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			live := indexNames(t, db, "inu_item")
			for name := range want {
				if _, kept := live[name]; kept {
					t.Errorf("%s was not replaced: %v", name, live)
				}
			}
			if _, ok := live["old_name"]; !ok {
				t.Errorf("old_name, which matches the model, is gone: %v", live)
			}
			wantSettled[inuItem](t, db, &log)
		})

		t.Run(string(b.id)+"/Constraint", func(t *testing.T) {
			if !sortsHigh {
				t.Skip("a UNIQUE constraint's index sorts NULLs as the model's does")
			}
			dropTables(t, db, "inu_code")
			t.Cleanup(func() { dropTables(t, db, "inu_code") })
			execAll(t, db, "CREATE TABLE inu_code (id BIGSERIAL PRIMARY KEY, code TEXT UNIQUE)")
			reported := 0
			count := orm.WithChangedIndexReport(func(orm.IndexChange) { reported++ })
			if err := orm.AutoMigrate[inuCode](ctx, db, count); err != nil || reported != 1 {
				t.Fatalf("AutoMigrate reported %d, %v; want the constraint", reported, err)
			}
			if err := orm.AutoMigrate[inuCode](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			wantSettled[inuCode](t, db, &log)
		})

		t.Run(string(b.id)+"/UnorderedIndex", func(t *testing.T) {
			if !sortsHigh {
				t.Skip("Postgres index methods")
			}
			dropTables(t, db, "inu_partial")
			t.Cleanup(func() { dropTables(t, db, "inu_partial") })
			execAll(t, db, "CREATE TABLE inu_partial (id BIGSERIAL PRIMARY KEY, region VARCHAR(50))",
				"CREATE INDEX by_hash ON inu_partial USING hash (region)")
			// A hash index keeps no order, so it doesn't stand in for the model's index,
			// which is created beside it with the NULL order typed terms ask for; then
			// only the hash index is left, for review.
			if err := orm.AutoMigrate[inuHashed](ctx, db); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(log.execs, func(s string) bool { return strings.Contains(s, "NULLS FIRST") }) {
				t.Errorf("AutoMigrate ran %q, want the model's index created NULLS FIRST", log.execs)
			}
			log.execs = nil
			if err := orm.AutoMigrate[inuHashed](ctx, db); err != nil || len(log.execs) > 0 {
				t.Errorf("second AutoMigrate ran %q, %v; want nothing", log.execs, err)
			}
			ch, err := orm.Diff[inuHashed](ctx, db)
			if err != nil || len(ch.AddedIndexes) > 0 || len(ch.ChangedIndexes) > 0 || len(ch.RemovedIndexes) != 1 || ch.RemovedIndexes[0].Name != "by_hash" {
				t.Errorf("Diff = %+v, %v; want only by_hash removed", ch, err)
			}
		})

		t.Run(string(b.id)+"/Plan", func(t *testing.T) {
			if !sortsHigh {
				t.Skip("an ordinary index serves the typed order")
			}
			dropTables(t, db, "inu_item")
			if err := orm.AutoMigrate[inuItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db,
				`INSERT INTO inu_item (nick, email, grp, rank, name, active, ready)
				 SELECT CASE WHEN g % 10 = 0 THEN NULL ELSE 'n' || g END, 'e' || g, g % 5, NULLIF(g % 1000, 0), 'x', true, true
				 FROM generate_series(1, 20000) g`,
				"ANALYZE inu_item")
			nick, email := query.Col[*string]("nick"), query.Col[sql.NullString]("email")
			grp, rank := query.Col[int64]("grp"), query.Col[*int64]("rank")
			live := func() *query.SelectBuilder[inuItem] {
				return query.Select[inuItem](db).Where("deleted_at IS NULL").Limit(10)
			}
			for name, c := range map[string]struct {
				q     *query.SelectBuilder[inuItem]
				index string
			}{
				"plain asc":      {query.Select[inuItem](db).OrderBy(query.Asc(nick)).Limit(10), "ix_inu_item_nick"},
				"plain desc":     {query.Select[inuItem](db).OrderBy(query.Desc(nick)).Limit(10), "ix_inu_item_nick"},
				"unique asc":     {live().OrderBy(query.Asc(email)), "ux_inu_item_email"},
				"unique desc":    {live().OrderBy(query.Desc(email)), "ux_inu_item_email"},
				"composite asc":  {query.Select[inuItem](db).OrderBy(query.Asc(grp), query.Asc(rank)).Limit(10), "inu_grp_rank"},
				"composite desc": {query.Select[inuItem](db).OrderBy(query.Desc(grp), query.Desc(rank)).Limit(10), "inu_grp_rank"},
			} {
				if _, err := c.q.All(ctx); err != nil {
					t.Fatal(err)
				}
				stmt := log.query.SQL
				plan := explain(t, db, stmt, log.query.Args...)
				if !strings.Contains(plan, "Index") || !strings.Contains(plan, c.index) || strings.Contains(plan, "Sort") {
					t.Errorf("%s: %s\nis not read in order from %s:\n%s", name, stmt, c.index, plan)
				}
			}
		})
	}
}

type inuHashed struct {
	ID     int64
	Region *string `gorm:"type:varchar(50);index"`
}

func (inuHashed) TableName() string { return "inu_partial" }

type inuCode struct {
	ID   int64
	Code *string `orm:"code,unique"`
}

func (inuCode) TableName() string { return "inu_code" }

// wantIndexDefs checks that Postgres's definition of each named index of
// table ends in the given key and predicate, and that there are no others.
func wantIndexDefs(t *testing.T, db *liteorm.DB, table string, want map[string]string) {
	t.Helper()
	type def struct{ Name, Def string }
	rows, err := query.Raw[def](context.Background(), db,
		"SELECT indexname AS name, indexdef AS def FROM pg_indexes WHERE schemaname = current_schema() AND tablename = $1 AND indexname <> $2", table, table+"_pkey")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(want) {
		t.Errorf("%d indexes, want %d: %v", len(rows), len(want), rows)
	}
	for _, r := range rows {
		if w, ok := want[r.Name]; !ok || !strings.HasSuffix(r.Def, " USING btree "+w) {
			t.Errorf("%s: %s, want the key %s", r.Name, r.Def, w)
		}
	}
}

// explain returns the plan Postgres chooses for stmt.
func explain(t *testing.T, db *liteorm.DB, stmt string, args ...any) string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "EXPLAIN "+stmt, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %s: %v", stmt, err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&b, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
