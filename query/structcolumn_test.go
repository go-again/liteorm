package query

import (
	"context"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// clockTime is a struct that is neither a sql.Scanner nor a driver.Valuer.
type clockTime struct{ Hour, Minute int }

type clockRow struct {
	ID int64
	At clockTime `db:"at"`
}

type clockPtrRow struct {
	At *clockTime `db:"at"`
}

// TestStructColumnIsNotDropped: a field of a plain struct type whose tag names a
// column is read as that column, never skipped: Raw returns the driver's error,
// and a builder refuses the model before running anything.
func TestStructColumnIsNotDropped(t *testing.T) {
	ctx := context.Background()
	sess := &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"at"}, data: [][]any{{time.Unix(0, 0)}}}
	}}
	if rows, err := Raw[clockRow](ctx, sess, "SELECT at"); err == nil {
		t.Errorf("Raw = %+v, nil; want the scan error", rows)
	}
	if rows, err := Raw[clockPtrRow](ctx, sess, "SELECT at"); err == nil {
		t.Errorf("Raw into a pointer = %+v, nil; want the scan error", rows)
	}
	sess.queries = nil
	_, selErr := Select[clockRow](sess).All(ctx)
	_, updErr := Update[clockRow](sess).Where("1 = 1").Exec(ctx)
	_, getErr := NewRepo[clockRow](sess).Get(ctx, 1)
	for op, err := range map[string]error{
		"Select":      selErr,
		"Update":      updErr,
		"Repo.Get":    getErr,
		"Repo.Insert": NewRepo[clockRow](sess).Insert(ctx, &clockRow{}),
	} {
		if err == nil || !strings.Contains(err.Error(), "field At:") || !strings.Contains(err.Error(), "query.clockTime") {
			t.Errorf("%s: %v; want an error naming the field and its type", op, err)
		}
	}
	if len(sess.queries) != 0 {
		t.Errorf("statements ran: %q", sess.queries)
	}
}
