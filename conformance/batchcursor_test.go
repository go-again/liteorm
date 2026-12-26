package conformance_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"liteorm.org/orm"
)

// bcRef is a key that holds its text behind a slice.
type bcRef struct{ parts []string }

func (r bcRef) Value() (driver.Value, error) { return strings.Join(r.parts, "/"), nil }

func (r *bcRef) Scan(src any) error {
	switch s := src.(type) {
	case string:
		r.parts = strings.Split(s, "/")
	case []byte:
		r.parts = strings.Split(string(s), "/")
	default:
		return fmt.Errorf("bcRef: unexpected %T", src)
	}
	return nil
}

type bcRow[K any] struct {
	ID  K `orm:"id,pk,noauto,size:60"`
	Pos int
}

// TableName is one for each type of key, since a connection keeps the plans of its
// statements.
func (bcRow[K]) TableName() string {
	switch any(*new(K)).(type) {
	case []byte:
		return "bc_bytes"
	case bcRef:
		return "bc_valuer"
	}
	return "bc_int"
}

type bcJSONRow struct {
	ID  map[string]int `orm:"id,pk,size:60,codec:json"`
	Pos int
}

func (bcJSONRow) TableName() string { return "bc_codec" }

// bcHooked hides its key from the code that reads it.
type bcHooked struct {
	ID  int64
	Pos int
}

func (bcHooked) TableName() string { return "bc_hook" }

func (h *bcHooked) AfterFind(context.Context, *orm.Event[bcHooked]) error {
	h.ID = 0
	return nil
}

// TestFindInBatchesChangedBatch: whatever the callback or an AfterFind hook does to the
// batch and its rows, every row is handed out once.
func TestFindInBatchesChangedBatch(t *testing.T) {
	const n = 7
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			batchCursor(t, b, "int", func(r *bcRow[int64], i int) { r.ID, r.Pos = int64(i), (i*3)%n },
				func(r *bcRow[int64]) int { return r.Pos }, func(r *bcRow[int64]) { r.ID = 0 })
			batchCursor(t, b, "bytes", func(r *bcRow[[]byte], i int) { r.ID, r.Pos = fmt.Appendf(nil, "k%d", i), (i*3)%n },
				func(r *bcRow[[]byte]) int { return r.Pos }, func(r *bcRow[[]byte]) { r.ID[1] = '0' })
			batchCursor(t, b, "valuer", func(r *bcRow[bcRef], i int) { r.ID, r.Pos = bcRef{[]string{"a", fmt.Sprint(i)}}, (i*3)%n },
				func(r *bcRow[bcRef]) int { return r.Pos }, func(r *bcRow[bcRef]) { r.ID.parts[1] = "0" })
			batchCursor(t, b, "codec", func(r *bcJSONRow, i int) { r.ID, r.Pos = map[string]int{"k": i}, (i*3)%n },
				func(r *bcJSONRow) int { return r.Pos }, func(r *bcJSONRow) { r.ID["k"] = 0 })
			batchCursor(t, b, "hook", func(r *bcHooked, i int) { r.Pos = (i * 3) % n },
				func(r *bcHooked) int { return r.Pos }, func(*bcHooked) {})
		})
	}
}

// batchCursor scans seven rows of T, in the table bc_<name> and filled by fill, in batches of three, with callbacks
// that change what they get; rekey changes a row's key in place.
func batchCursor[T any](t *testing.T, b liveDB, name string, fill func(r *T, i int), pos func(*T) int, rekey func(*T)) {
	ctx := context.Background()
	t.Run(name, func(t *testing.T) {
		dropTables(t, b.db, "bc_"+name)
		t.Cleanup(func() { dropTables(t, b.db, "bc_"+name) })
		if err := orm.AutoMigrate[T](ctx, b.db); err != nil {
			t.Fatal(err)
		}
		repo := orm.NewRepo[T](b.db)
		for i := range 7 {
			var r T
			fill(&r, i+1)
			if err := repo.Create(ctx, &r); err != nil {
				t.Fatal(err)
			}
		}
		for what, change := range map[string]func([]T){
			"nothing": func([]T) {},
			"sort":    func(rows []T) { slices.SortFunc(rows, func(x, y T) int { return pos(&x) - pos(&y) }) },
			"reverse": func(rows []T) { slices.Reverse(rows) },
			"delete":  func(rows []T) { _ = slices.DeleteFunc(rows, func(r T) bool { return pos(&r)%2 == 0 }) },
			"clear":   func(rows []T) { clear(rows) },
			"rekey": func(rows []T) {
				for i := range rows {
					rekey(&rows[i])
				}
			},
		} {
			var got []int
			err := repo.FindInBatches(ctx, 3, func(rows []T) error {
				for i := range rows {
					got = append(got, pos(&rows[i]))
				}
				if len(got) > 20 {
					return errors.New("the scan doesn't end")
				}
				change(rows)
				return nil
			})
			slices.Sort(got)
			if err != nil || !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6}) {
				t.Errorf("%s: got rows %v, %v; want each once", what, got, err)
			}
		}
	})
}
