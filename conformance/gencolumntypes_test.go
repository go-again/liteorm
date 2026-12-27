package conformance_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/gen"
	"liteorm.org/query"
)

// TestGeneratedColumnTypes: the field that FromDB derives for a column has a type that holds
// its values, written and read back.
func TestGeneratedColumnTypes(t *testing.T) {
	ctx := t.Context()
	type column struct {
		sqlType string
		values  []any // of the field's type
	}
	clock := time.Date(1, 1, 1, 23, 59, 58, 0, time.UTC)
	point := append([]byte{0, 0, 0, 0, 1, 12, 0, 0, 0, 0, 0, 0, 0xf0, 0x3f}, make([]byte, 8)...) // (1, 0)
	mysql := []column{
		{"BIGINT UNSIGNED", []any{uint64(0), uint64(1<<63 - 1)}},
		{"BIGINT", []any{int64(-1 << 63), int64(1<<63 - 1)}},
		{"INT UNSIGNED", []any{int64(1<<32 - 1)}},
		{"BIT(1)", []any{true, false}},
		{"BIT(12)", []any{[]byte{0x0a, 0xbc}}},
		{"TIME", []any{"-12:30:00", "838:59:59"}},
		{"YEAR", []any{int64(0), int64(1901), int64(2155)}},
	}
	columns := map[conformance.BackendID][]column{
		conformance.BackendSQLite: {{"TIME", []any{"23:59:58"}}, {"BIGINT", []any{int64(-1 << 63)}}, {"BIGINT UNSIGNED", []any{uint64(1<<63 - 1)}}},
		conformance.BackendPostgres: {
			{"BIT(1)", []any{"1", "0"}},
			{"BIT(4)", []any{"1010"}},
			{"BIT VARYING(8)", []any{"", "10101"}},
			{"BOOLEAN", []any{true, false}},
			{"TIME", []any{clock}},
			{"TIMETZ", []any{"23:59:58+02"}},
			{"TIME(3) WITH TIME ZONE", []any{"23:59:58.123-05:30"}},
		},
		conformance.BackendMySQL:   mysql,
		conformance.BackendMariaDB: mysql,
		conformance.BackendMSSQL: {
			{"BIT", []any{true, false}},
			{"TIME", []any{clock}},
			{"IMAGE", []any{[]byte{0xff, 0x00}, []byte{}}},
			{"HIERARCHYID", []any{[]byte{0x5b, 0x40}}}, // /1/2/
			{"GEOMETRY", []any{point}},
			{"GEOGRAPHY", []any{append([]byte{0xe6, 0x10}, point[2:]...)}},
		},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			for i, c := range columns[b.id] {
				table := fmt.Sprintf("gc_types%d", i)
				dropTables(t, b.db, table)
				t.Cleanup(func() { dropTables(t, b.db, table) })
				execAll(t, b.db, "CREATE TABLE "+table+" (v "+c.sqlType+" NOT NULL)")
				models, err := gen.FromDB(ctx, b.db, table)
				if err != nil {
					t.Fatal(err)
				}
				want := strings.ReplaceAll(reflect.TypeOf(c.values[0]).String(), "uint8", "byte")
				if got := models[0].Fields[0].GoType; got != want {
					t.Errorf("%s: the field is a %s, want %s", c.sqlType, got, want)
				}
				for _, v := range c.values {
					got, err := gcRoundTrip(ctx, b.db, table, v)
					if at, ok := v.(time.Time); ok && err == nil {
						v, got = at.Format(time.TimeOnly), got.(time.Time).Format(time.TimeOnly)
					}
					if err != nil || !reflect.DeepEqual(got, v) {
						t.Errorf("%s: read %v, %v; want %v", c.sqlType, got, err, v)
					}
				}
			}
		})
	}
}

type gcRow[T any] struct {
	V T `db:"v"`
}

// gcRoundTrip writes v into the empty table through a field of v's type and reads it back.
func gcRoundTrip(ctx context.Context, db *liteorm.DB, table string, v any) (any, error) {
	switch v := v.(type) {
	case bool:
		return gcRoundTripOf(ctx, db, table, v)
	case int64:
		return gcRoundTripOf(ctx, db, table, v)
	case uint64:
		return gcRoundTripOf(ctx, db, table, v)
	case string:
		return gcRoundTripOf(ctx, db, table, v)
	case []byte:
		return gcRoundTripOf(ctx, db, table, v)
	case time.Time:
		return gcRoundTripOf(ctx, db, table, v)
	}
	return nil, fmt.Errorf("no field for a %T", v)
}

func gcRoundTripOf[T any](ctx context.Context, db *liteorm.DB, table string, v T) (any, error) {
	if _, err := db.Exec(ctx, "DELETE FROM "+table); err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, "INSERT INTO "+table+" (v) VALUES ("+string(db.Dialect().AppendPlaceholder(nil, 1))+")", v); err != nil {
		return nil, err
	}
	row, err := query.Select[gcRow[T]](db).From(table).First(ctx)
	return row.V, err
}
