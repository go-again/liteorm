package scan

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// Check is how closely the columns of a result must match the fields of the type
// its rows are read into. A mismatch is the error of the whole read, whether or
// not the result has rows.
type Check uint8

const (
	// CheckNone reads what matches: a result column no readable field maps to is
	// discarded, and a field with no result column keeps its zero value.
	CheckNone Check = iota
	// CheckColumns requires a readable field for every result column.
	CheckColumns
	// CheckExact requires that, and a result column for every readable field.
	CheckExact
)

// checkNames are the checks' names, indexed by check.
var checkNames = []string{"none", "columns", "exact"}

// String returns the check's name: "none", "columns" or "exact"; a value outside
// the set renders as "Check(n)".
func (c Check) String() string {
	if int(c) < len(checkNames) {
		return checkNames[c]
	}
	return "Check(" + strconv.Itoa(int(c)) + ")"
}

// Mode is how rows are read into values of a struct type. The zero Mode checks no
// columns and refuses a NULL its field can't hold.
type Mode struct {
	Check Check
	// NullAsZero sets a field that can't hold a NULL to its zero value instead of
	// failing on one.
	NullAsZero bool
}

// ModeFor returns the mode sess reads rows in: strict is its check when sess asks
// for strict scanning, through a StrictScan method that reports true, and it reads
// NULL as zero when a NullAsZero method does.
func ModeFor(sess any, strict Check) Mode {
	var m Mode
	if s, ok := sess.(interface{ StrictScan() bool }); ok && s.StrictScan() {
		m.Check = strict
	}
	if s, ok := sess.(interface{ NullAsZero() bool }); ok {
		m.NullAsZero = s.NullAsZero()
	}
	return m
}

// mismatch returns the error of reading the columns cols into p's type under
// check, or nil. It names every result column without a readable field and every
// readable field without a column. A result with no columns, as of a statement
// that returns no rows, has nothing to check.
func (p *plan) mismatch(cols []string, check Check) error {
	if check == CheckNone || len(cols) == 0 {
		return nil
	}
	var unread, unfilled []string
	have := make(map[string]bool, len(cols))
	for _, c := range cols {
		have[c] = true
		if fi, ok := p.byDB[c]; !ok || !p.fields[fi].access.Read {
			unread = append(unread, strconv.Quote(c))
		}
	}
	if check == CheckExact {
		for i := range p.fields {
			if f := &p.fields[i]; f.access.Read && !have[f.db] {
				unfilled = append(unfilled, fmt.Sprintf("%s (%q)", p.typ.FieldByIndex(f.index).Name, f.db))
			}
		}
	}
	var details []string
	if len(unread) > 0 {
		details = append(details, "no readable field for result column "+strings.Join(unread, ", "))
	}
	if len(unfilled) > 0 {
		details = append(details, "no result column for field "+strings.Join(unfilled, ", "))
	}
	if details == nil {
		return nil
	}
	return errors.New("liteorm: strict scan into " + p.typ.String() + ": " + strings.Join(details, "; "))
}

// OneColumn reports whether a value of type t is read from a single result
// column rather than from a row of them: every type but a struct that is neither
// time.Time, a type some driver scans by itself (see valueStructs) nor a
// sql.Scanner, itself or through pointers.
func OneColumn(t reflect.Type) bool {
	if t = derefType(t); t.Kind() != reflect.Struct || t == timeType {
		return true
	}
	if _, ok := valueStructs[t]; ok {
		return true
	}
	return reflect.PointerTo(t).Implements(scannerType)
}
