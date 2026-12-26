package conformance_test

import (
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type upsertDeleted struct {
	ID        int64      `orm:"id,pk"`
	Slug      string     `orm:"slug,size:40,unique"`
	Title     string     `orm:"title"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

func (upsertDeleted) TableName() string { return "upsert_deleted" }

// TestUpsertOfDeletedRow: a row that is written as a deleted one meets no live row with
// its unique value, since the unique index has only live rows: every upsert inserts it and
// leaves the live row alone. Where the index has every row (MariaDB) they do conflict.
func TestUpsertOfDeletedRow(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if !indexesLiveRows(b.db) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { execAll(t, b.db, "DROP TABLE IF EXISTS upsert_deleted") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[upsertDeleted](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			check := func(t *testing.T) {
				t.Helper()
				rows, err := query.Select[upsertDeleted](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 2 || rows[0].Title != "live" || rows[0].DeletedAt != nil || rows[1].Title != "gone" || rows[1].DeletedAt == nil {
					t.Errorf("rows = %+v, want the live one as it was and the deleted one", rows)
				}
			}
			start := func(t *testing.T) *upsertDeleted {
				t.Helper()
				execAll(t, b.db, "DELETE FROM upsert_deleted")
				if err := orm.NewRepo[upsertDeleted](b.db).Create(ctx, &upsertDeleted{Slug: "a", Title: "live"}); err != nil {
					t.Fatal(err)
				}
				return &upsertDeleted{Slug: "a", Title: "gone", DeletedAt: &at}
			}
			on := query.OnConflict("slug")
			for how, oc := range map[string]query.OnConflictSpec{"every column": on, "one column": on.DoUpdate("title"), "nothing": on.DoNothing()} {
				for name, upsert := range usUpserts[upsertDeleted](b.db) {
					t.Run(name+" "+how, func(t *testing.T) {
						if err := upsert(ctx, []upsertDeleted{*start(t)}, oc); err != nil {
							t.Fatal(err)
						}
						check(t)
					})
				}
			}
			t.Run("if absent", func(t *testing.T) {
				if ok, err := orm.NewRepo[upsertDeleted](b.db).CreateIfAbsent(ctx, start(t), "slug"); err != nil || !ok {
					t.Fatalf("CreateIfAbsent = %v, %v; want a new row", ok, err)
				}
				check(t)
				if ok, err := query.NewRepo[upsertDeleted](b.db).InsertIfAbsent(ctx, start(t), "slug"); err != nil || !ok {
					t.Fatalf("InsertIfAbsent = %v, %v; want a new row", ok, err)
				}
				check(t)
			})
		})
	}
}
