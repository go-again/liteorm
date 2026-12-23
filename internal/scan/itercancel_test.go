package scan

import (
	"context"
	"errors"
	"testing"
)

type iterRow struct{ ID int64 }

// bufferedRows hands out n rows it holds already, whatever the context.
func bufferedRows(n int) *closeRows {
	r := &valueRows{cols: []string{"id"}}
	for i := range n {
		r.vals = append(r.vals, []any{int64(i + 1)})
	}
	return &closeRows{valueRows: r}
}

// TestIterStopsWhenContextDone: once the context is done no buffered row is
// yielded; its error is the last pair, with a zero value. A result that was read
// to its end is complete, so it ends without an error.
func TestIterStopsWhenContextDone(t *testing.T) {
	for _, c := range []struct{ cancelAt, wantRows, wantErrs int }{
		{cancelAt: 2, wantRows: 2, wantErrs: 1},
		{cancelAt: 5, wantRows: 5, wantErrs: 0},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		rows := bufferedRows(5)
		got, errs := 0, 0
		for v, err := range Iter[iterRow](ctx, rows, CheckNone) {
			if err != nil {
				if errs++; !errors.Is(err, context.Canceled) || v != (iterRow{}) {
					t.Errorf("cancel at %d: ended with %+v, %v; want a zero row and context.Canceled", c.cancelAt, v, err)
				}
				continue
			}
			if got++; got == c.cancelAt {
				cancel()
			}
		}
		cancel()
		if got != c.wantRows || errs != c.wantErrs || !rows.closed {
			t.Errorf("cancel at %d: %d rows, %d errors, closed %v; want %d rows, %d errors, closed", c.cancelAt, got, errs, rows.closed, c.wantRows, c.wantErrs)
		}
	}
}

// failingScan fails every Scan, as a driver does once its rows are closed.
type failingScan struct{ *closeRows }

func (failingScan) Scan(...any) error { return errors.New("rows are closed") }

// TestIterReportsContextErrorOnce: a scan that fails because the context ended
// yields the context's error, once.
func TestIterReportsContextErrorOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var errs []error
	for _, err := range Iter[iterRow](ctx, failingScan{bufferedRows(3)}, CheckNone) {
		errs = append(errs, err)
	}
	if len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Errorf("yielded %v, want context.Canceled once", errs)
	}
}
