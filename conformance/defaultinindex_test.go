package conformance_test

import (
	"testing"
	"time"

	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type diSlot struct {
	ID        int64
	Code      string     `orm:"code,size:20,uniqueindex:di_slot"`
	Day       time.Time  `orm:"day,notnull,omitzero,default:CURRENT_TIMESTAMP(6),uniqueindex:di_slot"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (diSlot) TableName() string { return "di_slots" }

// TestDefaultInLiveIndex: a column that the server computes is written as DEFAULT where it is
// in the unique index of a soft-delete model, whose functional index MySQL fills too early
// otherwise.
func TestDefaultInLiveIndex(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendMySQL && b.id != conformance.BackendMariaDB {
			continue // another default expression
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "di_slots")
			t.Cleanup(func() { dropTables(t, b.db, "di_slots") })
			if err := orm.AutoMigrate[diSlot](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			o, q := orm.NewRepo[diSlot](b.db), query.NewRepo[diSlot](b.db)
			first := diSlot{Code: "a"}
			for what, err := range map[string]error{
				"Create":          o.Create(ctx, &first),
				"CreateInBatches": o.CreateInBatches(ctx, []*diSlot{{Code: "b"}, {Code: "c", Day: at}, {Code: "d"}}, 10),
				"orm Upsert":      o.Upsert(ctx, &diSlot{Code: "e"}, query.OnConflict("code").DoNothing()),
				"Insert":          q.Insert(ctx, &diSlot{Code: "f"}),
				"InsertMany":      q.InsertMany(ctx, []diSlot{{Code: "g"}, {Code: "h", Day: at}}),
				"InsertIfAbsent":  func() error { _, err := q.InsertIfAbsent(ctx, &diSlot{Code: "i"}, "code"); return err }(),
			} {
				if err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			if first.ID == 0 || first.Day.IsZero() {
				t.Errorf("Create read back %+v, want the key and the day", first)
			}
			now, err := query.Select[diSlot](b.db).Filter(query.Col[time.Time]("day").Gt(at.AddDate(1, 0, 0))).Count(ctx)
			all, err2 := query.Select[diSlot](b.db).Count(ctx)
			if err != nil || err2 != nil || now != 7 || all != 9 {
				t.Errorf("%d rows of %d have the server's time, %v, %v; want 7 of 9", now, all, err, err2)
			}
		})
	}
}
