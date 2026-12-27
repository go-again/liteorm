package conformance_test

import (
	"context"
	"testing"

	"liteorm.org/orm"
)

type asrShelf struct {
	ID    int64
	Name  string
	Slots []asrSlot `orm:"fk:shelf_id"`
	Notes []asrNote `orm:"fk:shelf_id"`
}

func (asrShelf) TableName() string { return "asr_shelves" }

type asrSlot struct {
	Row     int64 `orm:"slot_row,pk"`
	Col     int64 `orm:"slot_col,pk"`
	ShelfID *int64
}

func (asrSlot) TableName() string { return "asr_slots" }

type asrNote struct {
	Body    string
	ShelfID *int64
}

func (asrNote) TableName() string { return "asr_notes" }

// TestAssociationClearWithoutSingleKey: Clear needs only the foreign key of the targets, so
// it takes those with a composite primary key, or none. Calls that name targets don't.
func TestAssociationClearWithoutSingleKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"asr_slots", "asr_notes", "asr_shelves"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{asrShelf{}, asrSlot{}, asrNote{}}); err != nil {
				t.Fatal(err)
			}
			shelves := make([]asrShelf, 2)
			for i := range shelves {
				n := int64(i)
				shelves[i].Slots = []asrSlot{{Row: n, Col: 1}, {Row: n, Col: 2}}
				shelves[i].Notes = []asrNote{{Body: "a"}, {Body: "b"}}
				if err := orm.NewRepo[asrShelf](b.db).CreateWithRelations(ctx, &shelves[i]); err != nil {
					t.Fatal(err)
				}
			}
			slots := func(i int) *orm.Association[asrShelf, asrSlot] {
				a, err := orm.AssociationOf[asrShelf, asrSlot](b.db, &shelves[i], "Slots")
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			notes := func(i int) *orm.Association[asrShelf, asrNote] {
				a, err := orm.AssociationOf[asrShelf, asrNote](b.db, &shelves[i], "Notes")
				if err != nil {
					t.Fatal(err)
				}
				return a
			}
			if err := slots(0).Clear(ctx); err != nil {
				t.Errorf("composite key: %v", err)
			}
			if err := notes(0).Clear(ctx); err != nil {
				t.Errorf("no key: %v", err)
			}
			for i, want := range []int64{0, 2} {
				if n, err := slots(i).Count(ctx); err != nil || n != want {
					t.Errorf("shelf %d has %d slots, %v, want %d", i, n, err, want)
				}
				if n, err := notes(i).Count(ctx); err != nil || n != want {
					t.Errorf("shelf %d has %d notes, %v, want %d", i, n, err, want)
				}
			}
			slot := &shelves[1].Slots[0]
			for name, call := range map[string]func(context.Context, ...*asrSlot) error{
				"Attach": slots(1).Attach, "Detach": slots(1).Detach, "Replace": slots(1).Replace,
			} {
				if err := call(ctx, slot); err == nil {
					t.Errorf("%s of a target with a composite key: no error", name)
				}
			}
		})
	}
}
