package query

import (
	"context"
	"reflect"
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
	if err := capture.InsertValue(ctx, sess, ins, reflect.ValueOf(&misshaped{}).Elem()); !isTagErr(err) {
		t.Errorf("capture.Insert: %v", err)
	}
	if err := captureMany(ctx, sess, ins, []*misshaped{{}}); !isTagErr(err) {
		t.Errorf("capture.InsertMany: %v", err)
	}
	if _, _, err := Select[misshaped](sess).buildSQL(); !isTagErr(err) {
		t.Errorf("Select: %v", err)
	}
}
