package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ucItem lives in a table named as Postgres names the row from before an UPDATE.
type ucItem struct {
	ID     int64
	Name   string    `orm:"name,type:varchar(50)"`
	Tags   []string  `orm:"tags,codec:json"`
	Qty    int64     `orm:"qty"`
	Note   *string   `orm:"note"`
	Secret string    `orm:"secret,writeonly"`
	At     time.Time `orm:"at"`
}

func (ucItem) TableName() string { return "old" }

// TestUpdateChangesAllBackends: an UPDATE returns each changed row before and
// after it on a backend that can, through codecs, declared types and strict
// scanning, and beside an enabled trigger; elsewhere it is refused and writes
// nothing.
func TestUpdateChangesAllBackends(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, b := range singleConnBackends(t, liteorm.WithStrictScan(true)) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "old")
			t.Cleanup(func() { dropTables(t, db, "old") })
			if err := orm.AutoMigrate[ucItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			note := "n"
			var ids []int64
			for i := range 3 {
				it := ucItem{Name: "Zoë", Tags: []string{"x"}, Qty: int64(i), Note: &note, Secret: "s", At: at}
				if err := orm.NewRepo[ucItem](db).Create(ctx, &it); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, it.ID)
			}
			update := func() *query.UpdateBuilder[ucItem] {
				return query.Update[ucItem](db).
					Set(query.Col[[]string]("tags").To([]string{"x", "y"}), query.Col[int64]("qty").Inc(10), query.Col[string]("note").ToNull(),
						query.Col[time.Time]("at").To(at.Add(time.Hour))).
					Filter(query.Col[int64]("id").Le(ids[1]))
			}

			if !db.Dialect().Features().Has(dialect.FeatReturningOld) {
				if got, err := update().ReturningChanges(ctx); !errors.Is(err, liteorm.ErrUnsupported) || got != nil {
					t.Errorf("ReturningChanges = %v, %v; want ErrUnsupported", got, err)
				}
				if n, err := query.Select[ucItem](db).Where("note IS NULL").Count(ctx); err != nil || n != 0 {
					t.Errorf("a refused update changed %d rows, %v", n, err)
				}
				return
			}
			if db.Dialect().Features().Has(dialect.FeatOutput) {
				execAll(t, db, "CREATE TRIGGER uc_touch ON old AFTER UPDATE AS SET NOCOUNT ON")
			}

			got, err := update().ReturningChanges(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 {
				t.Fatalf("%d changes, want 2: %+v", len(got), got)
			}
			for _, c := range got {
				i := int64(slices.Index(ids, c.Before.ID))
				if i < 0 || c.After.ID != c.Before.ID || c.Before.Qty != i || c.After.Qty != i+10 ||
					!slices.Equal(c.Before.Tags, []string{"x"}) || !slices.Equal(c.After.Tags, []string{"x", "y"}) ||
					c.Before.Note == nil || *c.Before.Note != "n" || c.After.Note != nil ||
					!c.Before.At.Equal(at) || !c.After.At.Equal(at.Add(time.Hour)) ||
					c.Before.Name != "Zoë" || c.After.Name != "Zoë" || c.Before.Secret != "" || c.After.Secret != "" {
					t.Errorf("change = %+v", c)
				}
			}

			if got, err := update().Where("qty > 1000").ReturningChanges(ctx); err != nil || len(got) != 0 {
				t.Errorf("an update of no rows = %v, %v; want none", got, err)
			}
			err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				got, err := query.Update[ucItem](tx).Set(query.Col[int64]("qty").To(99)).Filter(query.Col[int64]("id").Eq(ids[2])).ReturningChanges(ctx)
				if err != nil || len(got) != 1 || got[0].Before.Qty != 2 || got[0].After.Qty != 99 {
					t.Errorf("in a transaction: %+v, %v", got, err)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
