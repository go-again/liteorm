package conformance_test

import (
	"context"
	"os"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type slpBare struct{ ID int64 }

func (slpBare) TableName() string { return `slp\item` }

type slpItem struct {
	ID       int64
	Note     string
	Path     string `gorm:"default:C:\\new\\'dir'"`
	Trailing string `gorm:"default:a\\"`
	Quote    string `gorm:"default:it's"`
	Kind     string `gorm:"index"`
}

func (slpItem) TableName() string { return `slp\item` }

// TestPostgresStringLiteralSetting: a string default, and a table name, that
// holds a backslash means the same whether the server reads a backslash in a
// plain string literal as itself (standard_conforming_strings on, the default)
// or as an escape character.
func TestPostgresStringLiteralSetting(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres string literal test")
	}
	ctx := context.Background()
	for _, setting := range []string{"on", "off"} {
		if setting == "off" && strings.Contains(dsn, "simple_protocol") {
			continue // pgx refuses every statement with arguments then
		}
		sep := " " // a keyword/value DSN
		if strings.Contains(dsn, "://") {
			sep = "?"
			if strings.Contains(dsn, "?") {
				sep = "&"
			}
		}
		db, err := postgres.Open(ctx, dsn+sep+"standard_conforming_strings="+setting)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		for path, provision := range map[string]func(*testing.T, *liteorm.DB){
			"CreateTable": func(*testing.T, *liteorm.DB) {},
			"AddColumn": func(t *testing.T, db *liteorm.DB) {
				if err := orm.AutoMigrate[slpBare](ctx, db); err != nil {
					t.Fatalf("AutoMigrate of the table without the columns: %v", err)
				}
			},
			"GenerateMigration": func(t *testing.T, db *liteorm.DB) {
				if err := orm.AutoMigrate[slpBare](ctx, db); err != nil {
					t.Fatalf("AutoMigrate of the table without the columns: %v", err)
				}
				up, _, err := orm.GenerateMigration[slpItem](ctx, db)
				if err != nil {
					t.Fatalf("GenerateMigration: %v", err)
				}
				runMigrationSQL(t, db, up)
			},
		} {
			t.Run(setting+"/"+path, func(t *testing.T) {
				var got string
				if err := db.QueryRowContext(ctx, "SHOW standard_conforming_strings").Scan(&got); err != nil || got != setting {
					t.Fatalf("standard_conforming_strings = %q, %v; want %s", got, err, setting)
				}
				dropTables(t, db, `"slp\item"`)
				t.Cleanup(func() { dropTables(t, db, `"slp\item"`) })
				provision(t, db)
				for _, run := range []string{"first", "second"} {
					if err := orm.AutoMigrate[slpItem](ctx, db); err != nil {
						t.Fatalf("%s AutoMigrate: %v", run, err)
					}
				}
				if ch, err := orm.Diff[slpItem](ctx, db); err != nil || !ch.Empty() {
					t.Errorf("Diff after AutoMigrate = %+v, %v; want no changes", ch, err)
				}
				execAll(t, db, `INSERT INTO "slp\item" (note, kind) VALUES ('n', 'k')`)
				row, err := query.Select[slpItem](db).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				want := slpItem{ID: row.ID, Note: "n", Path: `C:\new\'dir'`, Trailing: `a\`, Quote: "it's", Kind: "k"}
				if row != want {
					t.Errorf("row = %+v\nwant  %+v", row, want)
				}
			})
		}
	}
}
