package conformance_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The tables of a program before its models declared constraints, and the models that do:
// a circle (mfkUser and mfkTeam), a tree (mfkNode), a has-many whose model knows nothing of
// it (mfkUser.Notes) and a join table.
type (
	mfkOldUser struct {
		ID     int64
		Name   string
		TeamID *int64
	}
	mfkOldTeam struct {
		ID      int64
		OwnerID *int64
	}
	mfkOldNode struct {
		ID       int64
		ParentID *int64
	}
	mfkOldLink struct {
		UserID int64 `orm:"mfk_user_id,pk"`
		TagID  int64 `orm:"mfk_tag_id,pk"`
	}

	mfkUser struct {
		ID     int64
		Name   string
		TeamID *int64
		Team   *mfkTeam  `orm:"fk:team_id,ondelete:set null"`
		Notes  []mfkNote `orm:"fk:user_id,ondelete:cascade"`
		Tags   []mfkTag  `orm:"m2m:mfk_links,constraint:fk"`
	}
	mfkTeam struct {
		ID      int64
		OwnerID *int64
		Owner   *mfkUser `orm:"fk:owner_id,constraint:fk"`
	}
	mfkNode struct {
		ID       int64
		ParentID *int64
		Parent   *mfkNode `orm:"fk:parent_id,constraint:fk"`
	}
	mfkNote struct {
		ID     int64
		UserID int64
		NodeID *int64
		Node   *mfkNode `orm:"fk:node_id"`
	}
	mfkTag struct{ ID int64 }
)

func (mfkOldUser) TableName() string { return "mfk_users" }
func (mfkOldTeam) TableName() string { return "mfk_teams" }
func (mfkOldNode) TableName() string { return "mfk_nodes" }
func (mfkOldLink) TableName() string { return "mfk_links" }
func (mfkUser) TableName() string    { return "mfk_users" }
func (mfkTeam) TableName() string    { return "mfk_teams" }
func (mfkNode) TableName() string    { return "mfk_nodes" }
func (mfkNote) TableName() string    { return "mfk_notes" }
func (mfkTag) TableName() string     { return "mfk_tags" }

var (
	mfkOld    = []any{mfkOldLink{}, mfkOldUser{}, mfkOldTeam{}, mfkOldNode{}, mfkNote{}, mfkTag{}}
	mfkModels = []any{mfkNote{}, mfkUser{}, mfkNode{}, mfkTeam{}, mfkTag{}} // each before the one it refers to
	mfkWant   = []string{
		"mfk_links.mfk_tag_id to mfk_tags.id", "mfk_links.mfk_user_id to mfk_users.id", "mfk_nodes.parent_id to mfk_nodes.id",
		"mfk_notes.user_id to mfk_users.id", "mfk_teams.owner_id to mfk_users.id", "mfk_users.team_id to mfk_teams.id",
	}
)

