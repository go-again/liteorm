package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
)

type unAccountBare struct {
	ID    int64
	Email *string `gorm:"type:varchar(100)"`
	Org   *string `gorm:"type:varchar(100)"`
	Code  string  `gorm:"type:varchar(100)"`
}

func (unAccountBare) TableName() string { return "un_accounts" }

type unAccount struct {
	ID    int64
	Email *string `gorm:"type:varchar(100);unique"`
	Org   *string `gorm:"type:varchar(100);uniqueIndex:ux_un_org_code"`
	Code  string  `gorm:"type:varchar(100);uniqueIndex:ux_un_org_code"`
}

func (unAccount) TableName() string { return "un_accounts" }

type unSoft struct {
	ID        int64
	Email     *string      `gorm:"type:varchar(100);unique"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (unSoft) TableName() string { return "un_softs" }

// TestUniqueNulls: a unique index admits any number of rows with NULL in its
// key on every backend and still refuses a duplicate value, and the indexes are
// recognised as the model's on the next run.
func TestUniqueNulls(t *testing.T) {
	ctx := context.Background()
	str := func(s string) *string { return &s }
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "un_accounts", "un_softs")
			t.Cleanup(func() { dropTables(t, db, "un_accounts", "un_softs") })
			if err := orm.AutoMigrateAll(ctx, db, []any{unAccount{}, unSoft{}}); err != nil {
				t.Fatal(err)
			}
			accounts := orm.NewRepo[unAccount](db)
			for i, a := range []*unAccount{
				{Code: "a"}, {Code: "a"}, {Code: "b", Email: str("x@y"), Org: str("o")}, {Code: "c", Org: str("o")},
			} {
				if err := accounts.Create(ctx, a); err != nil {
					t.Errorf("row %d: %v", i, err)
				}
			}
			for i, a := range []*unAccount{{Code: "d", Email: str("x@y")}, {Code: "b", Org: str("o")}} {
				if err := accounts.Create(ctx, a); !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("duplicate %d: %v, want a unique violation", i, err)
				}
			}
			softs := orm.NewRepo[unSoft](db)
			for i, a := range []*unSoft{{}, {}, {Email: str("x@y")}} {
				if err := softs.Create(ctx, a); err != nil {
					t.Errorf("soft-delete row %d: %v", i, err)
				}
			}
			if err := softs.Create(ctx, &unSoft{Email: str("x@y")}); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("duplicate live row: %v, want a unique violation", err)
			}

			before := indexNames(t, db, "un_accounts")
			if len(before) != 2 {
				t.Errorf("indexes = %+v, want two", before)
			}
			for _, diff := range []func(context.Context, liteorm.Session) (orm.Changes, error){orm.Diff[unAccount], orm.Diff[unSoft]} {
				if ch, err := diff(ctx, db); err != nil || !ch.Empty() {
					t.Errorf("Diff of a fresh table = %+v, %v", ch, err)
				}
			}
		})
	}
}

// TestUniqueNullsExistingIndex: a unique index over a nullable column, as made
// by hand or by another tool, is a changed index on SQL Server, where it admits
// one NULL only, and on Postgres, where it sorts NULLs last; on the other
// backends it is the model's index.
func TestUniqueNullsExistingIndex(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "un_accounts")
			t.Cleanup(func() { dropTables(t, db, "un_accounts") })
			if err := orm.AutoMigrate[unAccountBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "CREATE UNIQUE INDEX ux_old ON un_accounts (email)", "CREATE UNIQUE INDEX ux_un_org_code ON un_accounts (org, code)")
			want := 0
			if b.id == conformance.BackendMSSQL || b.id == conformance.BackendPostgres {
				want = 2
			}
			ch, err := orm.Diff[unAccount](ctx, db)
			if err != nil || len(ch.ChangedIndexes) != want || len(ch.AddedIndexes)+len(ch.RemovedIndexes) != 0 {
				t.Errorf("Diff = %+v, %v, want %d changed indexes", ch, err, want)
			}
			if err := orm.AutoMigrate[unAccount](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			if ch, err := orm.Diff[unAccount](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff after the replacement = %+v, %v", ch, err)
			}
			for range 2 {
				if err := orm.NewRepo[unAccount](db).Create(ctx, &unAccount{Code: "a"}); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
