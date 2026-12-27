package query

import (
	"context"
	"reflect"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/sqlgen"
)

type capRow struct {
	ID   int64
	Name string
}

func (capRow) TableName() string { return "caps" }

type capPtrRow struct {
	ID   *int64
	Name string
}

func (capPtrRow) TableName() string { return "caps" }

type capStrRow struct {
	ID   string `db:"id,pk,autoincrement"`
	Name string
}

func (capStrRow) TableName() string { return "caps" }

func capInsert(n int) sqlgen.Insert {
	ins := sqlgen.Insert{Table: "caps", Columns: []string{"name"}}
	for i := range n {
		ins.Rows = append(ins.Rows, []any{string(rune('a' + i))})
	}
	return ins
}

// captureMany is capture.InsertMany for the structs that vs points to.
func captureMany[T any](ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, vs []*T) error {
	rvs := make([]reflect.Value, len(vs))
	for i, v := range vs {
		rvs[i] = reflect.ValueOf(v).Elem()
	}
	return capture.InsertMany(ctx, sess, ins, reflect.TypeFor[T](), rvs)
}

// TestCaptureInsertManyAssignsByInputOrder: returned keys arrive in an
// arbitrary order; they are sorted and assigned in input order, and a result with
// the wrong number of keys is an error.
func TestCaptureInsertManyAssignsByInputOrder(t *testing.T) {
	ctx := context.Background()
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
		t.Run(d.Name(), func(t *testing.T) {
			fs := &fakeSession{d: d, result: func(string, []any) *fakeRows { return keyRows("id", 12, 11, 10) }}
			vs := []*capRow{{Name: "a"}, {Name: "b"}, {Name: "c"}}
			if err := captureMany(ctx, fs, capInsert(3), vs); err != nil {
				t.Fatal(err)
			}
			for i, v := range vs {
				if want := int64(10 + i); v.ID != want {
					t.Errorf("vs[%d].ID = %d, want %d", i, v.ID, want)
				}
			}

			pvs := []*capPtrRow{{Name: "a"}, {Name: "b"}, {Name: "c"}}
			if err := captureMany(ctx, fs, capInsert(3), pvs); err != nil {
				t.Errorf("pointer key: %v", err)
			}
			for i, v := range pvs {
				if want := int64(10 + i); v.ID == nil || *v.ID != want {
					t.Errorf("pointer key vs[%d].ID = %v, want %d", i, v.ID, want)
				}
			}

			short := &fakeSession{d: d, result: func(string, []any) *fakeRows { return keyRows("id", 2, 1) }}
			if err := captureMany(ctx, short, capInsert(3), []*capRow{{}, {}, {}}); err == nil {
				t.Error("2 keys returned for 3 rows should be an error")
			}
			long := &fakeSession{d: d, result: func(string, []any) *fakeRows { return keyRows("id", 3, 2, 1) }}
			if err := captureMany(ctx, long, capInsert(2), []*capRow{{}, {}}); err == nil {
				t.Error("3 keys returned for 2 rows should be an error")
			}
		})
	}
}

// TestCaptureInsertManyNonIntegerKey: a non-integer generated key can't be
// matched to rows by order, so a multi-row batch is rejected before it runs; a
// single row is captured.
func TestCaptureInsertManyNonIntegerKey(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.Postgres, result: func(string, []any) *fakeRows {
		return &fakeRows{cols: []string{"id"}, data: [][]any{{"k1"}}}
	}}
	if err := captureMany(ctx, fs, capInsert(2), []*capStrRow{{}, {}}); err == nil {
		t.Error("a multi-row batch with a non-integer generated key should be rejected")
	}
	if len(fs.queries) != 0 {
		t.Errorf("rejected batch ran %d statements", len(fs.queries))
	}
	one := []*capStrRow{{}}
	if err := captureMany(ctx, fs, capInsert(1), one); err != nil {
		t.Fatal(err)
	}
	if one[0].ID != "k1" {
		t.Errorf("single-row key = %q, want k1", one[0].ID)
	}
}

// TestCapturingInsertOutputTable: on SQL Server the capture runs as one batch
// whose table variable is typed from the key's Go type.
func TestCapturingInsertOutputTable(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.MSSQL, result: func(string, []any) *fakeRows { return keyRows("id", 7) }}
	v := &capRow{Name: "a"}
	if err := capture.InsertValue(ctx, fs, capInsert(1), reflect.ValueOf(v).Elem()); err != nil {
		t.Fatal(err)
	}
	if v.ID != 7 {
		t.Errorf("ID = %d, want 7", v.ID)
	}
	if q := fs.queries[0]; !strings.HasPrefix(q, "DECLARE @inserted TABLE ([id] BIGINT); INSERT INTO [caps]") || !strings.HasSuffix(q, "; SELECT [id] FROM @inserted") {
		t.Errorf("capture batch: %s", q)
	}
}
