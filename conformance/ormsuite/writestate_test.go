package ormsuite

import (
	"context"
	"testing"
	"time"

	"liteorm.org/orm"
)

// A soft Delete leaves the caller's struct holding the deletion time it wrote,
// which is the value the row reads back with.
func TestSoftDeleteStampsTheStruct(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	repo := orm.NewRepo[User](DB)
	u := &User{Name: "del-stamp"}
	mustCreate(t, u)
	if err := repo.Delete(ctx, u); err != nil {
		t.Fatal(err)
	}
	if !u.DeletedAt.Valid {
		t.Fatal("DeletedAt not set in memory after a soft delete")
	}
	got, err := repo.IncludeDeleted().Get(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := got.DeletedAt.Time.Sub(u.DeletedAt.Time).Abs(); !got.DeletedAt.Valid || d > time.Second {
		t.Errorf("stored DeletedAt = %v, in memory %v", got.DeletedAt, u.DeletedAt)
	}
}

// Linking a target that was never created (zero key) is an error, and no target
// in the call is linked.
func TestAssociationAppendZeroKeyTarget(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	u := seedUser(t, "assoc-zero", Config{})
	p := &Pet{Name: "az-p1"}
	mustCreate(t, p)
	pets, err := orm.AssociationOf[User, Pet](DB, u, "Pets")
	if err != nil {
		t.Fatal(err)
	}
	if err := pets.Attach(ctx, p, &Pet{Name: "az-unsaved"}); err == nil {
		t.Error("Attach with a zero-key target succeeded")
	}
	if n, _ := pets.Count(ctx); n != 0 {
		t.Errorf("has-many Count after a rejected Attach = %d, want 0", n)
	}
	en := &Language{Code: "az-en", Name: "en"}
	mustCreate(t, en)
	langs, err := orm.AssociationOf[User, Language](DB, u, "Languages")
	if err != nil {
		t.Fatal(err)
	}
	if err := langs.Attach(ctx, en, &Language{Code: "az-unsaved"}); err == nil {
		t.Error("many-to-many Attach with a zero-key target succeeded")
	}
	if n, _ := langs.Count(ctx); n != 0 {
		t.Errorf("many-to-many Count after a rejected Attach = %d, want 0", n)
	}
}

// Linking to an owner that was never created is an error, and the target keeps
// the owner it has.
func TestAssociationAppendZeroKeyOwner(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	u := seedUser(t, "assoc-zero-owner", Config{})
	p := &Pet{Name: "azo-p1"}
	mustCreate(t, p)
	pets, err := orm.AssociationOf[User, Pet](DB, u, "Pets")
	if err != nil {
		t.Fatal(err)
	}
	if err := pets.Attach(ctx, p); err != nil {
		t.Fatal(err)
	}
	unsaved, err := orm.AssociationOf[User, Pet](DB, &User{Name: "azo-unsaved"}, "Pets")
	if err != nil {
		t.Fatal(err)
	}
	if err := unsaved.Attach(ctx, p); err == nil {
		t.Error("Attach to an unsaved owner succeeded")
	}
	if err := unsaved.Replace(ctx, p); err == nil {
		t.Error("Replace on an unsaved owner succeeded")
	}
	if n, err := pets.Count(ctx); err != nil || n != 1 {
		t.Errorf("Count on the original owner = %d, %v; want 1", n, err)
	}
}

// Attach leaves the target's nullable foreign key set in memory, so a later
// Update of the same struct keeps the link.
func TestAssociationAppendThenUpdateKeepsLink(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	p := &Pet{Name: "atu-pet"}
	mustCreate(t, p)
	toy := &Toy{Name: "atu-toy"}
	mustCreate(t, toy)
	toys, err := orm.AssociationOf[Pet, Toy](DB, p, "Toys")
	if err != nil {
		t.Fatal(err)
	}
	if err := toys.Attach(ctx, toy); err != nil {
		t.Fatal(err)
	}
	if toy.OwnerID.Int64 != p.ID || !toy.OwnerID.Valid {
		t.Errorf("OwnerID after Attach = %+v, want %d", toy.OwnerID, p.ID)
	}
	toy.Name = "atu-renamed"
	if err := orm.NewRepo[Toy](DB).Update(ctx, toy); err != nil {
		t.Fatal(err)
	}
	if n, err := toys.Count(ctx); err != nil || n != 1 {
		t.Errorf("Count after Update = %d, %v; want 1", n, err)
	}
}
