package conformance

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/orm"
)

// cfListener is a GORM-tagged model: its columns get GORM's names (tls_mode,
// lb_policy) under the default naming strategy.
type cfListener struct {
	ID       int64
	TLSMode  string `gorm:"not null;default:''"`
	LBPolicy string `gorm:"not null;default:''"`
}

func (cfListener) TableName() string { return "cf_listeners" }

// cfListenerNative is the same table modeled without tags: native naming gives
// tlsmode, the other naming of an existing column.
type cfListenerNative struct {
	ID      int64
	TLSMode string
	Port    int
}

func (cfListenerNative) TableName() string { return "cf_listeners" }

// gormNamesAndCollision checks that a GORM-tagged model round-trips through
// GORM's column names, and that AutoMigrate refuses to add a column whose name
// is another naming of an existing one, before running any DDL.
func gormNamesAndCollision(t *testing.T, b Backend) {
	ctx := context.Background()
	db, err := b.Open()
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS cf_listeners"); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[cfListener](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	columns := func() []string {
		cols, err := orm.IntrospectColumns(ctx, db, "cf_listeners")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range cols {
			out = append(out, strings.ToLower(c.Name))
		}
		slices.Sort(out)
		return out
	}
	if got := columns(); !slices.Equal(got, []string{"id", "lb_policy", "tls_mode"}) {
		t.Fatalf("columns on %s = %v, want GORM's names", b.Name, got)
	}
	repo := orm.NewRepo[cfListener](db)
	if err := repo.Create(ctx, &cfListener{TLSMode: "auto", LBPolicy: "rr"}); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[cfListener](ctx, db); err != nil {
		t.Fatalf("re-run automigrate: %v", err)
	}

	err = orm.AutoMigrate[cfListenerNative](ctx, db)
	if err == nil || !strings.Contains(err.Error(), `but the table has "tls_mode"`) {
		t.Fatalf("automigrate of the native model on %s = %v, want a naming collision", b.Name, err)
	}
	if got := columns(); !slices.Equal(got, []string{"id", "lb_policy", "tls_mode"}) {
		t.Fatalf("columns on %s after the refused migration = %v, want unchanged (no port column either)", b.Name, got)
	}
	got, err := repo.Find(ctx)
	if err != nil || len(got) != 1 || got[0].TLSMode != "auto" {
		t.Fatalf("find on %s = %+v, %v", b.Name, got, err)
	}
}
