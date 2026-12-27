package conformance_test

import (
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
	"liteorm.org/orm"
)

const dropTable = "drop_columns"

type dropBefore struct {
	ID   int64  `orm:"id,pk,noauto"`
	Name string `orm:"name,notnull,size:50"`
}

func (dropBefore) TableName() string { return dropTable }

type dropAfter struct {
	ID    int64  `orm:"id,pk,noauto"`
	Name  string `orm:"name,notnull,size:50,index:ix_drop_columns_pair:1"`
	Level int64  `orm:"level,default:3,index:ix_drop_columns_pair:2"`
	State string `orm:"state,default:'it''s',size:20,index"`
}

func (dropAfter) TableName() string { return dropTable }

// TestGeneratedDropColumn: the down script of a migration drops the columns it added, with
// their defaults and indexes. So does the up script of the way back, once its commented
// statements are let in.
func TestGeneratedDropColumn(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			versions := dropTable + "_versions"
			dropTables(t, b.db, dropTable, versions)
			t.Cleanup(func() { dropTables(t, b.db, dropTable, versions) })
			if err := orm.AutoMigrate[dropBefore](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mustExec(t, b.db, "INSERT INTO "+dropTable+" (id, name) VALUES (1, 'a')")
			unchanged := func(after string) {
				t.Helper()
				ch, err := orm.Diff[dropBefore](ctx, b.db)
				if err != nil || !ch.Empty() {
					t.Errorf("after %s: %+v, %v", after, ch, err)
				}
				if got, err := orm.NewRepo[dropBefore](b.db).Get(ctx, 1); err != nil || got.Name != "a" {
					t.Errorf("after %s the row is %+v, %v", after, got, err)
				}
			}

			up, down, err := orm.GenerateMigration[dropAfter](ctx, b.db)
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(b.db, migrate.WithLedgerTable(versions))
			step := []migrate.Migration{{Version: 1, Name: "add", Up: up, Down: down}}
			if _, err := m.Up(ctx, step); err != nil {
				t.Fatalf("up: %v\n%s", err, up)
			}
			if _, err := m.DownTo(ctx, step, 0); err != nil {
				t.Fatalf("down: %v\n%s", err, down)
			}
			unchanged("up and down")

			if err := orm.AutoMigrate[dropAfter](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			back, _, err := orm.GenerateMigration[dropBefore](ctx, b.db)
			if err != nil {
				t.Fatal(err)
			}
			back = strings.ReplaceAll(back, "-- destructive (review before applying): ", "")
			if _, err := m.Up(ctx, []migrate.Migration{{Version: 1, Name: "back", Up: back}}); err != nil {
				t.Fatalf("the way back: %v\n%s", err, back)
			}
			unchanged("the way back")
		})
	}
}

type dupBefore struct {
	ID   int64  `orm:"id,pk,noauto"`
	Name string `orm:"name,notnull,size:50"`
}

func (dupBefore) TableName() string { return "unique_builds" }

type dupAfter struct {
	ID   int64  `orm:"id,pk,noauto"`
	Name string `orm:"name,notnull,size:50,unique"`
}

func (dupAfter) TableName() string { return "unique_builds" }

// TestUniqueIndexOverDuplicates: a new unique index that the rows break is ErrUnique.
func TestUniqueIndexOverDuplicates(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "unique_builds")
			t.Cleanup(func() { dropTables(t, b.db, "unique_builds") })
			if err := orm.AutoMigrate[dupBefore](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mustExec(t, b.db, "INSERT INTO unique_builds (id, name) VALUES (1, 'a'), (2, 'a')")
			if err := orm.AutoMigrate[dupAfter](ctx, b.db); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("AutoMigrate = %v; want ErrUnique", err)
			}
		})
	}
}
