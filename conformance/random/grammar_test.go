package random_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
)

type gPlain struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `orm:"kind,size:20"`
	Qty  *int64  `orm:"qty"`
}

func (gPlain) TableName() string { return "g_things" }

type gWhere struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `gorm:"column:kind;size:20;index:ix_g_where,where:qty > 0 AND kind <> 'a b'"`
	Qty  *int64  `gorm:"column:qty;uniqueIndex:ux_g_where,where:kind = 'it''s' OR qty > 2,sort:desc"`
}

func (gWhere) TableName() string { return "g_things" }

type gWhereNull struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `gorm:"column:kind;size:20;uniqueIndex:ux_g_null,where:qty IS NULL"`
	Qty  *int64  `gorm:"column:qty"`
	Gone *int64  `gorm:"column:gone;index:,where:gone IS NULL"`
}

func (gWhereNull) TableName() string { return "g_things" }

type gNumbers struct {
	ID    int64    `orm:"id,pk,noauto"`
	Kind  *string  `orm:"kind,size:20"`
	Qty   *int64   `orm:"qty"`
	Price float64  `gorm:"column:price;precision:10;scale:2;default:1.25"`
	Cost  *float64 `gorm:"column:cost;type:decimal(12,3)"`
	Rate  *float32 `orm:"rate"`
	Big   float64  `orm:"big,default:1e10"`
	Neg   float64  `orm:"neg,default:-0.5"`
	Small *int16   `orm:"small,default:-7"`
	Huge  int64    `orm:"huge,default:9223372036854775807"`
}

func (gNumbers) TableName() string { return "g_things" }

type gTimes struct {
	ID   int64      `orm:"id,pk,noauto"`
	Kind *string    `orm:"kind,size:20"`
	Qty  *int64     `orm:"qty"`
	At3  *time.Time `gorm:"column:at3;precision:3"`
	At0  *time.Time `gorm:"column:at0;precision:0"`
	Day  *time.Time `orm:"day,type:date"`
}

func (gTimes) TableName() string { return "g_things" }

// gExpr has defaults that the database computes.
type gExpr struct {
	ID    int64      `orm:"id,pk,noauto"`
	Kind  *string    `orm:"kind,size:20"`
	Qty   *int64     `orm:"qty"`
	Sum   int64      `orm:"total,default:(1 + 2)"`
	Lower string     `orm:"low,size:20,default:(lower('ABC'))"`
	At    *time.Time `orm:"at,default:(CURRENT_TIMESTAMP)"`
}

func (gExpr) TableName() string { return "g_things" }

type gTexts struct {
	ID    int64   `orm:"id,pk,noauto"`
	Kind  *string `orm:"kind,size:20"`
	Qty   *int64  `orm:"qty"`
	Empty string  `orm:"empty,size:20,default:''"`
	Back  string  `gorm:"column:back;size:20;default:'a\\b'"`
	Marks string  `orm:"marks,size:40,default:'-- ? $1 :x; /* ''q'' \"d\"'"`
	Uni   string  `orm:"uni,size:20,default:'é日'"`
	Null  *string `orm:"nul,size:20,default:NULL"`
	Num   string  `orm:"num,size:20,default:'007'"`
	On    bool    `orm:"is_on,default:true"`
	Code  *string `orm:"code,type:char(5)"`
	Var   *string `orm:"var,type:varchar(30)"`
}

func (gTexts) TableName() string { return "g_things" }

type gChecks struct {
	ID    int64   `orm:"id,pk,noauto"`
	Kind  *string `orm:"kind,size:20"`
	Qty   *int64  `orm:"qty"`
	State *string `gorm:"column:state;size:20;check:state IN ('a','b c','it''s')"`
	Span  *int64  `gorm:"column:span;check:span BETWEEN 0 AND 10 OR span = 99"`
}

func (gChecks) TableName() string { return "g_things" }

type gOrders struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `orm:"kind,size:20,index:ix_g_pair:2:desc,uniqueindex:ux_g_rev:2"`
	Qty  *int64  `orm:"qty,index:ix_g_pair:1,index::desc,uniqueindex:ux_g_rev:1:desc"`
}

func (gOrders) TableName() string { return "g_things" }

type gPrefix struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `orm:"kind,size:20,index::length=5"`
	Qty  *int64  `orm:"qty"`
	Body *string `orm:"body,size:max,index::length=30"`
}

func (gPrefix) TableName() string { return "g_things" }

type gQuoted struct {
	ID    int64   `orm:"id,pk,noauto"`
	Kind  *string `orm:"kind,size:20"`
	Qty   *int64  `orm:"qty"`
	Order *int64  `orm:"order,index,default:1"`
	Space *int64  `orm:"a b,unique"`
	Dash  *int64  `orm:"x-y,index:ix g-dash"`
	Brack *int64  `orm:"br]k,index"`
	Upper *int64  `orm:"MixedCase,index"`
	Uni   *int64  `orm:"größe,index"`
}

func (gQuoted) TableName() string { return "g_things" }

