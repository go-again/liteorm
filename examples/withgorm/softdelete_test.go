package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"gorm.io/gorm"
	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models carry gorm.DeletedAt as GORM has it, without an option for LiteORM.
type (
	sdAccount struct {
		gorm.Model
		Name  string     `gorm:"uniqueIndex"`
		Notes []sdRemark `gorm:"foreignKey:AccountID"`
	}
	sdRemark struct {
		ID        uint
		AccountID uint
		Text      string
		Gone      *gorm.DeletedAt `gorm:"column:removed_at;index"`
	}
	sdBase struct {
		DeletedAt gorm.DeletedAt
	}
	sdPrefixed struct {
		ID   uint
		Base sdBase `gorm:"embedded;embeddedPrefix:b_"`
	}
	sdOff struct {
		ID        uint
		DeletedAt gorm.DeletedAt `gorm:"softDelete:false"`
	}
)

func (sdAccount) TableName() string { return "withgorm_sd_accounts" }
func (sdRemark) TableName() string  { return "withgorm_sd_remarks" }

func TestGormDeletedAtSchema(t *testing.T) {
	for _, naming := range []orm.NamingStrategy{orm.NativeNaming, orm.NativePluralNaming, orm.GormNaming} {
		t.Run(naming.String(), func(t *testing.T) {
			orm.UseNamingStrategy(naming)
			t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
			for want, model := range map[string]any{"deleted_at": sdAccount{}, "removed_at": sdRemark{}, "b_deleted_at": sdPrefixed{}, "": sdOff{}} {
				s, err := orm.SchemaOfType(reflect.TypeOf(model))
				if err != nil {
					t.Fatal(err)
				}
				got := ""
				if s.SoftDelete != nil {
					got = s.SoftDelete.Column
				}
				if got != want {
					t.Errorf("%T: soft-delete column %q, want %q", model, got, want)
				}
			}
		})
	}
}

// Both libraries see the same rows as live and as deleted, whichever of them deletes.
func TestGormDeletedAtShared(t *testing.T) {
	ctx := context.Background()
	t.Run("sqlite", func(t *testing.T) {
		db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		shareDeletedRows(ctx, t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("LITEORM_PG_DSN")
		if dsn == "" {
			t.Skip("set LITEORM_PG_DSN to run on Postgres")
		}
		db, err := postgres.Open(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		shareDeletedRows(ctx, t, db)
	})
}

func shareDeletedRows(ctx context.Context, t *testing.T, db *liteorm.DB) {
	t.Cleanup(func() { _ = db.Close() })
	g, err := openGORM(db)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = g.Migrator().DropTable(&sdRemark{}, &sdAccount{}) })
	must(g.AutoMigrate(&sdAccount{}, &sdRemark{}))
	accounts, remarks := orm.NewRepo[sdAccount](db), orm.NewRepo[sdRemark](db)
	rows := make([]*sdAccount, 4)
	for i, name := range []string{"kept", "by gorm", "by liteorm", "by condition"} {
		rows[i] = &sdAccount{Name: name}
		must(accounts.Create(ctx, rows[i]))
		for _, text := range []string{"kept", "deleted"} {
			r := &sdRemark{AccountID: rows[i].ID, Text: text}
			must(remarks.Create(ctx, r))
			if text == "deleted" {
				must(remarks.Delete(ctx, r))
			}
		}
	}
	must(g.Delete(rows[1]).Error)
	must(accounts.Delete(ctx, rows[2]))
	if !rows[2].DeletedAt.Valid {
		t.Error("Delete left DeletedAt of the struct unset")
	}
	if n, err := accounts.Where("name = ?", "by condition").DeleteMatching(ctx); n != 1 || err != nil {
		t.Errorf("DeleteMatching = %d, %v; want 1", n, err)
	}

	names := func(as []sdAccount) []string {
		out := make([]string, len(as))
		for i, a := range as {
			out[i] = a.Name
		}
		slices.Sort(out)
		return out
	}
	check := func(what string, want ...string) {
		t.Helper()
		var fromGORM []sdAccount
		must(g.Preload("Notes").Find(&fromGORM).Error)
		live, err := accounts.Preload("Notes").Find(ctx)
		must(err)
		if a, b := names(fromGORM), names(live); !slices.Equal(a, want) || !slices.Equal(b, want) {
			t.Errorf("%s: gorm finds %q and orm %q, want %q", what, a, b, want)
		}
		for _, as := range [][]sdAccount{fromGORM, live} {
			for _, a := range as {
				if len(a.Notes) != 1 || a.Notes[0].Text != "kept" {
					t.Errorf("%s: notes of %s = %+v, want the live one", what, a.Name, a.Notes)
				}
			}
		}
		var all int64
		must(g.Unscoped().Model(&sdAccount{}).Count(&all).Error)
		if n, err := accounts.IncludeDeleted().Count(ctx); n != 4 || all != 4 || err != nil {
			t.Errorf("%s: gorm counts %d rows and orm %d, %v; want 4", what, all, n, err)
		}
	}
	check("after the deletes", "kept")
	if n, err := accounts.OnlyDeleted().Count(ctx); n != 3 || err != nil {
		t.Errorf("OnlyDeleted counts %d, %v; want 3", n, err)
	}
	must(accounts.Restore(ctx, rows[1]))
	check("after Restore", "by gorm", "kept")
	_, err = query.Delete[sdRemark](db).Where("account_id = ?", rows[2].ID).Exec(ctx) // the foreign key would refuse the next line
	must(err)
	must(accounts.ForceDelete(ctx, rows[2]))
	if n, _ := accounts.IncludeDeleted().Count(ctx); n != 3 {
		t.Errorf("%d rows after ForceDelete, want 3", n)
	}

	// The table is as gorm made it: its unique index covers the deleted rows.
	must(orm.AutoMigrateAll(ctx, db, []any{sdAccount{}, sdRemark{}}))
	if err := accounts.Create(ctx, &sdAccount{Name: "by condition"}); !liteorm.IsUniqueViolation(err) {
		t.Errorf("the name of a deleted row: %v, want a unique violation", err)
	}
	must(orm.AutoMigrate[sdAccount](ctx, db, orm.WithReplaceChangedIndexes()))
	if err := accounts.Create(ctx, &sdAccount{Name: "by condition"}); err != nil {
		t.Errorf("the name of a deleted row, with the index over live rows: %v", err)
	}
}
