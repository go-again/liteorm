package scan

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
)

type curModel struct {
	ID     int64
	Name   string
	Active bool
	Tags   []string `orm:"tags,codec:json"`
	Hidden string   `orm:"hidden,writeonly"`
}

type curPtrEmbed struct {
	ID        int64
	*CurAddr  `orm:"prefix:a_"`
	Untouched string
}

// CurAddr is embedded by pointer: a read allocates it when a column maps to it.
type CurAddr struct{ City string }

type curBadTag struct {
	Name string `orm:"type:text"`
}

// closeRows wraps rows with a Columns error and records Close.
type closeRows struct {
	*valueRows
	colErr error
	closed bool
}

func (r *closeRows) Columns() ([]string, error) { return r.cols, r.colErr }
func (r *closeRows) Close() error               { r.closed = true; return nil }

func curRows() *closeRows {
	return &closeRows{valueRows: &valueRows{
		cols: []string{"__key", "id", "name", "active", "tags", "hidden", "unknown"},
		vals: [][]any{
			{int64(10), int64(1), "a", int64(1), `["x","y"]`, "h", "?"},
			{int64(20), int64(2), "b", int64(0), nil, "h", "?"},
		},
	}}
}

// TestReadersAgree: every whole-row reader maps the same rows to the same
// values — codecs decoded, unknown and unreadable columns discarded — and
// closes its rows.
func TestReadersAgree(t *testing.T) {
	want := []curModel{{ID: 1, Name: "a", Active: true, Tags: []string{"x", "y"}}, {ID: 2, Name: "b"}}
	check := func(name string, rows *closeRows, got any, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v; want %+v", name, got, err, want)
		}
		if !rows.closed {
			t.Errorf("%s left its rows open", name)
		}
	}
	elem := reflect.TypeFor[curModel]()

	rows := curRows()
	all, err := All[curModel](rows, Mode{})
	check("All", rows, all, err)

	rows = curRows()
	var streamed []curModel
	for v, e := range Iter[curModel](t.Context(), rows, Mode{}) {
		if e != nil {
			err = e
		}
		streamed = append(streamed, v)
	}
	check("Iter", rows, streamed, err)

	rows = curRows()
	refl, err := AllReflect(rows, elem, Mode{})
	check("AllReflect", rows, refl.Interface(), err)

	rows = curRows()
	keys, items, err := AllKeyedReflect(rows, "__key", elem, Mode{})
	check("AllKeyedReflect", rows, items.Interface(), err)
	if !slices.Equal(keys, []any{int64(10), int64(20)}) {
		t.Errorf("keys = %v, want [10 20]", keys)
	}

	rows = curRows()
	rows.Next()
	var one curModel
	if err := Into(rows, reflect.ValueOf(&one).Elem()); err != nil || !reflect.DeepEqual(one, want[0]) {
		t.Errorf("Into = %+v, %v; want %+v", one, err, want[0])
	}
	if rows.closed {
		t.Error("Into closed the caller's rows")
	}
}

// TestKeyColumnNamedLikeAField: the association key column goes to the keys
// only, even when elem has a column of that name.
func TestKeyColumnNamedLikeAField(t *testing.T) {
	rows := &valueRows{cols: []string{"a_city", "id"}, vals: [][]any{{"k", int64(1)}}}
	keys, items, err := AllKeyedReflect(rows, "a_city", reflect.TypeFor[curPtrEmbed](), Mode{})
	if err != nil {
		t.Fatal(err)
	}
	got := items.Interface().([]curPtrEmbed)
	if len(keys) != 1 || keys[0] != "k" || got[0].ID != 1 || got[0].CurAddr != nil {
		t.Errorf("keys = %v, items = %+v; want key k and no allocated embed", keys, got)
	}
}

// TestReadersReportPreludeErrors: a misshaped model and a failing Columns call
// come back from every reader before any row is read.
func TestReadersReportPreludeErrors(t *testing.T) {
	const badTag = "liteorm: model curBadTag: field Name: the first orm tag token is the column name; did you mean orm:\"name,type:text\"?"
	colErr := errors.New("no columns")

	for _, c := range []struct {
		name string
		bad  func(Rows) error
		cols func(Rows) error
	}{
		{
			"All",
			func(r Rows) error { _, err := All[curBadTag](r, Mode{}); return err },
			func(r Rows) error { _, err := All[curModel](r, Mode{}); return err },
		},
		{
			"Iter",
			func(r Rows) error { return iterErr[curBadTag](r) },
			func(r Rows) error { return iterErr[curModel](r) },
		},
		{
			"Into",
			func(r Rows) error { return Into(r, reflect.ValueOf(new(curBadTag)).Elem()) },
			func(r Rows) error { return Into(r, reflect.ValueOf(new(curModel)).Elem()) },
		},
		{
			"AllReflect",
			func(r Rows) error { _, err := AllReflect(r, reflect.TypeFor[curBadTag](), Mode{}); return err },
			func(r Rows) error { _, err := AllReflect(r, reflect.TypeFor[curModel](), Mode{}); return err },
		},
		{
			"AllKeyedReflect",
			func(r Rows) error {
				_, _, err := AllKeyedReflect(r, "k", reflect.TypeFor[curBadTag](), Mode{})
				return err
			},
			func(r Rows) error {
				_, _, err := AllKeyedReflect(r, "k", reflect.TypeFor[curModel](), Mode{})
				return err
			},
		},
	} {
		if err := c.bad(curRows()); err == nil || err.Error() != badTag {
			t.Errorf("%s of a misshaped model = %v, want %q", c.name, err, badTag)
		}
		rows := curRows()
		rows.colErr = colErr
		if err := c.cols(rows); !errors.Is(err, colErr) {
			t.Errorf("%s with failing Columns = %v, want %v", c.name, err, colErr)
		}
		if rows.i != 0 {
			t.Errorf("%s read a row after Columns failed", c.name)
		}
	}
}

// iterErr drains Iter and returns its only error.
func iterErr[T any](r Rows) error {
	var last error
	n := 0
	for _, err := range Iter[T](context.Background(), r, Mode{}) {
		last = err
		n++
	}
	if n != 1 {
		return errors.New("Iter should yield the error once")
	}
	return last
}
