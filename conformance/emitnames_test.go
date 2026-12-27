package conformance_test

import (
	"context"
	"os"
	"testing"

	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

const oddTable = "od;d ' -- \"t\" `x` [y] /* $$ #"

type oddNamesBefore struct {
	ID    int64
	First string `orm:"a;b,size:40"`
}

func (oddNamesBefore) TableName() string { return oddTable }

type oddNames struct {
	ID        int64
	First     string  `orm:"a;b,size:40,index"`
	Quote     string  `orm:"it's,size:40,default:x;y,uniqueIndex:u;1 ]-- '/*"`
	Dashes    string  `orm:"-- c,size:40,default:q"`
	Comment   string  `orm:"/* d,size:40,default:q"`
	Dollars   string  `orm:"$a$,size:40,default:q"`
	Hash      string  `orm:"#g,size:40,default:q"`
	Double    string  `orm:"h\" -- '/*,size:40,default:q"`
	Backtick  string  "orm:\"i` -- '/*,size:40,default:q\""
	Bracket   string  `orm:"j] -- '/*,size:40,default:q"`
	Open      string  `orm:"[k,size:40,default:q"`
	Go        string  `orm:"GO,size:40,default:q"`
	Backslash string  `orm:"a\\,size:40,default:q"`
	Mark      string  `orm:"?,size:40,default:q"`
	Keyword   *string `orm:"select,size:40"`
}

func (oddNames) TableName() string { return oddTable }

// TestEmitMigrationOddNames: a generated migration for a table, columns and indexes with
// quotes, comment signs and semicolons in their names goes through its files and the runner,
// up and down, and keeps the row.
func TestEmitMigrationOddNames(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				dropTables(t, b.db, string(b.db.Dialect().QuoteIdent(nil, oddTable)), "odd_ledger")
			}
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[oddNamesBefore](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[oddNamesBefore](b.db).Create(ctx, &oddNamesBefore{First: "row"}); err != nil {
				t.Fatal(err)
			}
			up, down, err := orm.GenerateMigration[oddNames](ctx, b.db)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if _, _, err := migrate.WritePair(dir, 1, "names", up, down); err != nil {
				t.Fatal(err)
			}
			migs, err := migrate.Load(os.DirFS(dir))
			if err != nil {
				t.Fatal(err)
			}
			m := migrate.New(b.db, migrate.WithLedgerTable("odd_ledger"))
			if _, err := m.Up(ctx, migs); err != nil {
				t.Fatalf("up: %v\n%s", err, up)
			}
			if ch, err := orm.Diff[oddNames](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff after up = %+v, %v; want none", ch, err)
			}
			if rows, err := query.Select[oddNames](b.db).All(ctx); err != nil || len(rows) != 1 || rows[0].First != "row" || rows[0].Quote != "x;y" || rows[0].Bracket != "q" {
				t.Errorf("rows after up = %+v, %v", rows, err)
			}
			if _, err := m.Rollback(ctx, migs); err != nil {
				t.Fatalf("down: %v\n%s", err, down)
			}
			if ch, err := orm.Diff[oddNamesBefore](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff after down = %+v, %v; want none", ch, err)
			}
			if rows, err := query.Select[oddNamesBefore](b.db).All(ctx); err != nil || len(rows) != 1 || rows[0].First != "row" {
				t.Errorf("rows after down = %+v, %v", rows, err)
			}
		})
	}
}