// mfkDrop drops the tables, which refer to one another in a circle.
func mfkDrop(t *testing.T, b liveDB) {
	t.Helper()
	const tables = "mfk_links, mfk_notes, mfk_teams, mfk_users, mfk_nodes, mfk_tags"
	switch b.id {
	case conformance.BackendPostgres:
		execAll(t, b.db, "DROP TABLE IF EXISTS "+tables+" CASCADE")
	case conformance.BackendMySQL, conformance.BackendMariaDB:
		if err := b.db.RunPinned(context.Background(), func(db *liteorm.DB) error {
			execAll(t, db, "SET foreign_key_checks = 0", "DROP TABLE IF EXISTS "+tables, "SET foreign_key_checks = 1")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	case conformance.BackendMSSQL:
		execAll(t, b.db, "DECLARE @s nvarchar(max) = N''; SELECT @s = @s + N'ALTER TABLE ' + QUOTENAME(t.name) + N' DROP CONSTRAINT ' + QUOTENAME(f.name) + N';' FROM sys.foreign_keys f JOIN sys.tables t ON t.object_id = f.parent_object_id WHERE t.name LIKE 'mfk[_]%'; EXEC sp_executesql @s",
			"DROP TABLE IF EXISTS "+tables)
	} // SQLite has a file of its own for each test
}

// mfkKeys returns the constraints of the mfk_ tables, each as table.column to table.column.
func mfkKeys(t *testing.T, db *liteorm.DB) []string {
	t.Helper()
	all, err := orm.IntrospectAllForeignKeys(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for table, fks := range all {
		if strings.HasPrefix(table, "mfk_") {
			for _, fk := range fks {
				out = append(out, fmt.Sprintf("%s.%s to %s.%s", table, fk.FromColumn, fk.RefTable, fk.RefColumn))
			}
		}
	}
	slices.Sort(out)
	return out
}

func mfkBackends(t *testing.T, opts ...liteorm.Option) []liveDB {
	return liveBackendsWith(t, filepath.Join(t.TempDir(), "mfk.db"), opts...)
}

// TestMissingForeignKeys: with the option AutoMigrateAll adds the constraints that existing
// tables lack, once, whatever the order of the models, and without it only says so. SQLite,
// which can't, refuses before it changes a thing.
func TestMissingForeignKeys(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for _, b := range mfkBackends(t, liteorm.WithLogger(logger)) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			mfkDrop(t, b)
			t.Cleanup(func() { mfkDrop(t, b) })
			if err := orm.AutoMigrateAll(ctx, db, mfkOld); err != nil {
				t.Fatal(err)
			}
			if b.id == conformance.BackendSQLite {
				type gained struct {
					ID   int64
					Name string
				}
				execAll(t, db, "DROP TABLE mfk_tags", "ALTER TABLE mfk_notes DROP COLUMN node_id")
				err := orm.AutoMigrateAll(ctx, db, append([]any{gained{}}, mfkModels...), orm.WithMissingForeignKeys())
				if !errors.Is(err, errors.ErrUnsupported) {
					t.Fatalf("AutoMigrateAll: %v, want ErrUnsupported", err)
				}
				for _, w := range mfkWant {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q lacks %q", err, w)
					}
				}
				tables, terr := orm.IntrospectTables(ctx, db)
				cols, cerr := orm.IntrospectColumnTypes(ctx, db, "mfk_notes")
				if terr != nil || cerr != nil || slices.Contains(tables, "gained") || slices.Contains(tables, "mfk_tags") || len(cols) != 2 {
					t.Errorf("after the error: tables %q, columns %+v, %v, %v; want nothing changed", tables, cols, terr, cerr)
				}
				return
			}

			logs.Reset()
			if err := orm.AutoMigrateAll(ctx, db, mfkModels); err != nil {
				t.Fatal(err)
			}
			if out := logs.String(); strings.Count(out, "live=none") != len(mfkWant) || strings.Count(out, "added_by=orm.WithMissingForeignKeys") != len(mfkWant) || len(mfkKeys(t, db)) != 0 {
				t.Errorf("without the option: %q\n%s", mfkKeys(t, db), out)
			}
			logs.Reset()
			if err := orm.AutoMigrateAll(ctx, db, mfkModels, orm.WithMissingForeignKeys()); err != nil {
				t.Fatal(err)
			}
			if got := mfkKeys(t, db); !slices.Equal(got, mfkWant) {
				t.Errorf("constraints\n%q\nwant\n%q", got, mfkWant)
			}
			if out := logs.String(); strings.Contains(out, "level=WARN") || strings.Count(out, "added a foreign key") != len(mfkWant) {
				t.Errorf("logged\n%s", out)
			}
			logs.Reset()
			if err := orm.AutoMigrateAll(ctx, db, mfkModels, orm.WithMissingForeignKeys(), orm.WithForeignKeys()); err != nil {
				t.Fatal(err)
			}
			withNode := slices.Sorted(slices.Values(append([]string{"mfk_notes.node_id to mfk_nodes.id"}, mfkWant...)))
			if got := mfkKeys(t, db); !slices.Equal(got, withNode) {
				t.Errorf("with WithForeignKeys\n%q\nwant\n%q", got, withNode)
			}
			logs.Reset()
			if err := orm.AutoMigrateAll(ctx, db, mfkModels, orm.WithMissingForeignKeys(), orm.WithForeignKeys()); err != nil || logs.Len() > 0 {
				t.Errorf("again: %v\n%s", err, logs.String())
			}

			// The actions are the model's.
			user := &mfkUser{Name: "u"}
			if err := orm.NewRepo[mfkUser](db).Create(ctx, user); err != nil {
				t.Fatal(err)
			}
			notes := orm.NewRepo[mfkNote](db)
			if err := notes.Create(ctx, &mfkNote{UserID: user.ID}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[mfkUser](db).Delete(ctx, user); err != nil {
				t.Fatal(err)
			}
			if n, err := notes.Count(ctx); err != nil || n != 0 {
				t.Errorf("%d notes after the user is gone, %v; want 0", n, err)
			}
		})
	}
}

