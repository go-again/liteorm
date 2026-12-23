package conformance_test

import (
	"context"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type shelfTag struct {
	ID   int64
	Name string `orm:"name,type:varchar(50)"`
}

func (shelfTag) TableName() string { return "strict_tags" }

type shelfBook struct {
	ID      int64
	ShelfID int64
	Title   string `orm:"title,type:varchar(50)"`
}

func (shelfBook) TableName() string { return "strict_books" }

type shelf struct {
	ID    int64
	Name  string      `orm:"name,type:varchar(50)"`
	Pin   string      `orm:"pin,type:varchar(50),writeonly"`
	Books []shelfBook `orm:"fk:shelf_id"`
	Tags  []shelfTag  `orm:"m2m:strict_shelf_tags"`
}

func (shelf) TableName() string { return "strict_shelves" }

// TestStrictScanAllBackends: with strict scanning a raw read fails on a result
// column without a field and on a field without a column, on the DB, in a
// transaction and on a pinned connection; without it both pass. The reads the
// front-ends build match their model either way.
func TestStrictScanAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, strict := range []bool{false, true} {
		for _, b := range singleConnBackends(t, liteorm.WithStrictScan(strict)) {
			name := string(b.id)
			if strict {
				name += "/strict"
			}
			t.Run(name, func(t *testing.T) {
				db := b.db
				tables := []string{"strict_shelf_tags", "strict_books", "strict_tags", "strict_shelves"}
				dropTables(t, db, tables...)
				t.Cleanup(func() { dropTables(t, db, tables...) })
				if err := orm.AutoMigrateAll(ctx, db, []any{shelf{}, shelfBook{}, shelfTag{}}); err != nil {
					t.Fatal(err)
				}
				s, tag := shelf{Name: "a", Pin: "p"}, shelfTag{Name: "t"}
				if err := orm.NewRepo[shelf](db).Create(ctx, &s); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[shelfTag](db).Create(ctx, &tag); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[shelfBook](db).Create(ctx, &shelfBook{ShelfID: s.ID, Title: "b"}); err != nil {
					t.Fatal(err)
				}
				if err := orm.Attach(ctx, db, "Tags", &s, &tag); err != nil {
					t.Fatal(err)
				}

				raw := func(t *testing.T, sess liteorm.Session) {
					t.Helper()
					for q, want := range map[string]string{
						"SELECT id, name FROM strict_shelves":                    "",
						"SELECT id, name, 1 AS extra FROM strict_shelves":        `result column "extra"`,
						"SELECT id FROM strict_shelves":                          `field Name ("name")`,
						"SELECT id FROM strict_shelves WHERE 1 = 0":              `field Name ("name")`,
						"SELECT id, name AS label FROM strict_shelves":           `field Name ("name")`,
						"SELECT id, name, pin FROM strict_shelves WHERE id <> 0": `result column "pin"`,
					} {
						_, err := query.Raw[shelf](ctx, sess, q)
						if !strict || want == "" {
							if err != nil {
								t.Errorf("%s: %v", q, err)
							}
						} else if err == nil || !strings.Contains(err.Error(), want) {
							t.Errorf("%s: %v; want an error naming %s", q, err, want)
						}
					}
				}
				raw(t, db)
				if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					raw(t, tx)
					sp, err := tx.Begin(ctx)
					if err != nil {
						return err
					}
					raw(t, sp)
					return sp.Commit(ctx)
				}); err != nil {
					t.Error(err)
				}
				if err := db.RunPinned(ctx, func(p *liteorm.DB) error { raw(t, p); return nil }); err != nil {
					t.Error(err)
				}

				if got, err := query.Select[shelf](db).Join("JOIN strict_books ON strict_books.shelf_id = strict_shelves.id").All(ctx); err != nil || len(got) != 1 {
					t.Errorf("joined Select = %+v, %v", got, err)
				}
				if got, err := query.Select[shelf](db).Project("id").All(ctx); err != nil || len(got) != 1 || got[0].ID != s.ID {
					t.Errorf("Select of one projected column = %+v, %v", got, err)
				}
				if _, err := query.Raw[int64](ctx, db, "SELECT id FROM strict_shelves"); err != nil {
					t.Errorf("Raw of a scalar: %v", err)
				}
				if f := db.Dialect().Features(); f.Has(dialect.FeatReturning) || f.Has(dialect.FeatOutput) {
					if got, err := query.Update[shelf](db).Set(query.Col[string]("name").ToExpr("'z'")).Where("id = ?", s.ID).Returning(ctx); err != nil || len(got) != 1 {
						t.Errorf("Returning = %+v, %v", got, err)
					}
				}
				shelves, err := orm.NewRepo[shelf](db).Find(ctx)
				if err != nil || len(shelves) != 1 {
					t.Fatalf("orm Find = %+v, %v", shelves, err)
				}
				if err := orm.Load[shelf, shelfBook](ctx, db, shelves, "Books"); err != nil || len(shelves[0].Books) != 1 {
					t.Errorf("Load has-many = %+v, %v", shelves, err)
				}
				if err := orm.LoadPath(ctx, db, shelves, "Tags"); err != nil || len(shelves[0].Tags) != 1 {
					t.Errorf("Load many-to-many = %+v, %v", shelves, err)
				}
			})
		}
	}
}
