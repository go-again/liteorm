package conformance_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// otMoment is stored as a time, NULL for the zero one.
type otMoment time.Time

func (m otMoment) Value() (driver.Value, error) {
	if time.Time(m).IsZero() {
		return nil, nil
	}
	return time.Time(m), nil
}

func (m *otMoment) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*m = otMoment{}
	case time.Time:
		*m = otMoment(v)
	default:
		return fmt.Errorf("a moment is a time, not %T", src)
	}
	return nil
}

// otDay is stored as the text of its day.
type otDay time.Time

func (d otDay) Value() (driver.Value, error) { return time.Time(d).Format(time.DateOnly), nil }

func (d *otDay) Scan(src any) error {
	t, err := time.Parse(time.DateOnly, fmt.Sprintf("%s", src))
	*d = otDay(t)
	return err
}

type otRow struct {
	ID        int64
	Name      string    `orm:"name,size:20,uniqueindex:ux_ot_name"`
	CreatedAt otMoment  `orm:"created_at,autocreatetime"`
	UpdatedAt *otMoment `orm:"updated_at,autoupdatetime"`
	Day       otDay     `orm:"day,size:20,autoupdatetime"`
	DeletedAt *otDay    `orm:"deleted_at,size:20,soft_delete"`
}

func (otRow) TableName() string { return "ot_rows" }

// TestStampOwnTimeTypes: a field of a type defined over time.Time is stamped by every
// write that stamps one of the time itself, and stored as its Value says.
func TestStampOwnTimeTypes(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "ot_rows")
			t.Cleanup(func() { dropTables(t, b.db, "ot_rows") })
			now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
			db := liteorm.New(b.db.Querier(), b.db.Dialect(), liteorm.WithClock(func() time.Time { return now }))
			if err := orm.AutoMigrate[otRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			rows := orm.NewRepo[otRow](db)
			check := func(step, name string, created, updated time.Time, deleted string) {
				t.Helper()
				got, err := rows.IncludeDeleted().Where("name = ?", name).First(ctx)
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				del := ""
				if got.DeletedAt != nil {
					del = time.Time(*got.DeletedAt).Format(time.DateOnly)
				}
				if !time.Time(got.CreatedAt).Equal(created) || got.UpdatedAt == nil || !time.Time(*got.UpdatedAt).Equal(updated) ||
					time.Time(got.Day).Format(time.DateOnly) != updated.Format(time.DateOnly) || del != deleted {
					t.Errorf("%s: created %v, updated %v, day %v, deleted %q; want %v, %v and %q", step,
						time.Time(got.CreatedAt), got.UpdatedAt, time.Time(got.Day), del, created, updated, deleted)
				}
			}
			start := now
			one := &otRow{Name: "one"}
			if err := rows.Create(ctx, one); err != nil {
				t.Fatal(err)
			}
			if !time.Time(one.CreatedAt).Equal(now) {
				t.Errorf("the struct holds %v, want %v", time.Time(one.CreatedAt), now)
			}
			check("Create", "one", now, now, "")
			if err := rows.CreateInBatches(ctx, []*otRow{{Name: "two"}, {Name: "three"}}, 1); err != nil {
				t.Fatal(err)
			}
			check("CreateInBatches", "three", now, now, "")

			now = now.Add(24 * time.Hour)
			if err := rows.Update(ctx, one); err != nil {
				t.Fatal(err)
			}
			check("Update", "one", start, now, "")
			if err := rows.Upsert(ctx, &otRow{Name: "two"}, query.OnConflict("name").DoUpdate("updated_at", "day")); err != nil {
				t.Fatal(err)
			}
			check("Upsert", "two", start, now, "")

			now = now.Add(24 * time.Hour)
			if err := rows.Delete(ctx, one); err != nil {
				t.Fatal(err)
			}
			check("Delete", "one", start, now, "2031-02-05")
			if one.DeletedAt == nil {
				t.Error("Delete left the struct's DeletedAt empty")
			}
			if _, err := rows.Where("name = ?", "three").DeleteMatching(ctx); err != nil {
				t.Fatal(err)
			}
			check("DeleteMatching", "three", start, now, "2031-02-05")
			if n, err := rows.Count(ctx); err != nil || n != 1 {
				t.Errorf("%d live rows, %v; want 1", n, err)
			}
			if err := rows.Restore(ctx, one); err != nil {
				t.Fatal(err)
			}
			check("Restore", "one", start, now, "")
			if ch, err := orm.Diff[otRow](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff of the table just made: %+v, %v", ch, err)
			}
		})
	}
}
