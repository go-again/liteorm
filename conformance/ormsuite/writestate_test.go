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