// TestForeignKeysOfNewCircle: with the option the tables of a circle can be new.
func TestForeignKeysOfNewCircle(t *testing.T) {
	for _, b := range mfkBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			mfkDrop(t, b)
			t.Cleanup(func() { mfkDrop(t, b) })
			for range 2 {
				if err := orm.AutoMigrateAll(t.Context(), b.db, mfkModels, orm.WithMissingForeignKeys()); err != nil {
					t.Fatal(err)
				}
				if got := mfkKeys(t, b.db); !slices.Equal(got, mfkWant) {
					t.Errorf("constraints\n%q\nwant\n%q", got, mfkWant)
				}
			}
		})
	}
}

// TestMissingForeignKeyOfBrokenRows: the server's error reaches the caller with the table and
// the column, also from the migration of one model.
func TestMissingForeignKeyOfBrokenRows(t *testing.T) {
	for _, b := range mfkBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			mfkDrop(t, b)
			t.Cleanup(func() { mfkDrop(t, b) })
			if err := orm.AutoMigrateAll(ctx, db, mfkOld); err != nil {
				t.Fatal(err)
			}
			nobody := int64(77)
			node := &mfkOldNode{ParentID: &nobody}
			if err := orm.NewRepo[mfkOldNode](db).Create(ctx, node); err != nil {
				t.Fatal(err)
			}
			err := orm.AutoMigrate[mfkNode](ctx, db, orm.WithMissingForeignKeys())
			if !errors.Is(err, liteorm.ErrForeignKey) || !strings.Contains(err.Error(), "add to table mfk_nodes the foreign key parent_id to mfk_nodes.id of mfkNode.Parent") {
				t.Errorf("rows without a parent: %v", err)
			}
			if got := mfkKeys(t, db); len(got) > 0 {
				t.Errorf("constraints after the error: %q", got)
			}
			if _, err := query.Update[mfkOldNode](db).Set(query.Col[int64]("parent_id").ToNull()).Where("1 = 1").Exec(ctx); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[mfkNode](ctx, db, orm.WithMissingForeignKeys()); err != nil || len(mfkKeys(t, db)) != 1 {
				t.Errorf("after the repair: %v, %q", err, mfkKeys(t, db))
			}
		})
	}
}

// mfkPart refers to a table with a key of two columns by one of them.
type (
	mfkArea struct {
		Region int64 `orm:"region,pk"`
		ID     int64 `orm:"id,pk,unique"`
	}
	mfkPart struct {
		ID     int64
		Region int64    `orm:"region,notnull"`
		AreaID int64    `orm:"area_id,notnull"`
		Area   *mfkArea `orm:"fk:area_id,references:id,ondelete:cascade"`
	}
	mfkPlainPart struct {
		ID     int64
		Region int64 `orm:"region,notnull"`
		AreaID int64 `orm:"area_id,notnull"`
	}
	mfkMust struct {
		ID     int64
		Region int64    `orm:"region,notnull"`
		AreaID int64    `orm:"area_id,notnull"`
		Area   *mfkArea `orm:"fk:area_id,references:id,ondelete:set null"`
	}
)

func (mfkArea) TableName() string      { return "mfk_areas" }
func (mfkPart) TableName() string      { return "mfk_parts" }
func (mfkPlainPart) TableName() string { return "mfk_parts" }
func (mfkMust) TableName() string      { return "mfk_parts" }

