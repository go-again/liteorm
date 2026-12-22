package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type sdBare struct{ ID int64 }

func (sdBare) TableName() string { return "sd_items" }

type sdItem struct {
	ID       int64
	Note     string `gorm:"type:varchar(50)"`
	Middle   string `gorm:"type:varchar(50);default:a\\b"`
	Trailing string `gorm:"type:varchar(50);default:a\\"`
	Quote    string `gorm:"type:varchar(50);default:it's"`
	Both     string `gorm:"type:varchar(50);default:\\'"`
	Accent   string `gorm:"type:varchar(50);default:größe"`
}

func (sdItem) TableName() string { return "sd_items" }

// TestStringDefaults: a string default reaches the row exactly as written in
// the tag, from CREATE TABLE and from ADD COLUMN.
func TestStringDefaults(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		for _, path := range []string{"CreateTable", "AddColumn"} {
			t.Run(string(b.id)+"/"+path, func(t *testing.T) {
				dropTables(t, b.db, "sd_items")
				t.Cleanup(func() { dropTables(t, b.db, "sd_items") })
				if path == "AddColumn" {
					if err := orm.AutoMigrate[sdBare](ctx, b.db); err != nil {
						t.Fatal(err)
					}
				}
				if err := orm.AutoMigrate[sdItem](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				execAll(t, b.db, "INSERT INTO sd_items (note) VALUES ('n')")
				got, err := query.Select[sdItem](b.db).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				want := sdItem{ID: got.ID, Note: "n", Middle: `a\b`, Trailing: `a\`, Quote: "it's", Both: `\'`, Accent: "größe"}
				if got != want {
					t.Errorf("row = %+v\nwant  %+v", got, want)
				}
			})
		}
	}
}
