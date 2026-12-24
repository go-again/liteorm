package scan

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

type checkBase struct {
	Note string
}

type checkModel struct {
	ID         int64
	*checkBase            // skipped: reflect cannot allocate it
	Base       checkBase  `orm:"embedded,prefix:b_"`
	Owner      *checkBase // an association needs no column
}

// TestCheckReaders: every reader of rows holds the result's columns to its
// check, embedded fields included and the key column of a keyed read excepted.
func TestCheckReaders(t *testing.T) {
	elem := reflect.TypeFor[checkModel]()
	readers := map[string]func(Rows, Check) error{
		"All": func(r Rows, c Check) error { _, err := All[checkModel](r, Mode{Check: c}); return err },
		"Iter": func(r Rows, c Check) error {
			for _, err := range Iter[checkModel](t.Context(), r, Mode{Check: c}) {
				if err != nil {
					return err
				}
			}
			return nil
		},
		"AllReflect": func(r Rows, c Check) error { _, err := AllReflect(r, elem, Mode{Check: c}); return err },
		"AllKeyedReflect": func(r Rows, c Check) error {
			_, _, err := AllKeyedReflect(keyedRows{r}, "__k", elem, Mode{Check: c})
			return err
		},
	}
	for name, read := range readers {
		for _, c := range []struct {
			cols           []string
			columns, exact string // the substring of each check's error, "" for none
		}{
			{[]string{"id", "b_note"}, "", ""},
			{[]string{"id"}, "", `no result column for field Note ("b_note")`},
			{[]string{"id", "b_note", "x"}, `no readable field for result column "x"`, `no readable field for result column "x"`},
			{nil, "", ""},
		} {
			for check, want := range map[Check]string{CheckNone: "", CheckColumns: c.columns, CheckExact: c.exact} {
				rows := &closeRows{valueRows: &valueRows{cols: c.cols}}
				err := read(rows, check)
				if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
					t.Errorf("%s of %v under %v: %v; want %q", name, c.cols, check, err, want)
				}
				if !rows.closed {
					t.Errorf("%s of %v under %v left its rows open", name, c.cols, check)
				}
			}
		}
	}
}

// keyedRows adds the key column to a result.
type keyedRows struct{ Rows }

func (r keyedRows) Columns() ([]string, error) {
	cols, err := r.Rows.Columns()
	return append([]string{"__k"}, cols...), err
}

// TestCheckKeepsDriverError: an error the driver reports once the rows are read
// is returned instead of the mismatch of a result it described incompletely.
func TestCheckKeepsDriverError(t *testing.T) {
	boom := errors.New("boom")
	rows := &failingRows{closeRows: &closeRows{valueRows: &valueRows{cols: []string{"x"}}}, err: boom}
	if _, err := All[checkModel](rows, Mode{Check: CheckExact}); !errors.Is(err, boom) {
		t.Errorf("All = %v, want the driver's error", err)
	}
}

func TestCheckString(t *testing.T) {
	for c, want := range map[Check]string{CheckNone: "none", CheckColumns: "columns", CheckExact: "exact", 9: "Check(9)"} {
		if c.String() != want {
			t.Errorf("String = %q, want %q", c.String(), want)
		}
	}
}
