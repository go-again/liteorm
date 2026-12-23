package scan

import (
	"errors"
	"reflect"
	"testing"
)

// failingRows fail after their values with err, from Err or from the last Scan.
type failingRows struct {
	*closeRows
	err    error
	inScan bool
	n      int
}

func (r *failingRows) Scan(dest ...any) error {
	r.n++
	if r.inScan && r.n == 2 {
		return r.err
	}
	return r.closeRows.Scan(dest...)
}

func (r *failingRows) Err() error {
	if r.inScan {
		return nil
	}
	return r.err
}

// TestReadersReturnNoRowsWithAnError: a reader that fails part way returns none
// of the rows it had read, and closes the rows.
func TestReadersReturnNoRowsWithAnError(t *testing.T) {
	boom := errors.New("boom")
	elem := reflect.TypeFor[curModel]()
	for name, read := range map[string]func(r Rows) (int, error){
		"All":        func(r Rows) (int, error) { v, err := All[curModel](r, CheckNone); return len(v), err },
		"AllReflect": func(r Rows) (int, error) { v, err := AllReflect(r, elem, CheckNone); return v.Len(), err },
		"AllKeyedReflect": func(r Rows) (int, error) {
			k, v, err := AllKeyedReflect(r, "__key", elem, CheckNone)
			return len(k) + v.Len(), err
		},
	} {
		for _, inScan := range []bool{false, true} {
			rows := &failingRows{closeRows: curRows(), err: boom, inScan: inScan}
			if n, err := read(rows); !errors.Is(err, boom) || n != 0 {
				t.Errorf("%s (scan error %v) = %d values, %v; want none and the error", name, inScan, n, err)
			}
			if !rows.closed {
				t.Errorf("%s left its rows open", name)
			}
		}
	}
	for _, inScan := range []bool{false, true} {
		rows := &failingRows{closeRows: &closeRows{valueRows: &valueRows{cols: []string{"n"}, vals: [][]any{{int64(1)}, {int64(2)}}}}, err: boom, inScan: inScan}
		if v, err := Scalars[int64](rows); !errors.Is(err, boom) || v != nil {
			t.Errorf("Scalars (scan error %v) = %v, %v; want nil and the error", inScan, v, err)
		}
	}
}
