package conformance_test

import (
	"context"
	"database/sql"
	"testing"

	"liteorm.org/orm"
)

type asdOwner struct {
	ID    int64
	Name  string
	Kids  []asdKid  `orm:"fk:owner_id"`
	Notes []asdNote `orm:"polymorphic:Owner"`
}

func (asdOwner) TableName() string { return "asd_owners" }

type asdKid struct {
	ID      int64
	Name    string
	OwnerID *int64
}

func (asdKid) TableName() string { return "asd_kids" }

type asdNote struct {
	ID        int64
	Name      string
	OwnerID   sql.NullInt64
	OwnerType string
}

func (asdNote) TableName() string { return "asd_notes" }

// TestAssociationDeleteKeepsOtherLinks: Delete leaves a target of another owner alone, and
// its struct says so, whatever it said before: a later Update of the struct doesn't change
// the link.
func TestAssociationDeleteKeepsOtherLinks(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"asd_notes", "asd_kids", "asd_owners"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{asdOwner{}, asdKid{}, asdNote{}}); err != nil {
				t.Fatal(err)
			}
			one, two := asdOwner{Name: "one"}, asdOwner{Name: "two"}
			for _, o := range []*asdOwner{&one, &two} {
				if err := orm.NewRepo[asdOwner](b.db).Create(ctx, o); err != nil {
					t.Fatal(err)
				}
			}
			kids := orm.NewRepo[asdKid](b.db)
			rel, err := orm.AssociationOf[asdOwner, asdKid](b.db, &one, "Kids")
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				name              string
				row, struct_, end *int64 // the owner in the row, in the struct, and in both afterward
			}{
				{"own", &one.ID, &one.ID, nil},
				{"own, stale struct with another owner", &one.ID, &two.ID, nil},
				{"own, stale struct without an owner", &one.ID, nil, nil},
				{"another's", &two.ID, &two.ID, &two.ID},
				{"another's, stale struct", &two.ID, &one.ID, &two.ID},
				{"nobody's, stale struct", nil, &one.ID, nil},
			} {
				kid, own := asdKid{Name: "k", OwnerID: c.row}, asdKid{Name: "own", OwnerID: &one.ID}
				for _, k := range []*asdKid{&kid, &own} {
					if err := kids.Create(ctx, k); err != nil {
						t.Fatal(err)
					}
				}
				kid.OwnerID = c.struct_
				if err := rel.Detach(ctx, &kid, &own, &kid); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				if own.OwnerID != nil {
					t.Errorf("%s: the owner's target beside it still has owner %d", c.name, *own.OwnerID)
				}
				if err := kids.Update(ctx, &kid); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				row, err := kids.Get(ctx, kid.ID)
				if err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				if got, want := orZero(row.OwnerID), orZero(c.end); got != want {
					t.Errorf("%s: after Delete and Update of the struct the row has owner %d, want %d", c.name, got, want)
				}
			}
			unsaved := asdKid{Name: "new", OwnerID: &one.ID}
			if err := rel.Detach(ctx, &unsaved); err != nil || unsaved.OwnerID != nil {
				t.Errorf("a target without a row: owner %v, %v", unsaved.OwnerID, err)
			}

			notes := orm.NewRepo[asdNote](b.db)
			note := asdNote{Name: "n", OwnerID: sql.NullInt64{Int64: one.ID, Valid: true}, OwnerType: "others"}
			if err := notes.Create(ctx, &note); err != nil {
				t.Fatal(err)
			}
			noteRel, err := orm.AssociationOf[asdOwner, asdNote](b.db, &one, "Notes")
			if err != nil {
				t.Fatal(err)
			}
			if err := noteRel.Detach(ctx, &note); err != nil {
				t.Fatal(err)
			}
			if note.OwnerID.Int64 != one.ID || note.OwnerType != "others" {
				t.Errorf("the note of another owner type is now %+v", note)
			}
		})
	}
}

func orZero(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}
