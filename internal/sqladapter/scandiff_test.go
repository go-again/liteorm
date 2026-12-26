package sqladapter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// diffServer is a driver whose every query returns the same rows.
type diffServer struct{ rows [][]driver.Value }

func (s *diffServer) Connect(context.Context) (driver.Conn, error) { return diffConn{s}, nil }
func (*diffServer) Driver() driver.Driver                          { return nil }

type diffConn struct{ s *diffServer }

func (diffConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (diffConn) Close() error                        { return nil }
func (diffConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
func (c diffConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &diffRows{s: c.s}, nil
}

type diffRows struct {
	s *diffServer
	n int
}

func (r *diffRows) Columns() []string { return make([]string, len(r.s.rows[0])) }
func (*diffRows) Close() error        { return nil }
func (r *diffRows) Next(dest []driver.Value) error {
	if r.n == len(r.s.rows) {
		return io.EOF
	}
	copy(dest, r.s.rows[r.n])
	r.n++
	return nil
}

func valueText(src any) string { return fmt.Sprintf("%T:%v", src, src) }

type (
	diffAppends []string             // adds each value to those it has
	diffPanics  struct{ got string } // panics on some values
	diffFails   struct{ got string } // refuses some values
	diffEmbeds  struct{ sql.NullString }
	diffString  string
	diffInt     int64
)

func (s *diffAppends) Scan(src any) error {
	*s = append(*s, valueText(src))
	return nil
}

func (s *diffPanics) Scan(src any) error {
	t := valueText(src)
	if len(t)%3 == 0 {
		panic("panic on " + t)
	}
	s.got += t
	return nil
}

func (s *diffFails) Scan(src any) error {
	t := valueText(src)
	if len(t)%3 == 0 {
		return errors.New("refused " + t)
	}
	s.got += t
	return nil
}

var diffTypes = []reflect.Type{
	reflect.TypeFor[int64](), reflect.TypeFor[*int64](), reflect.TypeFor[**int64](),
	reflect.TypeFor[int8](), reflect.TypeFor[uint16](), reflect.TypeFor[float64](),
	reflect.TypeFor[string](), reflect.TypeFor[*string](), reflect.TypeFor[bool](),
	reflect.TypeFor[*bool](), reflect.TypeFor[[]byte](), reflect.TypeFor[*[]byte](),
	reflect.TypeFor[any](), reflect.TypeFor[diffString](), reflect.TypeFor[*diffInt](),
	reflect.TypeFor[time.Time](), reflect.TypeFor[*time.Time](), reflect.TypeFor[chan int](),
	reflect.TypeFor[sql.NullString](), reflect.TypeFor[*sql.NullInt64](), reflect.TypeFor[sql.NullTime](),
	reflect.TypeFor[sql.Null[int64]](), reflect.TypeFor[sql.Null[diffAppends]](),
	reflect.TypeFor[sql.Null[diffPanics]](), reflect.TypeFor[*sql.Null[diffFails]](),
	reflect.TypeFor[diffAppends](), reflect.TypeFor[*diffAppends](), reflect.TypeFor[**diffAppends](),
	reflect.TypeFor[diffPanics](), reflect.TypeFor[*diffPanics](), reflect.TypeFor[**diffPanics](),
	reflect.TypeFor[diffFails](), reflect.TypeFor[*diffFails](),
	reflect.TypeFor[diffEmbeds](), reflect.TypeFor[*diffEmbeds](),
}

func diffValue(r *rand.Rand) driver.Value {
	switch r.IntN(8) {
	case 0, 1:
		return nil
	case 2:
		return int64(r.IntN(400) - 100)
	case 3:
		return float64(r.IntN(9)) / 2
	case 4:
		return r.IntN(2) == 0
	case 5:
		return []byte(fmt.Sprint(r.IntN(2000)))
	case 6:
		return time.Date(2020, 1, 1+r.IntN(20), 3, 4, 5, 0, time.UTC)
	}
	return fmt.Sprint(r.IntN(3000))
}

// scanOutcome scans and returns the error or the panic as text.
func scanOutcome(scan func(...any) error, dest []any) (out string, panicked bool) {
	defer func() {
		if p := recover(); p != nil {
			out, panicked = fmt.Sprint("panic: ", p), true
		}
	}()
	return fmt.Sprint(scan(dest...)), false
}

// TestScanAgreesWithDatabaseSQL scans random rows into random destinations, with rows of a
// pool and with those of database/sql: the values, errors and panics are the same, and the
// rows can be closed after a panic.
func TestScanAgreesWithDatabaseSQL(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 77))
		cols := 1 + r.IntN(5)
		s := &diffServer{}
		for range 1 + r.IntN(5) {
			row := make([]driver.Value, cols)
			for i := range row {
				row[i] = diffValue(r)
			}
			s.rows = append(s.rows, row)
		}
		db := sql.OpenDB(s)
		ours, err := NewPool(db, Config{Dialect: sqlgen.SQLite}).QueryContext(t.Context(), "SELECT")
		if err != nil {
			t.Fatal(err)
		}
		plain, err := db.QueryContext(t.Context(), "SELECT")
		if err != nil {
			t.Fatal(err)
		}
		a, b := make([]any, cols), make([]any, cols)
		for n := 0; ours.Next() && plain.Next(); n++ {
			for i := range a {
				if n == 0 || r.IntN(2) == 0 { // else the destination of the row before
					typ := diffTypes[r.IntN(len(diffTypes))]
					a[i], b[i] = reflect.New(typ).Interface(), reflect.New(typ).Interface()
				}
			}
			got, _ := scanOutcome(ours.Scan, a)
			want, panicked := scanOutcome(plain.Scan, b)
			// The one error with words of its own.
			same := got == want || strings.Contains(got, "cannot store a") && strings.Contains(want, "unsupported Scan")
			if !same || !reflect.DeepEqual(a, b) {
				t.Errorf("seed %d, row %v into %T:\n%s\nwant\n%s", seed, s.rows[n], a, got, want)
				for i := range a {
					t.Logf("%T: %+v, want %+v", a[i], reflect.ValueOf(a[i]).Elem(), reflect.ValueOf(b[i]).Elem())
				}
				break
			}
			if panicked { // the plain rows keep their lock and can't be used any more
				break
			}
		}
		closed := make(chan error, 1)
		go func() { closed <- ours.Close() }()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Fatalf("seed %d: Close doesn't return", seed)
		}
	}
}
