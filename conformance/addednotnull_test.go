package conformance_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

type anPlain struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (anPlain) TableName() string { return "an_people" }

type anGrown struct {
	ID    int64
	Name  string  `orm:"name,size:40"`
	Level int64   `orm:"level,notnull,default:3"`
	Kind  *string `orm:"kind,notnull,size:20,default:staff"`
	Ready bool    `orm:"ready,notnull,default:true"`
	Late  *int64  `orm:"late,notnull"`
	None  *int64  `orm:"none,notnull,default:null"`
}

func (anGrown) TableName() string { return "an_people" }

// TestAddedColumnNotNull: a column with notnull and a default that AutoMigrate or a generated
// script adds to a table with rows is NOT NULL, as in a new table. One without a default is
// nullable, since those rows have no value for it.
func TestAddedColumnNotNull(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, "an_people") })
			for name, grow := range map[string]func() error{
				"AutoMigrate": func() error { return orm.AutoMigrate[anGrown](ctx, b.db) },
				"GenerateMigration": func() error {
					up, _, err := orm.GenerateMigration[anGrown](ctx, b.db)
					runLines(t, b.db, up)
					return err
				},
			} {
				t.Run(name, func(t *testing.T) {
					dropTables(t, b.db, "an_people")
					if err := orm.AutoMigrate[anPlain](ctx, b.db); err != nil {
						t.Fatal(err)
					}
					if err := orm.NewRepo[anPlain](b.db).Create(ctx, &anPlain{Name: "before"}); err != nil {
						t.Fatal(err)
					}
					if err := grow(); err != nil {
						t.Fatal(err)
					}
					cols, err := orm.IntrospectColumns(ctx, b.db, "an_people")
					if err != nil {
						t.Fatal(err)
					}
					want := map[string]bool{"level": true, "kind": true, "ready": true, "late": false, "none": false}
					for _, c := range cols {
						if notNull, added := want[c.Name]; added && c.NotNull != notNull {
							t.Errorf("column %s: NOT NULL is %v, want %v", c.Name, c.NotNull, notNull)
						}
					}
					rows, err := orm.NewRepo[anGrown](b.db).Find(ctx)
					if err != nil || len(rows) != 1 {
						t.Fatalf("%d rows, %v", len(rows), err)
					}
					if r := rows[0]; r.Level != 3 || r.Kind == nil || *r.Kind != "staff" || !r.Ready || r.Late != nil || r.None != nil {
						t.Errorf("the row that existed: %+v", r)
					}
					late := int64(1)
					if err := orm.NewRepo[anGrown](b.db).UpdateOnly(ctx, &anGrown{ID: rows[0].ID, Late: &late}, "kind"); !errors.Is(err, liteorm.ErrNotNull) {
						t.Errorf("writing NULL to kind: %v, want ErrNotNull", err)
					}
					if err := orm.AutoMigrate[anGrown](ctx, b.db); err != nil {
						t.Errorf("the second run: %v", err)
					}
					if err := orm.NewRepo[anPlain](b.db).Create(ctx, &anPlain{Name: "old program"}); err != nil {
						t.Errorf("an insert that doesn't name the columns: %v", err)
					}
				})
			}
		})
	}
}

// runLines runs each statement of a generated script, which has one on a line.
func runLines(t *testing.T, db *liteorm.DB, script string) {
	t.Helper()
	for line := range strings.SplitSeq(script, "\n") {
		if line != "" && !strings.HasPrefix(line, "--") {
			mustExec(t, db, strings.TrimSuffix(line, ";"))
		}
	}
}
