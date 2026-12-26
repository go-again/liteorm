package sqladapter

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"liteorm.org/internal/typedarg"
)

// scanGuards keeps a panic of the caller's code, a Scanner or a codec, from passing through
// Rows.Scan of database/sql. That one doesn't give back the lock it scans under then, and
// Close, which the unwinding calls next, waits for it for good.
type scanGuards struct {
	cols     []guardedType
	dest     []any       // what Rows.Scan gets, when a column needs a guard
	guards   []scanGuard // of the columns that need one
	panicked bool
	value    any // of the panic
}

// guardedType says whether the destination of a column, of the type typ, needs a guard.
type guardedType struct {
	typ  reflect.Type
	need bool
}

// scanGuard is the destination of one column.
type scanGuard struct {
	done bool // it has the value of the current row
	dest any
	all  *scanGuards
}

var errScanPanicked = errors.New("liteorm: a scan destination panicked")

// scanRow is Scan of the rows, raising a panic of a destination once that has returned.
// again is for a second scan of the current row, which passes over the destinations of the
// caller's code that have their value: a Scan method may add to what it holds.
func (r *rowsAdapter) scanRow(dest []any, again bool) error {
	g := &r.guards
	if len(g.cols) != len(dest) {
		g.cols, g.guards = make([]guardedType, len(dest)), nil
	}
	some := false
	for i, d := range dest {
		c := &g.cols[i]
		if t := reflect.TypeOf(d); t != c.typ {
			c.typ, c.need = t, runsCallersCode(t)
		}
		some = some || c.need
	}
	if !some {
		return r.closed(r.rows.Scan(dest...))
	}
	if g.guards == nil {
		g.dest, g.guards = make([]any, len(dest)), make([]scanGuard, len(dest))
	}
	for i, d := range dest {
		c := &g.guards[i]
		c.done = c.done && again
		if g.dest[i] = d; g.cols[i].need {
			c.dest, c.all, g.dest[i] = d, g, c
		}
	}
	err := r.rows.Scan(g.dest...)
	if g.panicked {
		v := g.value
		g.panicked, g.value = false, nil
		panic(v)
	}
	return r.closed(err)
}

// closed returns err, the error of a method of the rows, with the one that closed them, if
// any. When the end of a transaction's context does, database/sql says only that they are.
func (r *rowsAdapter) closed(err error) error {
	if err == nil {
		return nil
	}
	if why := r.norm(r.rows.Err()); why != nil && !errors.Is(err, why) {
		return fmt.Errorf("%w: %w", why, err)
	}
	return err
}

// runsCallersCode reports whether database/sql calls a Scan method of the program for a
// destination of the type t: its own, or one behind the pointers it allocates.
func runsCallersCode(t reflect.Type) bool {
	if t == nil {
		return false
	}
	if runs, ok := callersCode.Load(t); ok {
		return runs.(bool)
	}
	runs := scansItself(t)
	callersCode.Store(t, runs)
	return runs
}

var callersCode sync.Map // of what runsCallersCode returned, by reflect.Type

func scansItself(t reflect.Type) bool {
	for ; t.Kind() == reflect.Pointer; t = t.Elem() {
		if t.Implements(scannerType) {
			// sql.Null[T] may hold a Scanner; the others, like sql.NullString, don't.
			e := t.Elem()
			return e.PkgPath() != "database/sql" || strings.Contains(e.Name(), "[")
		}
	}
	return t.Implements(scannerType) && !t.Implements(ownScannerType)
}

var ownScannerType = reflect.TypeFor[typedarg.OwnScanner]()

func (g *scanGuard) Scan(src any) (err error) {
	if g.done {
		return nil
	}
	done := false
	defer func() {
		if !done {
			if v := recover(); v != nil {
				g.all.panicked, g.all.value, err = true, v, errScanPanicked
			}
		}
	}()
	err = scanBehindPointers(g.dest, src)
	done = true
	g.done = err == nil
	return err
}

// scanBehindPointers gives src to dest, a Scanner, or to the one behind the pointers of
// dest, which it allocates, or sets to nil for NULL, as database/sql does.
func scanBehindPointers(dest, src any) error {
	if s, ok := dest.(sql.Scanner); ok {
		return s.Scan(src)
	}
	p := reflect.ValueOf(dest)
	if p.IsNil() {
		return errors.New("liteorm: the scan destination is a nil pointer")
	}
	v := p.Elem()
	if src == nil {
		v.SetZero()
		return nil
	}
	v.Set(reflect.New(v.Type().Elem()))
	return scanBehindPointers(v.Interface(), src)
}
