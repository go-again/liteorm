package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type assignedKey struct {
	ID   int64
	Slug string `orm:"slug,unique"`
	Name string
}

func (assignedKey) TableName() string { return "upsert_assigned_keys" }

type presetKey struct {
	ID   int64 `orm:"id,pk,noauto"`
	Name string
}

func (presetKey) TableName() string { return "upsert_preset_keys" }

// TestUpsertOnUnwrittenColumnAllBackends: an upsert whose conflict column is the
// key the database assigns is refused by both front-ends and writes nothing,
// while a natural unique key and a key the caller assigns update the row.
func TestUpsertOnUnwrittenColumnAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				execAll(t, b.db, "DROP TABLE IF EXISTS upsert_assigned_keys", "DROP TABLE IF EXISTS upsert_preset_keys")
			}
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(ctx, b.db, []any{assignedKey{}, presetKey{}}); err != nil {
				t.Fatal(err)
			}
			assigned := query.NewRepo[assignedKey](b.db)
			v := assignedKey{Slug: "s", Name: "a"}
			if err := assigned.Insert(ctx, &v); err != nil {
				t.Fatal(err)
			}
			for name, upsert := range map[string]func(context.Context, *assignedKey, query.OnConflictSpec) error{
				"query": assigned.Upsert, "orm": orm.NewRepo[assignedKey](b.db).Upsert,
			} {
				err := upsert(ctx, &assignedKey{ID: v.ID, Slug: "t", Name: "b"}, query.OnConflict("id").DoUpdate("name"))
				if err == nil || !strings.Contains(err.Error(), `"id"`) || !strings.Contains(err.Error(), "noauto") {
					t.Errorf("%s Upsert on the assigned key: %v; want an error naming it and noauto", name, err)
				}
			}
			if err := assigned.Upsert(ctx, &assignedKey{Slug: "s", Name: "c"}, query.OnConflict("slug").DoUpdate("name")); err != nil {
				t.Errorf("Upsert on the natural key: %v", err)
			}
			if got, err := assigned.Find(ctx); err != nil || len(got) != 1 || got[0].Name != "c" {
				t.Errorf("rows = %+v, %v; want the one row, updated", got, err)
			}

			preset := query.NewRepo[presetKey](b.db)
			for _, name := range []string{"a", "b"} {
				if err := preset.Upsert(ctx, &presetKey{ID: 50, Name: name}, query.OnConflict("id")); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := preset.Find(ctx); err != nil || len(got) != 1 || got[0] != (presetKey{ID: 50, Name: "b"}) {
				t.Errorf("rows = %+v, %v; want {50 b}", got, err)
			}
		})
	}
}
