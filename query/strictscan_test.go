package query

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// strictSession is a fakeSession with the strict-scan setting.
type strictSession struct {
	*fakeSession
	strict bool
}

func (s strictSession) StrictScan() bool { return s.strict }

type strictRow struct {
	ID     int64
	Name   string
	Hidden string `orm:"hidden,writeonly"`
}

// TestStrictScan: under strict scanning a read into a struct fails when a result
// column has no readable field or a readable field no result column; a projection
// may leave fields out; and a read of one column has nothing to match. Without
// it every one of these reads passes.
func TestStrictScan(t *testing.T) {
	ctx := context.Background()
	row := map[string]any{"id": int64(1), "name": "a", "hidden": "h", "extra": "x"}
	extra, missing := `result column "extra"`, `field Name ("name")`
	raw := func(s strictSession) error { _, err := Raw[strictRow](ctx, s, "q"); return err }
	sel := func(s strictSession) error { _, err := Select[strictRow](s).All(ctx); return err }
	first := func(s strictSession) error { _, err := Select[strictRow](s).First(ctx); return err }
	iter := func(s strictSession) error {
		for _, err := range Select[strictRow](s).Iter(ctx) {
			if err != nil {
				return err
			}
		}
		return nil
	}
	project := func(s strictSession) error {
		_, err := Select[strictRow](s).Project("whatever").All(ctx)
		return err
	}
	into := func(s strictSession) error {
		_, err := Into[strictRow, strictRow](ctx, Select[strictRow](s), Name("id"))
		return err
	}
	returning := func(s strictSession) error {
		_, err := Update[strictRow](s).Set(Col[string]("name").ToExpr("'a'")).Where("id = 1").Returning(ctx)
		return err
	}
	pluck := func(s strictSession) error {
		_, err := Pluck(ctx, Select[strictRow](s), Col[int64]("id"))
		return err
	}
	scalar := func(s strictSession) error { _, err := Raw[int64](ctx, s, "q"); return err }
	count := func(s strictSession) error { _, err := Select[strictRow](s).Count(ctx); return err }

	for _, c := range []struct {
		name string
		read func(strictSession) error
		cols []string
		want []string // substrings of the strict error; none: no error
	}{
		{"Raw exact", raw, []string{"id", "name"}, nil},
		{"Raw extra", raw, []string{"id", "name", "extra"}, []string{extra}},
		{"Raw missing", raw, []string{"id"}, []string{missing}},
		{"Raw both", raw, []string{"id", "extra"}, []string{extra, missing}},
		{"Raw unreadable", raw, []string{"id", "name", "hidden"}, []string{`result column "hidden"`}},
		{"Raw without a result", raw, nil, nil},
		{"All exact", sel, []string{"id", "name"}, nil},
		{"All missing", sel, []string{"id"}, []string{missing}},
		{"First extra", first, []string{"id", "name", "extra"}, []string{extra}},
		{"Iter missing", iter, []string{"id"}, []string{missing}},
		{"Iter exact", iter, []string{"id", "name"}, nil},
		{"Project fewer", project, []string{"id"}, nil},
		{"Project extra", project, []string{"id", "extra"}, []string{extra}},
		{"Into exact", into, []string{"id", "name"}, nil},
		{"Into missing", into, []string{"id"}, []string{missing}},
		{"Returning exact", returning, []string{"id", "name"}, nil},
		{"Returning missing", returning, []string{"id"}, []string{missing}},
		{"Pluck", pluck, []string{"id"}, nil},
		{"Raw scalar", scalar, []string{"id"}, nil},
		{"Count", count, []string{"id"}, nil},
	} {
		for _, rows := range []int{0, 2} {
			sess := &fakeSession{d: sqlgen.SQLite, result: func(string, []any) *fakeRows {
				r := &fakeRows{cols: c.cols}
				for range rows {
					vals := make([]any, len(c.cols))
					for i, col := range c.cols {
						vals[i] = row[col]
					}
					if len(vals) > 0 {
						r.data = append(r.data, vals)
					}
				}
				return r
			}}
			lax := c.read(strictSession{sess, false})
			if errors.Is(lax, liteorm.ErrNoRows) { // First of no rows
				lax = nil
			}
			if lax != nil {
				t.Errorf("%s, %d rows, not strict: %v", c.name, rows, lax)
			}
			err := c.read(strictSession{sess, true})
			if len(c.want) == 0 && err != nil {
				t.Errorf("%s, %d rows: %v; want no error", c.name, rows, err)
			}
			for _, want := range c.want {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s, %d rows: %v; want an error naming %s", c.name, rows, err, want)
				}
			}
		}
	}
}
