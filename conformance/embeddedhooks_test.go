package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ehBase gives the models that embed it a key, and records the hooks that ran.
type ehBase struct {
	ID    string   `orm:"id,pk,size:64"`
	Stamp string   `orm:"stamp"`
	Ran   []string `orm:"-"`
}

var ehKeys int

func (b *ehBase) ran(name string, ev *orm.Event[ehBase]) error {
	if ev.Model != b || ev.Sess == nil {
		return fmt.Errorf("%s: the event is not for the model's own base", name)
	}
	b.Ran = append(b.Ran, name)
	if b.Stamp == "refuse "+name {
		return errRefused
	}
	return nil
}

var errRefused = errors.New("refused")

func (b *ehBase) BeforeSave(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("BeforeSave", ev)
}

func (b *ehBase) BeforeCreate(_ context.Context, ev *orm.Event[ehBase]) error {
	if b.ID == "" {
		ehKeys++
		b.ID = fmt.Sprintf("key-%d", ehKeys)
	}
	if !slices.Contains(ev.Columns, "stamp") {
		return errors.New("the event has no columns")
	}
	return b.ran("BeforeCreate", ev)
}

func (b *ehBase) BeforeUpdate(_ context.Context, ev *orm.Event[ehBase]) error {
	b.Stamp += " updated"
	return b.ran("BeforeUpdate", ev)
}

func (b *ehBase) AfterCreate(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("AfterCreate", ev)
}

func (b *ehBase) AfterUpdate(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("AfterUpdate", ev)
}

func (b *ehBase) AfterSave(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("AfterSave", ev)
}

func (b *ehBase) BeforeDelete(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("BeforeDelete", ev)
}

func (b *ehBase) AfterDelete(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("AfterDelete", ev)
}

func (b *ehBase) AfterFind(_ context.Context, ev *orm.Event[ehBase]) error {
	return b.ran("AfterFind", ev)
}

type ehOwner struct {
	ehBase
	Name string
	Kids []ehKid `orm:"fk:owner_id"`
}

// ehMiddle puts the base two levels deep in ehKid.
type ehMiddle struct{ ehBase }

