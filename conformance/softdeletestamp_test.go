package conformance_test

import (
	"testing"
	"time"

	"liteorm.org/orm"
)

type stampedOnCreate struct {
	ID        int64      `orm:"id,pk,auto"`
	Changed   int64      `gorm:"column:changed;autoUpdateTime;<-:create"`
	Seen      int64      `gorm:"column:seen;autoUpdateTime"`
	DeletedAt *time.Time `orm:"deleted_at,soft_delete"`
}

func (stampedOnCreate) TableName() string { return "stamped_on_create" }

// TestSoftDeleteKeepsReadOnlyStamp soft-deletes and restores a row with an update time the
// model writes on create only: neither changes it.
func TestSoftDeleteKeepsReadOnlyStamp(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, "stamped_on_create")
			t.Cleanup(func() { dropTables(t, db, "stamped_on_create") })
			if err := orm.AutoMigrate[stampedOnCreate](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[stampedOnCreate](db)
			check := func(after string) {
				t.Helper()
				got, err := repo.IncludeDeleted().Get(ctx, 1)
				if err != nil {
					t.Fatal(err)
				}
				if got.Changed != 5 || got.Seen <= 5 {
					t.Errorf("after %s: changed %d, seen %d, want 5 and the time of the call", after, got.Changed, got.Seen)
				}
			}
			v := stampedOnCreate{Changed: 5, Seen: 5}
			if err := repo.Create(ctx, &v); err != nil {
				t.Fatal(err)
			}
			if err := repo.Delete(ctx, &v); err != nil {
				t.Fatal(err)
			}
			check("Delete")
			if err := repo.Restore(ctx, &v); err != nil {
				t.Fatal(err)
			}
			check("Restore")
			if _, err := repo.Where("id = ?", 1).DeleteMatching(ctx); err != nil {
				t.Fatal(err)
			}
			check("DeleteMatching")
		})
	}
}
