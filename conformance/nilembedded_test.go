package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type NemKey struct{ ID int64 }

type NemLink struct{ OwnerID *int64 }

type nemOwner struct {
	*NemKey
	Name  string
	Cards []nemCard `orm:"fk:owner_id"`
	Tags  []nemTag  `orm:"m2m:nem_owner_tags,joinfk:owner_id,joinref:tag_id"`
}

func (nemOwner) TableName() string { return "nem_owners" }

type nemCard struct {
	*NemKey
	*NemLink
	Name string
}

func (nemCard) TableName() string { return "nem_cards" }

type nemTag struct {
	*NemKey
	Name string `orm:"name,unique"`
}

func (nemTag) TableName() string { return "nem_tags" }

// TestNilEmbeddedKeys: a key in a nil embedded pointer is a key that isn't set, to every
// write, load and association, and a call that sets it allocates the embedded struct.
func TestNilEmbeddedKeys(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"nem_owner_tags", "nem_cards", "nem_tags", "nem_owners"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{nemOwner{}, nemCard{}, nemTag{}}); err != nil {
				t.Fatal(err)
			}
			check := func(name string, err error, fails bool) {
				t.Helper()
				if (err != nil) != fails {
					t.Errorf("%s: %v, want an error: %v", name, err, fails)
				}
			}
			owners, cards, tags := orm.NewRepo[nemOwner](b.db), orm.NewRepo[nemCard](b.db), orm.NewRepo[nemTag](b.db)
			owner, card, tag := nemOwner{Name: "o"}, nemCard{Name: "c"}, nemTag{Name: "t"}
			check("Create", owners.Create(ctx, &owner), false)
			check("Create without a link", cards.Create(ctx, &card), false)
			check("Save of a new row", tags.Save(ctx, &tag), false)
			if owner.NemKey == nil || card.NemKey == nil || tag.NemKey == nil {
				t.Fatalf("after the inserts: %+v %+v %+v", owner, card, tag)
			}
			card.NemLink = nil

			rel, err := orm.Assoc[nemOwner, nemCard](b.db, "Cards", &owner)
			check("Assoc", err, false)
			check("Delete of a target that isn't linked", rel.Delete(ctx, &card), false)
			if card.NemLink != nil && card.OwnerID != nil {
				t.Errorf("a target that isn't linked has owner %d", *card.OwnerID)
			}
			check("Append", rel.Append(ctx, &card), false)
			if card.NemLink == nil || card.OwnerID == nil || *card.OwnerID != owner.ID {
				t.Errorf("after Append the target is %+v", card)
			}
			check("Append of a target without a key", rel.Append(ctx, &nemCard{}), true)
			check("Replace with a target without a key", rel.Replace(ctx, &nemCard{}), true)
			check("Delete of a target without a key", rel.Delete(ctx, &nemCard{}), false)
			check("Update without the link's struct", cards.Update(ctx, &nemCard{NemKey: card.NemKey, Name: "c2"}), false)
			check("Attach", orm.Attach(ctx, b.db, "Tags", &owner, &tag), false)
			check("Attach of a target without a key", orm.Attach(ctx, b.db, "Tags", &owner, &nemTag{}), true)
			check("Detach of a target without a key", orm.Detach(ctx, b.db, "Tags", &owner, &nemTag{}), false)

			var nobody nemOwner
			rel, err = orm.Assoc[nemOwner, nemCard](b.db, "Cards", &nobody)
			check("Assoc of an owner without a key", err, false)
			links, err := orm.Assoc[nemOwner, nemTag](b.db, "Tags", &nobody)
			check("Assoc of an owner without a key", err, false)
			for _, count := range []func(context.Context) (int64, error){rel.Count, links.Count} {
				n, err := count(ctx)
				check("Count", err, false)
				if n != 0 {
					t.Errorf("an owner without a key has %d targets", n)
				}
			}
			check("Append to an owner without a key", rel.Append(ctx, &card), true)
			check("Replace of an owner without a key", links.Replace(ctx, &tag), true)
			check("Clear of an owner without a key", rel.Clear(ctx), false)
			check("Delete of an owner without a key", rel.Delete(ctx, &card), false)
			check("Attach to an owner without a key", orm.Attach(ctx, b.db, "Tags", &nobody, &tag), true)
			check("Detach from an owner without a key", orm.Detach(ctx, b.db, "Tags", &nobody, &tag), false)

			some := []nemOwner{owner, nobody}
			check("Load", orm.Load[nemOwner, nemTag](ctx, b.db, some, "Tags"), false)
			check("Load", orm.Load[nemOwner, nemCard](ctx, b.db, some, "Cards"), false)
			if len(some[0].Tags) != 1 || len(some[1].Tags) != 0 || len(some[1].Cards) != 0 {
				t.Errorf("loaded %+v", some)
			}
			got, err := owners.Preload("Tags").Preload("Cards").Find(ctx)
			check("Preload", err, false)
			if len(got) != 1 || len(got[0].Tags) != 1 {
				t.Errorf("preloaded %+v", got)
			}
			graph := nemOwner{Name: "g", Cards: []nemCard{{Name: "x"}, {Name: "y"}}, Tags: []nemTag{{Name: "new"}, tag}}
			check("CreateWithRelations", owners.CreateWithRelations(ctx, &graph), false)
			if graph.NemKey == nil || graph.Cards[1].NemLink == nil || *graph.Cards[1].OwnerID != graph.ID || graph.Tags[0].NemKey == nil {
				t.Errorf("CreateWithRelations left %+v", graph)
			}

			byName := query.OnConflict("name").DoUpdate("name")
			check("Update without a key", tags.Update(ctx, &nemTag{Name: "u"}), true)
			check("Updates without a key", tags.Updates(ctx, &nemTag{Name: "u"}, "name"), true)
			check("Delete without a key", tags.Delete(ctx, &nemTag{Name: "u"}), true)
			check("Upsert", tags.Upsert(ctx, &nemTag{Name: "u"}, byName), false)
			check("UpsertInBatches", tags.UpsertInBatches(ctx, []*nemTag{{Name: "u"}, {Name: "u2"}}, byName, 10), false)
			check("CreateInBatches", tags.CreateInBatches(ctx, []*nemTag{{Name: "v1"}, {Name: "v2"}}, 10), false)
			check("FirstOrCreate", func() error { _, err := tags.FirstOrCreate(ctx, &nemTag{Name: "w"}); return err }(), false)

			plain := query.NewRepo[nemTag](b.db)
			check("query Insert", plain.Insert(ctx, &nemTag{Name: "q"}), false)
			check("query InsertMany", plain.InsertMany(ctx, []nemTag{{Name: "q2"}, {Name: "q3"}}), false)
			check("query Update without a key", plain.Update(ctx, &nemTag{Name: "q"}), true)
			check("query Upsert", plain.Upsert(ctx, &nemTag{Name: "q"}, byName), false)
			check("query UpsertMany", plain.UpsertMany(ctx, []nemTag{{Name: "q"}, {Name: "r"}}, byName), false)
			all, err := tags.OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
			check("Find", err, false)
			for _, tg := range all {
				if tg.NemKey == nil || tg.ID == 0 {
					t.Errorf("a row without a key: %+v", tg)
				}
			}
		})
	}
}