// TestLiveForeignKeyIsNotMissing: a constraint between the same columns counts under any name,
// one with other actions stays and is reported, and one over two columns counts for each.
func TestLiveForeignKeyIsNotMissing(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for _, b := range mfkBackends(t, liteorm.WithLogger(logger)) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			drop := func() { dropTables(t, db, "mfk_parts", "mfk_areas") }
			t.Cleanup(drop)
			for name, c := range map[string]struct {
				constraint string
				differs    bool
			}{
				"same":          {"CONSTRAINT mfk_mine FOREIGN KEY (area_id) REFERENCES mfk_areas (id) ON DELETE CASCADE", false},
				"other action":  {"CONSTRAINT mfk_mine FOREIGN KEY (area_id) REFERENCES mfk_areas (id)", true},
				"both":          {"CONSTRAINT mfk_a FOREIGN KEY (area_id) REFERENCES mfk_areas (id), CONSTRAINT mfk_b FOREIGN KEY (area_id) REFERENCES mfk_areas (id) ON DELETE CASCADE", false},
				"of two column": {"CONSTRAINT mfk_mine FOREIGN KEY (region, area_id) REFERENCES mfk_areas (region, id) ON DELETE CASCADE", false},
			} {
				drop()
				if err := orm.AutoMigrate[mfkArea](ctx, db); err != nil {
					t.Fatal(err)
				}
				key := "INTEGER PRIMARY KEY"
				if b.id != conformance.BackendSQLite {
					key = "BIGINT PRIMARY KEY"
				}
				execAll(t, db, "CREATE TABLE mfk_parts (id "+key+", region BIGINT NOT NULL, area_id BIGINT NOT NULL, "+c.constraint+")")
				before := mfkKeys(t, db)
				logs.Reset()
				if err := orm.AutoMigrate[mfkPart](ctx, db, orm.WithMissingForeignKeys()); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if got := mfkKeys(t, db); !slices.Equal(got, before) {
					t.Errorf("%s: constraints %q, want %q", name, got, before)
				}
				if got := strings.Contains(logs.String(), "level=WARN"); got != c.differs {
					t.Errorf("%s: a warning: %t, want %t\n%s", name, got, c.differs, logs.String())
				}
			}
			if b.id == conformance.BackendSQLite {
				return
			}

			// An action that the column can't take is refused before anything is changed.
			drop()
			if err := orm.AutoMigrateAll(ctx, db, []any{mfkArea{}, mfkPlainPart{}}); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[mfkMust](ctx, db, orm.WithMissingForeignKeys()); err == nil || !strings.Contains(err.Error(), "NOT NULL") {
				t.Errorf("SET NULL on a notnull column: %v, want an error", err)
			}

			// Programs that start together add it once.
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					if err := orm.AutoMigrate[mfkPart](ctx, db, orm.WithMissingForeignKeys()); err != nil {
						t.Errorf("concurrent: %v", err)
					}
				})
			}
			wg.Wait()
			if got := mfkKeys(t, db); len(got) != 1 {
				t.Errorf("four programs made the constraints %q, want one", got)
			}
		})
	}
}

