package conformance_test

import (
	"context"
	"encoding/json"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

type erlItems []*erlItem

type erlBase struct {
	Extras []erlItem `orm:"fk:owner_id"`
}

type ErlLinks struct {
	Seen []erlTag `orm:"m2m:erl_owner_tags,joinForeignKey:owner_id,joinReferences:tag_id"`
	Best *erlItem `orm:"fk:owner_id"`
}

type erlOwner struct {
	ID       int64
	ParentID *int64
	Parent   *erlOwner  `orm:"fk:parent_id"`
	Children []erlOwner `orm:"fk:parent_id"`
	Items    []erlItem  `orm:"fk:owner_id"`
	Pointers []*erlItem `orm:"fk:owner_id"`
	Named    erlItems   `orm:"fk:owner_id"`
	Tags     []erlTag   `orm:"m2m:erl_owner_tags,joinForeignKey:owner_id,joinReferences:tag_id"`
	Marks    []erlMark  `orm:"polymorphic:Owner"`
	One      *erlItem   `orm:"fk:owner_id"`
	Value    erlItem    `orm:"fk:owner_id"`
	erlBase
	*ErlLinks
}

type erlItem struct {
	ID      int64
	OwnerID int64 `orm:"owner_id"`
}

type erlTag struct {
	ID int64
}

type erlMark struct {
	ID        int64
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type,size:40"`
}

func (erlOwner) TableName() string { return "erl_owners" }
func (erlItem) TableName() string  { return "erl_items" }
func (erlTag) TableName() string   { return "erl_tags" }
func (erlMark) TableName() string  { return "erl_marks" }

// TestLoadWithoutRows: a to-many relation without rows is an empty slice once it is
// loaded, whatever the kind of relation and the type of the slice, and nil before. A
// to-one relation without a row is the zero value.
func TestLoadWithoutRows(t *testing.T) {
	ctx := context.Background()
	tables := []string{"erl_owner_tags", "erl_marks", "erl_tags", "erl_items", "erl_owners"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{erlOwner{}, erlItem{}, erlTag{}, erlMark{}}); err != nil {
				t.Fatal(err)
			}
			owners := orm.NewRepo[erlOwner](b.db)
			full, empty := erlOwner{}, erlOwner{}
			for _, o := range []*erlOwner{&full, &empty} {
				if err := owners.Create(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
			if err := orm.NewRepo[erlItem](b.db).Create(ctx, &erlItem{OwnerID: full.ID}); err != nil {
				t.Fatal(err)
			}
			paths := []string{"Children", "Items", "Pointers", "Named", "Tags", "Marks", "Extras", "Seen"}
			loaders := map[string]func(sess liteorm.Session, os []erlOwner) error{
				"Load": func(sess liteorm.Session, os []erlOwner) error {
					for _, err := range []error{
						orm.Load[erlOwner, erlOwner](ctx, sess, os, "Children"),
						orm.Load[erlOwner, erlItem](ctx, sess, os, "Items"),
						orm.Load[erlOwner, erlItem](ctx, sess, os, "Pointers"),
						orm.Load[erlOwner, erlItem](ctx, sess, os, "Named"),
						orm.Load[erlOwner, erlTag](ctx, sess, os, "Tags"),
						orm.Load[erlOwner, erlMark](ctx, sess, os, "Marks"),
						orm.Load[erlOwner, erlItem](ctx, sess, os, "Extras"),
						orm.Load[erlOwner, erlTag](ctx, sess, os, "Seen"),
					} {
						if err != nil {
							return err
						}
					}
					return nil
				},
				"LoadPath": func(sess liteorm.Session, os []erlOwner) error {
					for _, p := range paths {
						if err := orm.LoadPath(ctx, sess, os, p); err != nil {
							return err
						}
					}
					return nil
				},
				"Preloader": func(sess liteorm.Session, os []erlOwner) error {
					pl := orm.NewPreloader[erlOwner](sess)
					for _, p := range paths {
						pl.With(p)
					}
					return pl.Load(ctx, os)
				},
			}
			for name, load := range loaders {
				// The second owner is not from a read, so its embedded pointer is nil.
				os := []erlOwner{{ID: full.ID}, {ID: empty.ID, Items: []erlItem{{ID: 99}}}}
				if err := load(b.db, os); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if f := os[0]; len(f.Items) != 1 || len(f.Pointers) != 1 || len(f.Named) != 1 || len(f.Extras) != 1 {
					t.Errorf("%s: owner with an item: %+v", name, f)
				}
				o := os[1]
				for field, isNil := range map[string]bool{
					"Children": o.Children == nil, "Items": o.Items == nil, "Pointers": o.Pointers == nil, "Named": o.Named == nil,
					"Tags": o.Tags == nil, "Marks": o.Marks == nil, "Extras": o.Extras == nil,
					"Seen": o.ErlLinks == nil || o.Seen == nil,
				} {
					if isNil {
						t.Errorf("%s: %s is nil after loading it", name, field)
					}
				}
				if n := len(o.Children) + len(o.Items) + len(o.Pointers) + len(o.Named) + len(o.Tags) + len(o.Marks) + len(o.Extras); n != 0 {
					t.Errorf("%s: %d related rows of an owner without any: %+v", name, n, o)
				}
				if j, err := json.Marshal(o.Items); err != nil || string(j) != "[]" {
					t.Errorf("%s: JSON of a loaded relation without rows = %s, %v", name, j, err)
				}
			}

			read, err := owners.Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if o := read[0]; o.Children != nil || o.Items != nil || o.Pointers != nil || o.Named != nil || o.Tags != nil || o.Marks != nil || o.Extras != nil || o.ErlLinks != nil {
				t.Errorf("relations that were not loaded: %+v, want nil", o)
			}

			ones := []erlOwner{{ID: empty.ID, One: &erlItem{ID: 9}, Value: erlItem{ID: 9}, Parent: &erlOwner{}}}
			for _, p := range []string{"One", "Value", "Parent", "Best"} {
				if err := orm.LoadPath(ctx, b.db, ones, p); err != nil {
					t.Fatal(err)
				}
			}
			if o := ones[0]; o.One != nil || o.Value != (erlItem{}) || o.Parent != nil || o.ErlLinks != nil {
				t.Errorf("to-one relations without a row: %+v, want zero values", o)
			}
		})
	}
}
