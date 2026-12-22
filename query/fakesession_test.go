package query

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// fakeSession records every statement it is handed and answers QueryContext with
// the rows produced by result (nil result: no rows).
type fakeSession struct {
	d       dialect.Dialect
	queries []string
	args    [][]any
	result  func(q string, args []any) *fakeRows
	// affected is the rows-affected count every ExecContext reports.
	affected int64
}

func (f *fakeSession) QueryContext(_ context.Context, q string, args ...any) (liteorm.Rows, error) {
	f.queries = append(f.queries, q)
	f.args = append(f.args, args)
	if f.result == nil {
		return &fakeRows{}, nil
	}
	return f.result(q, args), nil
}

func (f *fakeSession) ExecContext(_ context.Context, q string, args ...any) (liteorm.Result, error) {
	f.queries = append(f.queries, q)
	f.args = append(f.args, args)
	return fakeResult(f.affected), nil
}

func (f *fakeSession) Dialect() dialect.Dialect { return f.d }
func (f *fakeSession) Logger() *slog.Logger     { return slog.Default() }

type fakeResult int64

func (r fakeResult) RowsAffected() int64 { return int64(r) }

// fakeRows is an in-memory liteorm.Rows over fixed column names and values.
type fakeRows struct {
	cols []string
	data [][]any
	i    int
}

func (r *fakeRows) Next() bool                 { r.i++; return r.i <= len(r.data) }
func (r *fakeRows) Columns() ([]string, error) { return r.cols, nil }
func (r *fakeRows) Close() error               { return nil }
func (r *fakeRows) Err() error                 { return nil }
func (r *fakeRows) Values() ([]any, error)     { return r.data[r.i-1], nil }

func (r *fakeRows) Scan(dest ...any) error {
	row := r.data[r.i-1]
	if len(dest) != len(row) {
		return fmt.Errorf("fakeRows: %d destinations for %d columns", len(dest), len(row))
	}
	for i, d := range dest {
		if s, ok := d.(sql.Scanner); ok {
			if err := s.Scan(row[i]); err != nil {
				return err
			}
			continue
		}
		dv := reflect.ValueOf(d).Elem()
		sv := reflect.ValueOf(row[i])
		if !sv.Type().ConvertibleTo(dv.Type()) {
			return fmt.Errorf("fakeRows: cannot scan %T into %s", row[i], dv.Type())
		}
		dv.Set(sv.Convert(dv.Type()))
	}
	return nil
}

// keyRows returns one single-column row per key.
func keyRows(col string, keys ...int64) *fakeRows {
	r := &fakeRows{cols: []string{col}}
	for _, k := range keys {
		r.data = append(r.data, []any{k})
	}
	return r
}
