package conformance_test

import (
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type nkCode struct {
	Code string `orm:"code,pk,size:20"`
	Name string `orm:"name,size:20"`
}

func (nkCode) TableName() string { return "nk_codes" }

type nkPair struct {
	Region string `orm:"region,pk,size:20"`
	Number int64  `orm:"number,pk,noauto"`
	Name   string `orm:"name,size:20"`
}

func (nkPair) TableName() string { return "nk_pairs" }

// TestNullKeyRefused: a key that the program assigns can't be NULL, on SQLite either, where a
// primary key can hold one unless its table says otherwise. A table that is there already
// keeps its definition.
func TestNullKeyRefused(t *testing.T) {
	ctx := t.Context()
	name := query.Col[string]("name")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "nk_codes", "nk_pairs")
			t.Cleanup(func() { dropTables(t, b.db, "nk_codes", "nk_pairs") })
			if err := orm.AutoMigrate[nkCode](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[nkPair](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[nkCode](b.db).Create(ctx, &nkCode{Code: "a", Name: "first"}); err != nil {
				t.Fatal(err)
			}
			codes := func() *query.SelectBuilder[nkCode] { return query.Select[nkCode](b.db) }
			_, err := query.InsertFrom[nkPair](b.db, codes()).Set(name.ToExpr("?", name), query.Col[string]("region").To("x")).Exec(ctx)
			if !errors.Is(err, liteorm.ErrNotNull) {
				t.Errorf("a key of two columns, one left out: %v, want ErrNotNull", err)
			}
			for _, stmt := range []string{"INSERT INTO nk_codes (name) VALUES ('second')", "INSERT INTO nk_codes (code, name) VALUES (NULL, 'third')", "UPDATE nk_codes SET code = NULL"} {
				if _, err := b.db.ExecContext(ctx, stmt); !errors.Is(err, liteorm.ErrNotNull) {
					t.Errorf("%s: %v, want ErrNotNull", stmt, err)
				}
			}
			if rows, err := codes().All(ctx); err != nil || len(rows) != 1 {
				t.Errorf("the table has %v, %v; want one row", rows, err)
			}
		})
	}
	t.Run("a table that is there already", func(t *testing.T) {
		db := liveBackends(t)[0].db // SQLite
		const old = `CREATE TABLE nk_codes (code TEXT PRIMARY KEY, name TEXT)`
		dropTables(t, db, "nk_codes")
		t.Cleanup(func() { dropTables(t, db, "nk_codes") })
		execAll(t, db, old)
		if d, err := orm.Diff[nkCode](ctx, db); err != nil || !d.Empty() {
			t.Errorf("Diff: %+v, %v; want nothing", d, err)
		}
		if err := orm.AutoMigrate[nkCode](ctx, db); err != nil {
			t.Fatal(err)
		}
		if ddl, err := query.Raw[struct{ SQL string }](ctx, db, "SELECT sql FROM sqlite_master WHERE name = 'nk_codes'"); err != nil || len(ddl) != 1 || ddl[0].SQL != old {
			t.Errorf("AutoMigrate made it %q, %v", ddl, err)
		}
	})
}
