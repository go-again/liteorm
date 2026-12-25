package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type sfBase struct {
	ID      int64 `gorm:"primaryKey"`
	OwnerID int64 `gorm:"index:ix_sf_base_owner"`
	Kind    int   `gorm:"not null"`
	Owner   *sfItem
}

type sfMiddle struct {
	sfBase
	Kind string `gorm:"size:20"`
}

// sfItem declares three of the fields it embeds again, with other types and tags.
type sfItem struct {
	sfMiddle
	ID      string `gorm:"size:20"`
	OwnerID string `gorm:"size:20;not null"`
	Owner   *sfOwner
	Note    string `gorm:"size:20"`
}

type sfOwner struct {
	ID   string `gorm:"primaryKey;size:20"`
	Name string `gorm:"size:20"`
}

func (sfItem) TableName() string  { return "sf_items" }
func (sfOwner) TableName() string { return "sf_owners" }

// TestShadowedField: a field that hides one of an embedded struct is the column, as it is
// the field the program uses.
func TestShadowedField(t *testing.T) {
	ctx := context.Background()
	s, err := orm.SchemaOf[sfItem]()
	if err != nil {
		t.Fatal(err)
	}
	var cols []string
	for _, f := range s.Fields {
		cols = append(cols, f.Column)
	}
	if want := []string{"kind", "id", "owner_id", "note"}; !slices.Equal(cols, want) || s.PK == nil || s.PK.AutoIncrement || len(s.Indexes) != 0 {
		t.Errorf("columns %q, key %+v, indexes %+v; want %q keyed by the string id, and no index", cols, s.PK, s.Indexes, want)
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "sf_items", "sf_owners")
			t.Cleanup(func() { dropTables(t, b.db, "sf_items", "sf_owners") })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{sfOwner{}, sfItem{}}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[sfOwner](b.db).Create(ctx, &sfOwner{ID: "o", Name: "owner"}); err != nil {
				t.Fatal(err)
			}
			first := sfItem{ID: "a", OwnerID: "o", Note: "one"}
			first.Kind = "small"
			first.sfBase.ID, first.sfBase.OwnerID = 7, 8
			if err := orm.NewRepo[sfItem](b.db).Create(ctx, &first); err != nil {
				t.Fatal(err)
			}
			second := sfItem{ID: "b", OwnerID: "o", Note: "two"}
			if err := query.NewRepo[sfItem](b.db).Insert(ctx, &second); err != nil {
				t.Fatal(err)
			}
			got, err := orm.NewRepo[sfItem](b.db).OrderBy(query.Asc(query.Col[string]("id"))).Find(ctx)
			if err != nil || len(got) != 2 {
				t.Fatalf("Find = %+v, %v", got, err)
			}
			if err := orm.Load[sfItem, sfOwner](ctx, b.db, got, "Owner"); err != nil {
				t.Fatal(err)
			}
			g := got[0]
			if g.ID != "a" || g.OwnerID != "o" || g.Kind != "small" || g.sfBase.ID != 0 || g.sfBase.OwnerID != 0 || g.Owner == nil || g.Owner.Name != "owner" {
				t.Errorf("read %+v", g)
			}
		})
	}
}
