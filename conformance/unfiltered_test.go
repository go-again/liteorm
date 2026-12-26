package conformance_test

import (
	"errors"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type guardedRow struct {
	ID      int64      `orm:"id,pk,noauto"`
	Tenant  int64      `orm:"tenant"`
	N       int64      `orm:"n"`
	Deleted *time.Time `orm:"deleted_at,soft_delete"`
}

func (guardedRow) TableName() string { return "guarded_rows" }

// TestUnfilteredWrites: a write whose conditions leave no row out changes nothing and is an
// error, through every call that writes by condition: without text, with nothing but a
// comment, and with tests of empty lists alone.
func TestUnfilteredWrites(t *testing.T) {
	none := []int64{}
	fragments := []struct {
		sql     string
		args    []any
		refused bool // by query.ErrUnfilteredWrite, not by the server
	}{
		{"", nil, false},
		{" \n", nil, false},
		{"-- all", nil, false},
		{"/* all */", nil, false},
		{"id NOT IN ?", []any{none}, true},
		{"/* all but */ id NOT IN ?", []any{none}, true},
		{"id NOT IN ? -- none", []any{none}, true},
		{"id NOT IN ? AND n NOT IN ?", []any{none, none}, true},
		{"(id NOT IN ?) OR /* ) */ n IN ?", []any{none, none}, true},
		{"NOT (id IN ?)", []any{none}, true},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			dropTables(t, b.db, "guarded_rows")
			t.Cleanup(func() { dropTables(t, b.db, "guarded_rows") })
			if err := orm.AutoMigrate[guardedRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo, n := orm.NewRepo[guardedRow](b.db), query.Col[int64]("n")
			for id := range int64(4) {
				if err := repo.Create(ctx, &guardedRow{ID: id + 1, Tenant: id % 2}); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range fragments {
				raw := query.RawPredicate(f.sql, f.args...)
				for call, run := range map[string]func() (int64, error){
					"Update.Where": func() (int64, error) {
						return query.Update[guardedRow](b.db).Set(n.To(9)).Where(f.sql, f.args...).Exec(ctx)
					},
					"Update.Filter":         func() (int64, error) { return query.Update[guardedRow](b.db).Set(n.To(9)).Filter(raw).Exec(ctx) },
					"Delete.Where":          func() (int64, error) { return query.Delete[guardedRow](b.db).Where(f.sql, f.args...).Exec(ctx) },
					"Delete.Filter":         func() (int64, error) { return query.Delete[guardedRow](b.db).Filter(query.And(raw, raw)).Exec(ctx) },
					"DeleteMatching.Where":  func() (int64, error) { return repo.Where(f.sql, f.args...).DeleteMatching(ctx) },
					"DeleteMatching.Filter": func() (int64, error) { return repo.Filter(raw).DeleteMatching(ctx) },
				} {
					if _, err := run(); err == nil || f.refused && !errors.Is(err, query.ErrUnfilteredWrite) {
						t.Errorf("%s %q: %v", call, f.sql, err)
					}
				}
			}
			rows, err := repo.Where("n = 0").Find(ctx)
			if err != nil || len(rows) != 4 {
				t.Errorf("%d rows are as they were, want 4: %v", len(rows), err)
			}
			// Beside a condition that selects rows, one that leaves none out changes nothing.
			if count, err := repo.Where("tenant = 1 -- one").Where("id NOT IN ? -- none", none).DeleteMatching(ctx); err != nil || count != 2 {
				t.Errorf("DeleteMatching of a tenant: %d rows, %v; want 2", count, err)
			}
		})
	}
}
