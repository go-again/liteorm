package conformance_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type ckNote struct {
	ID        int64
	CreatedAt time.Time    `orm:"created_at,autocreatetime"`
	UpdatedAt time.Time    `orm:"updated_at,autoupdatetime"`
	Seen      int64        `orm:"seen,autoupdatetime:milli"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ckNote) TableName() string { return "ck_notes" }

// TestClock: the times the orm package writes on its own are those of the handle's
// clock, in the model and in the row, in a transaction too.
func TestClock(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ck_notes")
			t.Cleanup(func() { dropTables(t, b.db, "ck_notes") })
			now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.FixedZone("X", 3*60*60))
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrate[ckNote](ctx, db); err != nil {
				t.Fatal(err)
			}
			notes := orm.NewRepo[ckNote](db)
			created := now
			// check compares the model and its row with the expected times.
			check := func(step string, v ckNote, updated, deleted time.Time) {
				t.Helper()
				row, err := query.Select[ckNote](db).Filter(query.Col[int64]("id").Eq(v.ID)).First(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for name, got := range map[string]ckNote{"model": v, "row": row} {
					if !got.CreatedAt.Equal(created) || !got.UpdatedAt.Equal(updated) || got.Seen != updated.UnixMilli() ||
						got.DeletedAt.Valid == deleted.IsZero() || got.DeletedAt.Valid && !got.DeletedAt.Time.Equal(deleted) {
						t.Errorf("%s: the %s is %+v, want created %v, updated %v, deleted %v", step, name, got, created, updated, deleted)
					}
				}
			}

			var n ckNote
			if err := notes.Create(ctx, &n); err != nil {
				t.Fatal(err)
			}
			if n.CreatedAt != now {
				t.Errorf("CreatedAt = %v, want the clock's own time %v", n.CreatedAt, now)
			}
			check("Create", n, now, time.Time{})

			now = now.Add(time.Hour)
			if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
				return orm.NewRepo[ckNote](tx).Update(ctx, &n)
			}); err != nil {
				t.Fatal(err)
			}
			check("Update", n, now, time.Time{})

			now = now.Add(time.Hour)
			if err := notes.Delete(ctx, &n); err != nil {
				t.Fatal(err)
			}
			check("Delete", n, now, now)

			now = now.Add(time.Hour)
			if err := notes.Restore(ctx, &n); err != nil {
				t.Fatal(err)
			}
			check("Restore", n, now, time.Time{})
		})
	}
}
