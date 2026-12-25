package liteorm

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// oneColRows are rows of one int64 column. lateErr is an error the backend
// reports only once the rows are closed.
type oneColRows struct {
	vals    []int64
	nextErr error
	lateErr error
	i       int
	closed  int
}

func (r *oneColRows) Next() bool                 { r.i++; return r.nextErr == nil && r.i <= len(r.vals) }
func (r *oneColRows) Columns() ([]string, error) { return []string{"n"}, nil }
func (r *oneColRows) Close() error               { r.closed++; return nil }
func (r *oneColRows) Values() ([]any, error)     { return []any{r.vals[r.i-1]}, nil }
func (r *oneColRows) Err() error {
	if r.closed > 0 && r.lateErr != nil {
		return r.lateErr
	}
	return r.nextErr
}
func (r *oneColRows) Scan(dest ...any) error {
	p, ok := dest[0].(*int64)
	if !ok {
		return errors.New("bad destination")
	}
	*p = r.vals[r.i-1]
	return nil
}

// rowsConn answers every query with rows, or err.
type rowsConn struct {
	fakeConn
	rows *oneColRows
	err  error
}

func (c *rowsConn) QueryContext(context.Context, string, ...any) (Rows, error) {
	if c.err != nil {
		return nil, c.err
	}
	return c.rows, nil
}
func (c *rowsConn) BeginTx(context.Context, TxOptions) (Tx, error) { return rowsTx{c: c}, nil }

type rowsTx struct {
	fakeTx
	c *rowsConn
}

func (t rowsTx) QueryContext(ctx context.Context, q string, args ...any) (Rows, error) {
	return t.c.QueryContext(ctx, q, args...)
}

// TestQueryRowContext covers Row on a DB and on a transaction: the value, each
// deferred error, the rows closed, and one observer event per call.
func TestQueryRowContext(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	var n int64
	var s string
	var raw sql.RawBytes
	for name, c := range map[string]struct {
		rows oneColRows
		err  error
		dest any
		want error // nil: the scan succeeds with 7
		any  bool  // any error will do
	}{
		"one row":               {rows: oneColRows{vals: []int64{7}}, dest: &n},
		"further rows":          {rows: oneColRows{vals: []int64{7, 8}}, dest: &n},
		"no row":                {dest: &n, want: ErrNoRows},
		"query error":           {err: boom, dest: &n, want: boom},
		"error before a row":    {rows: oneColRows{nextErr: boom}, dest: &n, want: boom},
		"error after the row":   {rows: oneColRows{vals: []int64{7}, lateErr: boom}, dest: &n, want: boom},
		"scan error":            {rows: oneColRows{vals: []int64{7}}, dest: &s, any: true},
		"raw bytes destination": {rows: oneColRows{vals: []int64{7}}, dest: &raw, any: true},
	} {
		for _, inTx := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/db", true: "/tx"}[inTx], func(t *testing.T) {
				rows := c.rows
				var seen []string
				o := &recObserver{name: "o", seen: &seen}
				db := New(&rowsConn{rows: &rows, err: c.err}, sqlgen.SQLite, WithObserver(o))
				query := db.QueryRowContext
				if inTx {
					tx, err := db.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					query = tx.QueryRowContext
				}
				n = 0
				row := query(ctx, "SELECT n", 1)
				if !errors.Is(row.Err(), c.err) {
					t.Errorf("Err = %v, want %v", row.Err(), c.err)
				}
				err := row.Scan(c.dest)
				switch {
				case c.any:
					if err == nil {
						t.Error("Scan = nil, want an error")
					}
				case !errors.Is(err, c.want):
					t.Errorf("Scan = %v, want %v", err, c.want)
				case c.want == nil && n != 7:
					t.Errorf("scanned %d, want 7", n)
				}
				if c.err == nil && rows.closed == 0 {
					t.Error("the rows were left open")
				}
				if want := []string{"o:before", "o:after"}; !slices.Equal(seen, want) {
					t.Errorf("observer calls = %v, want %v", seen, want)
				}
				if early := cmp.Or(c.err, c.rows.nextErr); !errors.Is(o.aftr[0].Err, early) {
					t.Errorf("event error = %v, want %v", o.aftr[0].Err, early)
				}
				if ev := o.aftr[0]; ev.Op != OpQuery || ev.SQL != "SELECT n" || len(ev.Args) != 1 {
					t.Errorf("event = %+v", ev)
				}
			})
		}
	}
}