// The names are 62 characters long, and alike but for their ends.
type gLong struct {
	ID   int64   `orm:"id,pk,noauto"`
	Kind *string `orm:"kind,size:20"`
	Qty  *int64  `orm:"qty"`
	A    *int64  `orm:"a_very_long_name_of_a_column_that_is_close_to_the_limit_of_it_1,index"`
	B    *int64  `orm:"a_very_long_name_of_a_column_that_is_close_to_the_limit_of_it_2,index"`
	C    *int64  `orm:"a_very_long_name_of_a_column_that_is_close_to_the_limit_of_it_3,unique"`
	D    *int64  `orm:"a_very_long_name_of_a_column_that_is_close_to_the_limit_of_it_4,unique"`
}

func (gLong) TableName() string { return "g_things" }

type gDeleted struct {
	ID      int64      `orm:"id,pk,noauto"`
	Kind    *string    `orm:"kind,size:20,unique"`
	Qty     *int64     `orm:"qty,uniqueindex::includedeleted"`
	Deleted *time.Time `orm:"deleted_at,softdelete"`
}

func (gDeleted) TableName() string { return "g_things" }

type grammarCase struct {
	name  string
	model people
}

var grammarCases = []grammarCase{
	{"where", peopleOf[gWhere]()}, {"where null", peopleOf[gWhereNull]()}, {"numbers", peopleOf[gNumbers]()}, {"times", peopleOf[gTimes]()},
	{"expressions", peopleOf[gExpr]()}, {"texts", peopleOf[gTexts]()}, {"checks", peopleOf[gChecks]()}, {"orders", peopleOf[gOrders]()}, {"prefix", peopleOf[gPrefix]()},
	{"quoted", peopleOf[gQuoted]()}, {"long", peopleOf[gLong]()}, {"deleted", peopleOf[gDeleted]()},
}

// refusedBy tells of SQL Server, which has no OR in the predicate of an index, and indexes no
// text without a limit.
func (c grammarCase) refusedBy(tr *traits) bool {
	return tr.name == "mssql" && (c.name == "where" || c.name == "prefix")
}

// TestGrammar adds to a table with a row what one kind of option asks for: the table is then
// what a new one is, by the catalog of the database, Diff is empty, nothing is left to run,
// and a generated script, up, down and up, comes to the same.
func TestGrammar(t *testing.T) {
	ctx := context.Background()
	plain := peopleOf[gPlain]()
	for _, tg := range targets(t) {
		ddl := &ddlObserver{}
		db, err := tg.open(ctx, time.Now, liteorm.WithObserver(ddl))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, c := range grammarCases {
			t.Run(tg.traits.name+"/"+c.name, func(t *testing.T) {
				if c.refusedBy(&tg.traits) {
					t.Skip("the server refuses the index")
				}
				look := func() catalog {
					t.Helper()
					got, err := readCatalog(ctx, db, &tg.traits)
					if err != nil {
						t.Fatal(err)
					}
					delete(got, "w_ledger")
					return got
				}
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				start := func() {
					t.Helper()
					must(wipe(ctx, db, &tg.traits))
					must(plain.sync(ctx, db))
					must(plain.create(ctx, db, &gPlain{ID: 1}))
				}
				settled := func(what string) {
					t.Helper()
					if ch, err := c.model.diff(ctx, db); err != nil || !ch.Empty() {
						t.Errorf("%s: Diff: %s, %v", what, summary(ch), err)
					}
					up, _, err := c.model.generate(ctx, db)
					if err != nil || runs(up) {
						t.Errorf("%s: GenerateMigration: %v\n%s", what, err, up)
					}
					ddl.stmts = nil
					if err := c.model.sync(ctx, db); err != nil || len(ddl.stmts) > 0 {
						t.Errorf("%s: a second AutoMigrate ran %q: %v", what, ddl.stmts, err)
					}
				}
				must(wipe(ctx, db, &tg.traits))
				if err := c.model.sync(ctx, db); err != nil {
					if errors.Is(err, errors.ErrUnsupported) {
						t.Skip(err)
					}
					t.Fatal(err)
				}
				want := look()
				settled("new")
				same := func(what string) {
					t.Helper()
					if d := want.difference(look()); len(d) > 0 {
						t.Errorf("%s, it differs from a new table:\n  %s", what, strings.Join(d, "\n  "))
					}
				}
				start()
				if err := c.model.sync(ctx, db); err != nil {
					if c.name == "expressions" && tg.traits.name == "sqlite" {
						t.Skip("SQLite adds no column with a default that is no constant")
					}
					t.Fatalf("AutoMigrate of the old table: %v", err)
				}
				same("after AutoMigrate")
				settled("after AutoMigrate")

				start()
				before := look()
				up, down, err := c.model.generate(ctx, db)
				must(err)
				runner := migrate.New(db, migrate.WithLedgerTable("w_ledger"))
				migs := []migrate.Migration{{Version: 1, Name: "thing", Up: up, Down: down}}
				if _, err := runner.Up(ctx, migs); err != nil {
					t.Fatalf("the up script: %v\n%s", err, up)
				}
				same("after the up script")
				if _, err := runner.Rollback(ctx, migs); err != nil {
					t.Fatalf("the down script: %v\n%s", err, down)
				}
				if d := before.difference(look()); len(d) > 0 {
					t.Errorf("after the down script:\n  %s\n%s", strings.Join(d, "\n  "), down)
				}
				_, err = runner.Up(ctx, migs)
				must(err)
				same("after up, down and up")
				settled("after the script")
			})
		}
	}
}