type ehKid struct {
	ehMiddle
	OwnerID   string     `orm:"owner_id,size:64"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

// EhKey is embedded by a pointer that is nil when its hook runs.
type EhKey struct {
	ID string `orm:"id,pk,size:64"`
}

func (k *EhKey) BeforeCreate(context.Context, *orm.Event[EhKey]) error { k.ID = "pointer"; return nil }

type ehPointer struct {
	*EhKey
	Name string
}

func (ehOwner) TableName() string   { return "eh_owners" }
func (ehKid) TableName() string     { return "eh_kids" }
func (ehPointer) TableName() string { return "eh_pointers" }

// TestEmbeddedHooks: a hook declared on an embedded struct runs for the model, on every
// path that fires hooks, and what it writes is stored.
func TestEmbeddedHooks(t *testing.T) {
	ctx := context.Background()
	created := []string{"BeforeSave", "BeforeCreate", "AfterCreate", "AfterSave"}
	updated := []string{"BeforeSave", "BeforeUpdate", "AfterUpdate", "AfterSave"}
	deleted := []string{"BeforeDelete", "AfterDelete"}
	found := []string{"AfterFind"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"eh_kids", "eh_owners", "eh_pointers"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ehOwner{}, ehKid{}, ehPointer{}}); err != nil {
				t.Fatal(err)
			}
			ran := func(what string, b *ehBase, want []string) {
				t.Helper()
				if !slices.Equal(b.Ran, want) || b.ID == "" {
					t.Errorf("%s: key %q, ran %q, want %q", what, b.ID, b.Ran, want)
				}
				b.Ran = nil
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			verbs := func(t *testing.T, sess liteorm.Session) {
				repo := orm.NewRepo[ehOwner](sess)
				o := &ehOwner{Name: "one"}
				must(repo.Create(ctx, o))
				ran("Create", &o.ehBase, created)
				must(repo.Update(ctx, o))
				ran("Update", &o.ehBase, updated)
				must(repo.Updates(ctx, o, "stamp"))
				ran("Updates", &o.ehBase, updated)
				must(repo.Save(ctx, o))
				ran("Save", &o.ehBase, updated)
				got, err := repo.Get(ctx, o.ID)
				must(err)
				ran("Get", &got.ehBase, found)
				if got.Stamp != " updated updated updated" {
					t.Errorf("stored %q", got.Stamp)
				}
				saved := &ehOwner{Name: "saved"}
				must(repo.Save(ctx, saved))
				ran("Save of a new row", &saved.ehBase, created)
				up := &ehOwner{Name: "upserted"}
				must(repo.Upsert(ctx, up, query.OnConflict("id")))
				ran("Upsert", &up.ehBase, created)
				batch := []*ehOwner{{Name: "b1"}, {Name: "b2"}}
				must(repo.CreateInBatches(ctx, batch, 1))
				more := []*ehOwner{{Name: "u1"}, {Name: "u2"}}
				must(repo.UpsertInBatches(ctx, more, query.OnConflict("id").DoNothing(), 0))
				for _, v := range slices.Concat(batch, more) {
					ran("batch", &v.ehBase, created)
				}
				firstOr := &ehOwner{Name: "first or"}
				name := query.Col[string]("name")
				if _, err := repo.FirstOrCreate(ctx, firstOr, name.Eq("first or")); err != nil {
					t.Fatal(err)
				}
				ran("FirstOrCreate", &firstOr.ehBase, created)
				if ok, err := repo.FirstOrInit(ctx, firstOr, name.Eq("first or")); err != nil || !ok {
					t.Fatal(ok, err)
				}
				ran("FirstOrInit", &firstOr.ehBase, found)

				first, err := repo.First(ctx)
				must(err)
				ran("First", &first.ehBase, found)
				all, err := repo.Find(ctx)
				must(err)
				byKey, err := repo.GetByKeys(ctx, o.ID, up.ID)
				must(err)
				must(repo.FindInBatches(ctx, 3, func(rows []ehOwner) error {
					all = append(all, rows...)
					return nil
				}))
				if len(all) != 16 || len(byKey) != 2 {
					t.Errorf("%d and %d rows, want 16 and 2", len(all), len(byKey))
				}
				for _, v := range slices.Concat(all, byKey) {
					ran("a list read", &v.ehBase, found)
				}
				must(repo.Delete(ctx, o))
				ran("Delete", &o.ehBase, deleted)

				tree := &ehOwner{Name: "tree", Kids: []ehKid{{}, {}}}
				must(repo.CreateWithRelations(ctx, tree))
				ran("CreateWithRelations", &tree.ehBase, created)
				kids := orm.NewRepo[ehKid](sess)
				for i := range tree.Kids {
					kid := &tree.Kids[i]
					ran("a child", &kid.ehBase, created)
					must(kids.Delete(ctx, kid))
					ran("a soft delete", &kid.ehBase, deleted)
					must(kids.Restore(ctx, kid))
					ran("Restore", &kid.ehBase, updated)
					must(kids.ForceDelete(ctx, kid))
					ran("ForceDelete", &kid.ehBase, deleted)
				}

				n, err := repo.Count(ctx)
				must(err)
				if err := repo.Create(ctx, &ehOwner{ehBase: ehBase{Stamp: "refuse BeforeCreate"}}); !errors.Is(err, errRefused) {
					t.Errorf("Create = %v, want the hook's error", err)
				}
				if after, err := repo.Count(ctx); err != nil || after != n {
					t.Errorf("a refused insert: %d rows, %v; want %d", after, err, n)
				}
				if err := repo.Create(ctx, &ehOwner{ehBase: ehBase{Stamp: "refuse AfterSave"}}); !errors.Is(err, errRefused) {
					t.Errorf("Create = %v, want the After hook's error", err)
				}
			}
			t.Run("DB", func(t *testing.T) { verbs(t, b.db) })
			dropTables(t, b.db, "eh_kids", "eh_owners")
			must(orm.AutoMigrateAll(ctx, b.db, []any{ehOwner{}, ehKid{}}))
			t.Run("Transaction", func(t *testing.T) {
				must(liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { verbs(t, tx); return nil }))
			})

			t.Run("NilPointer", func(t *testing.T) {
				p := &ehPointer{Name: "p"}
				must(orm.NewRepo[ehPointer](b.db).Create(ctx, p))
				if got, err := orm.NewRepo[ehPointer](b.db).Get(ctx, "pointer"); err != nil || got.Name != "p" || p.EhKey == nil || p.ID != "pointer" {
					t.Errorf("Get = %+v, %v after Create of %+v; want the key the hook set", got, err, p)
				}
			})
		})
	}
}