// TestMissingForeignKeyOfAnotherSchema: Postgres finds a table through the search path, in a
// schema after the first one. The constraints it has there count, and one that is missing is
// added there.
func TestMissingForeignKeyOfAnotherSchema(t *testing.T) {
	var logs bytes.Buffer
	for _, b := range mfkBackends(t, liteorm.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))) {
		if b.id != conformance.BackendPostgres {
			continue
		}
		execAll(t, b.db, "DROP SCHEMA IF EXISTS mfk_other CASCADE", "CREATE SCHEMA mfk_other")
		t.Cleanup(func() { execAll(t, b.db, "DROP SCHEMA mfk_other CASCADE") })
		if err := b.db.RunPinned(t.Context(), func(db *liteorm.DB) error {
			execAll(t, db, "SET search_path = mfk_other")
			defer execAll(t, db, "RESET search_path")
			if err := orm.AutoMigrateAll(t.Context(), db, []any{mfkArea{}, mfkPart{}}); err != nil {
				return err
			}
			execAll(t, db, "SET search_path = public, mfk_other")
			keys := func() (n int) {
				t.Helper()
				if err := db.QueryRow(t.Context(), "SELECT count(*) FROM pg_constraint WHERE contype = 'f' AND conrelid = 'mfk_other.mfk_parts'::regclass").Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := keys()
			logs.Reset()
			if err := orm.AutoMigrate[mfkPart](t.Context(), db); err != nil || strings.Contains(logs.String(), "foreign key") {
				t.Errorf("AutoMigrate = %v, and logs %s; want no word of a foreign key", err, logs.String())
			}
			if err := orm.AutoMigrate[mfkPart](t.Context(), db, orm.WithMissingForeignKeys()); err != nil || keys() != before || before == 0 {
				t.Errorf("AutoMigrate = %v, %d foreign keys, %d before", err, keys(), before)
			}
			var name string
			if err := db.QueryRow(t.Context(), "SELECT conname FROM pg_constraint WHERE contype = 'f' AND conrelid = 'mfk_other.mfk_parts'::regclass LIMIT 1").Scan(&name); err != nil {
				return err
			}
			execAll(t, db, `ALTER TABLE mfk_other.mfk_parts DROP CONSTRAINT "`+name+`"`)
			if err := orm.AutoMigrate[mfkPart](t.Context(), db, orm.WithMissingForeignKeys()); err != nil || keys() != before {
				t.Errorf("AutoMigrate = %v, %d foreign keys after one was dropped, want %d", err, keys(), before)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestForeignKeyOfNamesake: a table of the same name in another schema of SQL Server doesn't
// lend its constraint to the one that the name means.
func TestForeignKeyOfNamesake(t *testing.T) {
	for _, b := range mfkBackends(t) {
		if b.id != conformance.BackendMSSQL {
			continue
		}
		db := b.db
		drop := func() {
			dropTables(t, db, "mfk_other.mfk_parts", "mfk_other.mfk_areas", "mfk_parts", "mfk_areas")
			execAll(t, db, "DROP SCHEMA IF EXISTS mfk_other")
		}
		drop()
		t.Cleanup(drop)
		if err := orm.AutoMigrateAll(t.Context(), db, []any{mfkArea{}, mfkPlainPart{}}); err != nil {
			t.Fatal(err)
		}
		execAll(t, db, "CREATE SCHEMA mfk_other", "CREATE TABLE mfk_other.mfk_areas (id BIGINT NOT NULL PRIMARY KEY)",
			"CREATE TABLE mfk_other.mfk_parts (id BIGINT NOT NULL PRIMARY KEY, area_id BIGINT NOT NULL REFERENCES mfk_other.mfk_areas (id) ON DELETE CASCADE)")
		if fks, err := orm.IntrospectAllForeignKeys(t.Context(), db); err != nil || len(fks["mfk_parts"]) != 0 {
			t.Errorf("the foreign keys of dbo.mfk_parts = %+v, %v; want none", fks["mfk_parts"], err)
		}
		if err := orm.AutoMigrate[mfkPart](t.Context(), db, orm.WithMissingForeignKeys()); err != nil {
			t.Fatal(err)
		}
		if fks, err := orm.IntrospectAllForeignKeys(t.Context(), db); err != nil || len(fks["mfk_parts"]) == 0 {
			t.Errorf("the foreign keys of dbo.mfk_parts = %+v, %v; want the added one", fks["mfk_parts"], err)
		}
	}
}

// mfkMoved is mfkPart under a new table name.
type mfkMoved struct {
	ID     int64
	Region int64    `orm:"region,notnull"`
	AreaID int64    `orm:"area_id,notnull"`
	Area   *mfkArea `orm:"fk:area_id,references:id,ondelete:cascade"`
}

func (mfkMoved) TableName() string            { return "mfk_moved" }
func (mfkMoved) PreviousTableNames() []string { return []string{"mfk_parts"} }

// TestMissingForeignKeyOfRenamedTable: the constraints of a table that is renamed in the same
// call are those of its old name.
func TestMissingForeignKeyOfRenamedTable(t *testing.T) {
	for _, b := range mfkBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			drop := func() { dropTables(t, db, "mfk_parts", "mfk_moved", "mfk_areas") }
			t.Cleanup(drop)
			for _, old := range []any{mfkPart{}, mfkPlainPart{}} {
				drop()
				if err := orm.AutoMigrateAll(ctx, db, []any{mfkArea{}, old}); err != nil {
					t.Fatal(err)
				}
				err := orm.AutoMigrateAll(ctx, db, []any{mfkMoved{}, mfkArea{}}, orm.WithMissingForeignKeys())
				if _, plain := old.(mfkPlainPart); plain && b.id == conformance.BackendSQLite {
					tables, terr := orm.IntrospectTables(ctx, db)
					if !errors.Is(err, errors.ErrUnsupported) || terr != nil || slices.Contains(tables, "mfk_moved") {
						t.Errorf("without the constraint: %v, tables %q, %v; want an error before the rename", err, tables, terr)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := mfkKeys(t, db); !slices.Equal(got, []string{"mfk_moved.area_id to mfk_areas.id"}) {
					t.Errorf("after %T: constraints %q", old, got)
				}
			}
		})
	}
}
