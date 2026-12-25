package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type odRow struct {
	ID   int64
	Kind string `orm:"kind,size:20,unique"`
}

func (odRow) TableName() string { return "od_rows" }

// TestOnlyDeletedWithoutColumn: a model without a soft-delete column has no deleted rows, so
// no call on a view of them reads or writes a row, while IncludeDeleted changes nothing.
func TestOnlyDeletedWithoutColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "od_rows")
			t.Cleanup(func() { dropTables(t, b.db, "od_rows") })
			if err := orm.AutoMigrate[odRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			rows := orm.NewRepo[odRow](b.db)
			a, z := &odRow{Kind: "a"}, &odRow{Kind: "z"}
			for _, v := range []*odRow{a, z} {
				if err := rows.Create(ctx, v); err != nil {
					t.Fatal(err)
				}
			}
			view := rows.OnlyDeleted().Where("kind = ?", "a")
			oc := query.OnConflict("kind").DoUpdate("kind")
			for name, call := range map[string]func() error{
				"Find":                func() error { _, err := view.Find(ctx); return err },
				"First":               func() error { _, err := view.First(ctx); return err },
				"Count":               func() error { _, err := view.Count(ctx); return err },
				"Exists":              func() error { _, err := view.Exists(ctx); return err },
				"Get":                 func() error { _, err := view.Get(ctx, a.ID); return err },
				"GetByKeys":           func() error { _, err := view.GetByKeys(ctx, a.ID); return err },
				"GetByKeys, no key":   func() error { _, err := view.GetByKeys(ctx); return err },
				"FindInBatches":       func() error { return view.FindInBatches(ctx, 1, func([]odRow) error { return nil }) },
				"DeleteMatching":      func() error { _, err := view.DeleteMatching(ctx); return err },
				"Delete":              func() error { return view.Delete(ctx, a) },
				"ForceDelete":         func() error { return view.ForceDelete(ctx, a) },
				"Restore":             func() error { return view.Restore(ctx, a) },
				"Update":              func() error { return view.Update(ctx, a) },
				"Updates":             func() error { return view.Updates(ctx, a, "kind") },
				"Save":                func() error { return view.Save(ctx, a) },
				"Create":              func() error { return view.Create(ctx, &odRow{Kind: "n"}) },
				"CreateIfAbsent":      func() error { _, err := view.CreateIfAbsent(ctx, &odRow{Kind: "n"}, "kind"); return err },
				"CreateWithRelations": func() error { return view.CreateWithRelations(ctx, &odRow{Kind: "n"}) },
				"CreateInBatches":     func() error { return view.CreateInBatches(ctx, []*odRow{{Kind: "n"}}, 1) },
				"Upsert":              func() error { return view.Upsert(ctx, &odRow{Kind: "a"}, oc) },
				"UpsertInBatches":     func() error { return view.UpsertInBatches(ctx, []*odRow{{Kind: "a"}}, oc, 1) },
				"FirstOrCreate":       func() error { _, err := view.FirstOrCreate(ctx, &odRow{Kind: "a"}); return err },
				"FirstOrInit":         func() error { _, err := view.FirstOrInit(ctx, &odRow{Kind: "a"}); return err },
			} {
				if err := call(); err == nil || !strings.Contains(err.Error(), "OnlyDeleted") || !strings.Contains(err.Error(), "odRow") {
					t.Errorf("%s: %v, want an error naming OnlyDeleted and the model", name, err)
				}
			}
			if n, err := rows.IncludeDeleted().Count(ctx); n != 2 || err != nil {
				t.Errorf("IncludeDeleted counts %d, %v; want both rows", n, err)
			}
			if n, err := rows.IncludeDeleted().Where("kind = ?", "a").DeleteMatching(ctx); n != 1 || err != nil {
				t.Errorf("DeleteMatching with IncludeDeleted = %d, %v; want 1", n, err)
			}
		})
	}
}
