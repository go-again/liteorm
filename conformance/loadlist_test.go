package conformance_test

import (
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type llParent struct {
	ID       int64     `orm:"id,pk,noauto"`
	Children []llChild `orm:"fk:parent_id"`
	Tags     []llTag   `orm:"m2m:ll_links"`
}

func (llParent) TableName() string { return "ll_parents" }

type llChild struct {
	ID       int64 `orm:"id,pk,noauto"`
	ParentID int64
}

func (llChild) TableName() string { return "ll_children" }

type llTag struct {
	ID int64 `orm:"id,pk,noauto"`
}

func (llTag) TableName() string { return "ll_tags" }

// TestLoadWithLongList: a load whose filter has a long list binds no more arguments in a
// statement than the server takes, and returns every row.
func TestLoadWithLongList(t *testing.T) {
	ctx := t.Context()
	const parents = 950
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"ll_links", "ll_children", "ll_tags", "ll_parents"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{llParent{}, llChild{}, llTag{}}); err != nil {
				t.Fatal(err)
			}
			rows, children := make([]llParent, parents), make([]llChild, parents)
			for i := range rows {
				rows[i].ID, children[i] = int64(i+1), llChild{ID: int64(i + 1), ParentID: int64(i + 1)}
			}
			if err := query.NewRepo[llParent](b.db).InsertMany(ctx, rows); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[llChild](b.db).InsertMany(ctx, children); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[llTag](b.db).InsertMany(ctx, []llTag{{1}, {2}}); err != nil {
				t.Fatal(err)
			}
			execAll(t, b.db, "INSERT INTO ll_links SELECT id, 1 FROM ll_parents")
			n := 1500 // more than SQL Server's limit with a full chunk of keys
			if b.id == "sqlite" {
				n = 32000
			}
			list := make([]int64, n)
			for i := range list {
				list[i] = int64(i + 1)
			}
			if err := orm.Load[llParent, llChild](ctx, b.db, rows, "Children", orm.LoadWhere("id IN ?", list)); err != nil {
				t.Fatal(err)
			}
			if err := orm.Load[llParent, llTag](ctx, b.db, rows, "Tags", orm.LoadWhere("ll_tags.id IN ?", list)); err != nil {
				t.Fatal(err)
			}
			for _, p := range rows {
				if len(p.Children) != 1 || len(p.Tags) != 1 {
					t.Fatalf("parent %d has %d children and %d tags, want one of each", p.ID, len(p.Children), len(p.Tags))
				}
			}
		})
	}
}
