package conformance_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/migrate"
	"liteorm.org/orm"
)

// acPlain is a table before its model gained columns with a CHECK.
type acPlain struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (acPlain) TableName() string { return "ac_people" }

type acChecked struct {
	ID    int64
	Name  string `orm:"name,size:40"`
	Age   *int64 `orm:"age,check:age >= 0"`
	Level int64  `orm:"level,default:3,check:level > 0"`
}

func (acChecked) TableName() string { return "ac_people" }

// acBroken has a default that its own CHECK refuses.
type acBroken struct {
	ID    int64
	Name  string `orm:"name,size:40"`
	Level int64  `orm:"level,default:-3,check:level > 0"`
}

func (acBroken) TableName() string { return "ac_people" }

// acOrdered has a CHECK that names a column declared after it.
type acOrdered struct {
	ID    int64
	Name  string `orm:"name,size:40"`
	Since *int64 `orm:"since,check:since <= till"`
	Till  *int64 `orm:"till"`
}

func (acOrdered) TableName() string { return "ac_people" }

// TestAddedColumnKeepsCheck: a column that AutoMigrate or a generated script adds to a table
// that exists has the CHECK of its model, as one of a new table has.
func TestAddedColumnKeepsCheck(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			start := func(t *testing.T) {
				dropTables(t, b.db, "ac_people", "ac_ledger")
				if err := orm.AutoMigrate[acPlain](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[acPlain](b.db).Create(ctx, &acPlain{Name: "before"}); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { dropTables(t, b.db, "ac_people", "ac_ledger") })
			enforced := func(t *testing.T) {
				t.Helper()
				minus := int64(-1)
				repo := orm.NewRepo[acChecked](b.db)
				if err := repo.Create(ctx, &acChecked{Age: &minus, Level: 1}); !errors.Is(err, liteorm.ErrCheck) {
					t.Errorf("an age of -1: %v, want ErrCheck", err)
				}
				if err := repo.Create(ctx, &acChecked{Level: -1}); !errors.Is(err, liteorm.ErrCheck) {
					t.Errorf("a level of -1: %v, want ErrCheck", err)
				}
				if err := repo.Create(ctx, &acChecked{Level: 1}); err != nil {
					t.Error(err)
				}
			}

			t.Run("AutoMigrate", func(t *testing.T) {
				start(t)
				if err := orm.AutoMigrate[acChecked](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				enforced(t)
			})
			t.Run("script", func(t *testing.T) {
				start(t)
				up, down, err := orm.GenerateMigration[acChecked](ctx, b.db)
				if err != nil {
					t.Fatal(err)
				}
				m := migrate.New(b.db, migrate.WithLedgerTable("ac_ledger"))
				steps := []migrate.Migration{{Version: 1, Name: "check", Up: up, Down: down}}
				if _, err := m.Up(ctx, steps); err != nil {
					t.Fatalf("%v\n%s", err, up)
				}
				enforced(t)
				if _, err := m.Rollback(ctx, steps); err != nil {
					t.Fatalf("%v\n%s", err, down)
				}
				if ch, err := orm.Diff[acPlain](ctx, b.db); err != nil || !ch.Empty() {
					t.Errorf("after the down script: %+v, %v", ch, err)
				}
			})
			t.Run("dropped column", func(t *testing.T) {
				dropTables(t, b.db, "ac_people")
				if err := orm.AutoMigrate[acChecked](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				up, _, err := orm.GenerateMigration[acPlain](ctx, b.db)
				if err != nil {
					t.Fatal(err)
				}
				for line := range strings.SplitSeq(up, "\n") {
					_, stmt, ok := strings.Cut(line, "destructive (review before applying): ")
					if !ok {
						t.Fatalf("no statement: %s", line)
					}
					if _, err := b.db.Exec(ctx, stmt); err != nil {
						t.Errorf("%s: %v", stmt, err)
					}
				}
				if ch, err := orm.Diff[acPlain](ctx, b.db); err != nil || !ch.Empty() {
					t.Errorf("after the drops: %+v, %v", ch, err)
				}
			})
			t.Run("rows that break it", func(t *testing.T) {
				if b.id == conformance.BackendMariaDB {
					t.Skip("the server doesn't compare the default of the column with its CHECK")
				}
				start(t)
				if err := orm.AutoMigrate[acBroken](ctx, b.db); !errors.Is(err, liteorm.ErrCheck) {
					t.Errorf("AutoMigrate = %v, want ErrCheck", err)
				}
				if ch, err := orm.Diff[acPlain](ctx, b.db); err != nil || !ch.Empty() {
					t.Errorf("after the failure: %+v, %v", ch, err)
				}
			})
			t.Run("a column declared later", func(t *testing.T) {
				if b.id == conformance.BackendMySQL || b.id == conformance.BackendMSSQL {
					t.Skip("the CHECK of a column may name that column alone")
				}
				start(t)
				if err := orm.AutoMigrate[acOrdered](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				since, till := int64(2), int64(1)
				if err := orm.NewRepo[acOrdered](b.db).Create(ctx, &acOrdered{Since: &since, Till: &till}); !errors.Is(err, liteorm.ErrCheck) {
					t.Errorf("since 2 till 1: %v, want ErrCheck", err)
				}
			})
		})
	}
}
