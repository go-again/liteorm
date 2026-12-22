package query

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/internal/capture"
	"liteorm.org/internal/sqlgen"
)

// misshaped has an orm tag whose first token is an option, not a column name.
type misshaped struct {
	ID   int64 `orm:"pk,autoincrement"`
	Name string
}

// TestEntryPointsRejectMisshapedModel: every entry point that builds SQL over a
// model reports its tag error before building or running anything.
func TestEntryPointsRejectMisshapedModel(t *testing.T) {
	ctx := context.Background()
	sess := mockSession{d: sqlgen.SQLite}
	isTagErr := func(err error) bool {
		return err != nil && strings.Contains(err.Error(), "the first orm tag token is the column name")
	}
	if _, _, err := FromSubquery[misshaped](sess, "s", Select[tuser](sess)).buildSQL(); !isTagErr(err) {
		t.Errorf("FromSubquery: %v", err)
	}
	ins := sqlgen.Insert{Table: "misshaped", Columns: []string{"name"}, Rows: [][]any{{"x"}}}
	if err := capture.Insert(ctx, sess, ins, &misshaped{}); !isTagErr(err) {
		t.Errorf("capture.Insert: %v", err)
	}
	if err := capture.InsertMany(ctx, sess, ins, []*misshaped{{}}); !isTagErr(err) {
		t.Errorf("capture.InsertMany: %v", err)
	}
	if _, _, err := Select[misshaped](sess).buildSQL(); !isTagErr(err) {
		t.Errorf("Select: %v", err)
	}
}

// TestRawNonStructIsAnError: Raw over a non-struct T returns an error instead of
// panicking.
func TestRawNonStructIsAnError(t *testing.T) {
	sess := &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"n"}, data: [][]any{{int64(1)}}}
	}}
	if _, err := Raw[int64](context.Background(), sess, "SELECT 1 AS n"); err == nil || !strings.Contains(err.Error(), "not a struct") {
		t.Fatalf("Raw[int64]: %v", err)
	}
}
