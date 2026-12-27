package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
)

// txDB opens the test database with connections that name says are of this test, and makes
// the table pgtx_rows.
func txDB(t testing.TB, name string, conns int32) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres transaction tests")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = conns
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	db, err := postgres.OpenConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	t.Cleanup(func() {
		mustExec(t, db, "DROP TABLE IF EXISTS pgtx_rows")
		go func() { defer close(closed); _ = db.Close() }()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Error("Close waits for a connection that nobody gives back")
		}
	})
	mustExec(t, db, "DROP TABLE IF EXISTS pgtx_rows")
	mustExec(t, db, "CREATE TABLE pgtx_rows (id bigint, name text)")
	return db
}

func mustExec(t testing.TB, sess liteorm.Session, stmt string, args ...any) {
	t.Helper()
	if _, err := sess.ExecContext(context.Background(), stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func queryInt(t testing.TB, sess liteorm.Session, stmt string, args ...any) (n int64) {
	t.Helper()
	rows, err := sess.QueryContext(context.Background(), stmt, args...)
	if err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("%s: no row, %v", stmt, rows.Err())
	}
	if err := rows.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantIdle fails the test unless the pool gets all its connections back and the server has
// no transaction of them open.
func wantIdle(t testing.TB, db *liteorm.DB, name string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		stats, _ := db.Stats()
		busy := int64(-1)
		if stats.InUse == 0 {
			busy = queryInt(t, db, "SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND pid <> pg_backend_pid() AND state <> 'idle'", name)
		}
		if busy == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections in use, %d busy on the server", stats.InUse, busy)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func within(t *testing.T, what string, limit time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(limit):
		buf := make([]byte, 1<<20)
		t.Fatalf("%s takes longer than %v\n%s", what, limit, buf[:runtime.Stack(buf, true)])
	}
}

// slowSource gives rows for CopyFrom until its context ends or it has given n.
type slowSource struct {
	n, i  int
	id    int64
	pause time.Duration
	each  func()
}

func (s *slowSource) Next() bool {
	time.Sleep(s.pause)
	if s.each != nil {
		s.each()
	}
	s.i++
	return s.i <= s.n
}
func (s *slowSource) Values() ([]any, error) { return []any{s.id, "copied"}, nil }
func (s *slowSource) Err() error             { return nil }

// TestTransactionEndsWithContext: when the context of Begin ends, the transaction is rolled
// back and its connection given back, whatever runs on it with another context and though
// nobody ends it. What follows on the handle is refused with the context's error.
func TestTransactionEndsWithContext(t *testing.T) {
	bg := context.Background()
	const name = "pgtx_ends"
	db := txDB(t, name, 2)
	sleep := func(sess liteorm.Session) error {
		_, err := sess.ExecContext(bg, "SELECT pg_sleep(30)")
		return err
	}
	states := map[string]func(tx *liteorm.BoundTx) error{
		"idle":        func(*liteorm.BoundTx) error { return nil },
		"a statement": func(tx *liteorm.BoundTx) error { return sleep(tx) },
		"a statement in a savepoint": func(tx *liteorm.BoundTx) error {
			sp, err := tx.Begin(bg)
			if err != nil {
				return err
			}
			return sleep(sp)
		},
		"a read": func(tx *liteorm.BoundTx) error {
			rows, err := tx.QueryContext(bg, "SELECT g, pg_sleep(0.05) FROM generate_series(1, 1000) g")
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			return rows.Err()
		},
		"open rows": func(tx *liteorm.BoundTx) error {
			rows, err := tx.QueryContext(bg, "SELECT g, repeat('x', 1000) FROM generate_series(1, 100000) g")
			if err != nil || !rows.Next() {
				return errors.Join(err, errors.New("no rows"))
			}
			return nil
		},
		"a batch": func(tx *liteorm.BoundTx) error {
			raw, _ := postgres.Tx(tx)
			b := &pgx.Batch{}
			b.Queue("SELECT 1")
			b.Queue("SELECT pg_sleep(30)")
			return raw.SendBatch(bg, b).Close()
		},
		"a COPY": func(tx *liteorm.BoundTx) error {
			raw, _ := postgres.Tx(tx)
			_, err := raw.CopyFrom(bg, pgx.Identifier{"pgtx_rows"}, []string{"id", "name"}, &slowSource{n: 30000, pause: time.Millisecond})
			return err
		},
		"other code's statement": func(tx *liteorm.BoundTx) error {
			raw, _ := postgres.Tx(tx)
			var s string
			return raw.QueryRow(bg, "SELECT pg_sleep(30)::text").Scan(&s)
		},
	}
	for state, reach := range states {
		for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
			for option, opts := range map[string]liteorm.TxOptions{"default": {}, "serializable": {IsoLevel: liteorm.IsoSerializable}} {
				t.Run(fmt.Sprintf("%s/%v/%s", state, want, option), func(t *testing.T) {
					mustExec(t, db, "DELETE FROM pgtx_rows")
					ctx, cancel := context.WithTimeout(bg, 150*time.Millisecond)
					defer cancel()
					if want == context.Canceled {
						ctx, cancel = context.WithCancel(bg)
						defer time.AfterFunc(100*time.Millisecond, cancel).Stop()
					}
					tx, err := db.BeginTx(ctx, opts)
					if err != nil {
						t.Fatal(err)
					}
					mustExec(t, tx, "INSERT INTO pgtx_rows VALUES (1, 'x')")
					within(t, state, 5*time.Second, func() {
						err = reach(tx)
						if waits := state != "idle" && state != "open rows"; waits && !errors.Is(err, want) || !waits && err != nil {
							t.Errorf("%s returned %v, want %v", state, err, want)
						}
						if other := map[error]error{context.Canceled: context.DeadlineExceeded, context.DeadlineExceeded: context.Canceled}[want]; errors.Is(err, other) {
							t.Errorf("%s returned %v, which is %v too", state, err, other)
						}
					})
					<-ctx.Done()
					wantIdle(t, db, name) // nobody has ended it
					refused := func(what string, err error) {
						t.Helper()
						if !errors.Is(err, want) || !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("%s = %v, want %v and sql.ErrTxDone", what, err, want)
						}
					}
					_, err = tx.ExecContext(bg, "INSERT INTO pgtx_rows VALUES (2, 'y')")
					refused("a statement", err)
					_, err = tx.QueryContext(bg, "SELECT 1")
					refused("a query", err)
					_, err = tx.Begin(bg)
					refused("a savepoint", err)
					raw, _ := postgres.Tx(tx)
					if _, err := raw.Exec(bg, "SELECT 1"); !errors.Is(err, want) || !errors.Is(err, pgx.ErrTxClosed) {
						t.Errorf("a statement of other code = %v", err)
					}
					refused("Commit", tx.Commit(bg))
					if err := tx.Rollback(bg); !errors.Is(err, sql.ErrTxDone) {
						t.Errorf("Rollback = %v", err)
					}
					if n := queryInt(t, db, "SELECT count(*) FROM pgtx_rows"); n != 0 {
						t.Errorf("%d rows are stored", n)
					}
				})
			}
		}
	}
}

// TestTransactionContextKeepsConnection: a transaction that was idle or among a few rows as
// its context ended leaves its connection to the pool, or to the callback of RunPinned.
func TestTransactionContextKeepsConnection(t *testing.T) {
	bg := context.Background()
	const name = "pgtx_keeps"
	db := txDB(t, name, 1)
	pid := queryInt(t, db, "SELECT pg_backend_pid()")
	for _, end := range []string{"nobody", "Rollback", "Commit"} {
		for _, among := range []string{"", "rows", "rows of the handle"} {
			for _, wait := range []time.Duration{0, 20 * time.Millisecond} {
				run := func(t *testing.T, handle *liteorm.DB) {
					ctx, cancel := context.WithCancel(bg)
					tx, err := handle.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					mustExec(t, tx, "INSERT INTO pgtx_rows VALUES (1, 'x')")
					switch among {
					case "rows":
						if rows, err := tx.QueryContext(bg, "SELECT 1 UNION SELECT 2"); err != nil || !rows.Next() {
							t.Fatal(err)
						}
					case "rows of the handle":
						if rows, err := handle.QueryContext(bg, "SELECT 1 UNION SELECT 2"); err != nil || !rows.Next() {
							t.Fatal(err)
						}
					}
					cancel()
					time.Sleep(wait)
					switch end {
					case "Rollback":
						if err := tx.Rollback(ctx); err != nil && !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("Rollback = %v", err)
						}
					case "Commit":
						if err := tx.Commit(bg); !errors.Is(err, context.Canceled) {
							t.Errorf("Commit = %v", err)
						}
					}
				}
				label := fmt.Sprintf("%s ends it among %q after %v", end, among, wait)
				if among != "rows of the handle" {
					t.Run("pool/"+label, func(t *testing.T) {
						run(t, db)
						wantIdle(t, db, name)
					})
				}
				t.Run("pinned/"+label, func(t *testing.T) {
					if err := db.RunPinned(bg, func(p *liteorm.DB) error {
						run(t, p)
						if end == "nobody" && among != "" {
							time.Sleep(20 * time.Millisecond) // the handle is refused among open rows
						}
						mustExec(t, p, "INSERT INTO pgtx_rows VALUES (2, 'after')")
						if got := queryInt(t, p, "SELECT pg_backend_pid()"); got != pid {
							t.Errorf("another connection")
						}
						return nil
					}); err != nil {
						t.Error(err)
					}
				})
				if got := queryInt(t, db, "SELECT pg_backend_pid()"); got != pid {
					t.Errorf("%s: the connection was closed", label)
					pid = got
				}
				if n := queryInt(t, db, "SELECT count(*) FROM pgtx_rows WHERE id = 1"); n != 0 {
					t.Fatalf("%s: %d rows of the transaction are stored", label, n)
				}
			}
		}
	}
	if n := queryInt(t, db, "SELECT count(*) FROM pgtx_rows WHERE id = 2"); n != 18 {
		t.Errorf("%d of the 18 writes after the transaction are stored", n)
	}
}

// TestTransactionLentConnection: nothing uses the *pgx.Conn that other code took out of the
// transaction when the context ends. The network connection is closed under it, and the pool
// gets its place back with the Rollback.
func TestTransactionLentConnection(t *testing.T) {
	bg := context.Background()
	const name = "pgtx_lent"
	db := txDB(t, name, 1)
	for _, busy := range []bool{false, true} {
		ctx, cancel := context.WithCancel(bg)
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, tx, "INSERT INTO pgtx_rows VALUES (1, 'x')")
		raw, _ := postgres.Tx(tx)
		conn := raw.Conn()
		if busy {
			time.AfterFunc(50*time.Millisecond, cancel)
			within(t, "the statement", 5*time.Second, func() {
				if _, err := conn.Exec(bg, "SELECT pg_sleep(30)"); err == nil {
					t.Error("the statement went through")
				}
			})
		} else {
			cancel()
			time.Sleep(50 * time.Millisecond)
		}
		if _, err := conn.Exec(bg, "INSERT INTO pgtx_rows VALUES (2, 'y')"); err == nil {
			t.Error("a statement after the end of the context went through")
		}
		if err := tx.Commit(bg); !errors.Is(err, context.Canceled) {
			t.Errorf("Commit = %v", err)
		}
		wantIdle(t, db, name)
		if n := queryInt(t, db, "SELECT count(*) FROM pgtx_rows"); n != 0 {
			t.Errorf("%d rows are stored", n)
		}
	}
}

// TestTransactionSecondCall: a call made while another is on the transaction's connection is
// refused. Commit and Rollback don't wait for that one but break it off.
func TestTransactionSecondCall(t *testing.T) {
	bg := context.Background()
	const name = "pgtx_second"
	db := txDB(t, name, 1)
	for _, end := range []string{"Commit", "Rollback"} {
		ctx, cancel := context.WithCancel(bg)
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, tx, "INSERT INTO pgtx_rows VALUES (1, 'x')")
		first := make(chan error, 1)
		go func() { _, err := tx.ExecContext(bg, "SELECT pg_sleep(30)"); first <- err }()
		time.Sleep(100 * time.Millisecond)
		within(t, end, 5*time.Second, func() {
			if _, err := tx.ExecContext(bg, "SELECT 1"); err == nil {
				t.Error("a second statement went through")
			}
			f := tx.Commit
			if end == "Rollback" {
				f = tx.Rollback
			}
			if err := f(bg); err == nil {
				t.Errorf("%s = nil", end)
			}
			if err := <-first; err == nil {
				t.Error("the first statement went through")
			}
		})
		wantIdle(t, db, name)
		cancel()
		if n := queryInt(t, db, "SELECT count(*) FROM pgtx_rows"); n != 0 {
			t.Errorf("%d rows are stored", n)
		}
	}

	// A source of rows that uses the transaction it is copied into doesn't wait for itself.
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	if err := db.RunPinned(bg, func(p *liteorm.DB) error {
		tx, err := p.Begin(ctx)
		if err != nil {
			return err
		}
		var inner atomic.Int32
		within(t, "the COPY", 5*time.Second, func() {
			src := &slowSource{n: 3, each: func() {
				if _, err := tx.ExecContext(bg, "SELECT 1"); err != nil {
					inner.Add(1)
				}
			}}
			if n, err := p.Querier().(liteorm.BulkInserter).CopyFrom(bg, "pgtx_rows", []string{"id", "name"}, src); err != nil || n != 3 {
				t.Errorf("COPY: %d, %v", n, err)
			}
		})
		if inner.Load() != 4 {
			t.Errorf("%d of 4 statements were refused", inner.Load())
		}
		return tx.Rollback(bg)
	}); err != nil {
		t.Error(err)
	}
}

// TestTransactionContextRace ends the contexts of transactions at random moments, in every
// state one can be in, on a pool that has fewer connections than there are goroutines. What
// a Commit said it stored is stored, and nothing else; no connection stays in use, on either
// side; and no goroutine is left. LITEORM_TX_ROUNDS sets the rounds of each goroutine.
func TestTransactionContextRace(t *testing.T) {
	bg := context.Background()
	const name = "pgtx_race"
	db := txDB(t, name, 6)
	mustExec(t, db, "SELECT 1")
	before := runtime.NumGoroutine()
	rounds := 60
	if n := os.Getenv("LITEORM_TX_ROUNDS"); n != "" {
		if _, err := fmt.Sscan(n, &rounds); err != nil {
			t.Fatal(err)
		}
	}
	var (
		mu       sync.Mutex
		stored   = map[int64]bool{}
		ids      atomic.Int64
		commits  atomic.Int64
		cut      atomic.Int64
		workers  sync.WaitGroup
		waited   = 30 * time.Second
		payloads = "SELECT g, repeat('x', 200) FROM generate_series(1, 400) g"
	)
	// known says whether err is one that the end of a context explains.
	known := func(err error) bool {
		return errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrTxDone) || errors.Is(err, pgx.ErrTxClosed)
	}
	round := func(r *rand.Rand) {
		id := ids.Add(1)
		ctx, cancel := context.WithCancel(bg)
		defer cancel()
		timer := time.AfterFunc(time.Duration(r.IntN([]int{2000, 10000, 80000}[r.IntN(3)]))*time.Microsecond, cancel)
		defer timer.Stop()
		stmtCtx := func() context.Context { // the transaction's, another, or one of both
			switch r.IntN(3) {
			case 0:
				return ctx
			case 1:
				return context.WithValue(ctx, ctxKey{}, 1)
			}
			return bg
		}
		var steps []string
		ok := true
		check := func(step string, err error) {
			steps = append(steps, step)
			if err == nil {
				return
			}
			ok = false
			if ctx.Err() == nil || !known(err) {
				t.Errorf("%s: %v (context: %v)", strings.Join(steps, ", "), err, ctx.Err())
			}
		}
		// onHandle checks a call on the pinned handle. After the transaction it goes to the
		// connection alone, which is closed when the end of the context broke something off.
		onHandle := func(step string, err error) {
			if err != nil && ctx.Err() != nil && strings.Contains(err.Error(), "conn closed") {
				ok = false
				return
			}
			check(step, err)
		}
		lent := false
		var body func(handle *liteorm.DB, tx liteorm.Session, begin func(context.Context) (*liteorm.BoundTx, error), depth int)
		body = func(handle *liteorm.DB, tx liteorm.Session, begin func(context.Context) (*liteorm.BoundTx, error), depth int) {
			for range 1 + r.IntN(4) {
				if !ok {
					return
				}
				raw, _ := postgres.Tx(tx)
				switch k := r.IntN(12); k {
				case 0:
					time.Sleep(time.Duration(r.IntN(1500)) * time.Microsecond)
				case 1:
					_, err := tx.ExecContext(stmtCtx(), "SELECT pg_sleep(0.002)")
					check("a statement", err)
				case 2, 3:
					rows, err := tx.QueryContext(stmtCtx(), payloads)
					check("a query", err)
					if err != nil {
						return
					}
					for rows.Next() {
						var n int64
						var s string
						if err := rows.Scan(&n, &s); err != nil {
							check("a row", err)
							break
						}
						if len(s) != 200 {
							t.Errorf("a row of %d bytes", len(s))
						}
						if k == 3 && n == 100 {
							time.Sleep(time.Duration(r.IntN(1500)) * time.Microsecond)
							break
						}
					}
					check("the rows", rows.Err())
					_, _ = rows.Columns()
					_ = rows.Close()
				case 4:
					if depth > 2 {
						continue
					}
					sp, err := begin(stmtCtx())
					check("a savepoint", err)
					if err != nil {
						return
					}
					body(handle, sp, sp.Begin, depth+1)
					if !ok {
						_ = sp.Rollback(bg)
					} else if r.IntN(2) == 0 {
						check("its rollback", sp.Rollback(stmtCtx()))
					} else {
						check("its commit", sp.Commit(stmtCtx()))
					}
				case 5:
					_, err := raw.CopyFrom(stmtCtx(), pgx.Identifier{"pgtx_rows"}, []string{"id", "name"}, &slowSource{n: 20, id: -id, pause: 50 * time.Microsecond})
					check("a COPY", err)
				case 6:
					b := &pgx.Batch{}
					for range 3 {
						b.Queue(payloads)
					}
					br := raw.SendBatch(stmtCtx(), b)
					rows, err := br.Query()
					if err == nil {
						for rows.Next() && r.IntN(100) != 0 {
						}
						rows.Close()
					}
					if r.IntN(2) == 0 {
						time.Sleep(time.Duration(r.IntN(1000)) * time.Microsecond)
					}
					check("a batch", br.Close())
				case 7:
					var n int
					check("a row of other code", raw.QueryRow(stmtCtx(), "SELECT count(*) FROM generate_series(1, 1000)").Scan(&n))
				case 8:
					_, err := pgx.CollectRows(must(raw.Query(stmtCtx(), payloads)), pgx.RowToMap)
					check("rows of other code", err)
				case 9:
					if handle == nil {
						continue
					}
					_, err := handle.ExecContext(stmtCtx(), "SELECT 1")
					onHandle("the handle", err)
				case 10:
					if handle == nil {
						continue
					}
					_, err := handle.Querier().(liteorm.BulkInserter).CopyFrom(ctx, "pgtx_rows", []string{"id", "name"}, &slowSource{n: 5, id: 0})
					onHandle("a COPY on the handle", err)
				case 11:
					if r.IntN(6) == 0 && handle == nil {
						lent = true
						_, err := raw.Conn().Exec(bg, "SELECT 1")
						if err != nil && ctx.Err() != nil {
							ok = false // the network connection is closed
						} else {
							check("a statement on the connection", err)
						}
					}
				}
			}
		}
		whole := func(handle, on *liteorm.DB) {
			opts := []liteorm.TxOptions{{}, {IsoLevel: liteorm.IsoRepeatableRead}}[r.IntN(2)]
			tx, err := on.BeginTx(ctx, opts)
			check("Begin", err)
			if err != nil {
				return
			}
			_, err = tx.ExecContext(stmtCtx(), "INSERT INTO pgtx_rows VALUES ($1, 'x')", id)
			check("the insert", err)
			body(handle, tx, tx.Begin, 0)
			switch {
			case ok && r.IntN(8) != 0:
				err := tx.Commit([]context.Context{ctx, bg}[r.IntN(2)])
				check("Commit", err)
				if err == nil {
					commits.Add(1)
					mu.Lock()
					stored[id] = true
					mu.Unlock()
				}
			case r.IntN(2) == 0 || lent:
				_ = tx.Rollback([]context.Context{ctx, bg}[r.IntN(2)])
			default: // left to the end of its context
			}
		}
		if r.IntN(3) == 0 {
			err := db.RunPinned(bg, func(p *liteorm.DB) error {
				whole(p, p)
				return nil
			})
			if err != nil && !strings.Contains(err.Error(), "without ending a transaction") {
				t.Errorf("RunPinned: %v", err)
			}
		} else {
			whole(nil, db)
		}
		if ctx.Err() != nil {
			cut.Add(1)
		}
	}
	within(t, "the run", time.Duration(rounds)*time.Second+waited, func() {
		for w := range 16 {
			workers.Go(func() {
				r := rand.New(rand.NewPCG(uint64(w), uint64(time.Now().UnixNano())))
				for range rounds {
					if t.Failed() {
						return
					}
					round(r)
				}
			})
		}
		workers.Wait()
	})
	wantIdle(t, db, name)
	rows, err := db.QueryContext(bg, "SELECT id FROM pgtx_rows WHERE name = 'x'")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if !stored[id] {
			t.Errorf("transaction %d is stored, though its Commit didn't say so", id)
		}
		delete(stored, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 0 {
		t.Errorf("%d transactions are missing: %v", len(stored), stored)
	}
	for deadline := time.Now().Add(20 * time.Second); runtime.NumGoroutine() > before+4; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			t.Fatalf("%d goroutines, %d before\n%s", runtime.NumGoroutine(), before, buf[:runtime.Stack(buf, true)])
		}
	}
	t.Logf("%d transactions, %d committed, %d contexts ended", ids.Load(), commits.Load(), cut.Load())
}

// TestTransactionStopsByCancelRequest: with pgx's handler that asks the server to cancel a
// statement, the connection outlives a transaction whose context ended while one ran.
func TestTransactionStopsByCancelRequest(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres transaction tests")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.BuildContextWatcherHandler = func(c *pgconn.PgConn) ctxwatch.Handler {
		return &pgconn.CancelRequestContextWatcherHandler{Conn: c, DeadlineDelay: 5 * time.Second}
	}
	bg := context.Background()
	db, err := postgres.OpenConfig(bg, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.RunPinned(bg, func(p *liteorm.DB) error {
		pid := queryInt(t, p, "SELECT pg_backend_pid()")
		ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
		defer cancel()
		tx, err := p.Begin(ctx)
		if err != nil {
			return err
		}
		start := time.Now()
		if _, err := tx.ExecContext(bg, "SELECT pg_sleep(30)"); err == nil || time.Since(start) > 4*time.Second {
			t.Errorf("the statement: %v after %v", err, time.Since(start))
		}
		if err := tx.Commit(bg); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Commit = %v", err)
		}
		if got := queryInt(t, p, "SELECT pg_backend_pid()"); got != pid {
			t.Error("another connection")
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}

type ctxKey struct{}

// must drops the error of a pgx query, which its rows have too.
func must(rows pgx.Rows, _ error) pgx.Rows { return rows }

// BenchmarkTransaction is an empty transaction, whose context can end or can't.
func BenchmarkTransaction(b *testing.B) {
	db := txDB(b, "pgtx_bench", 1)
	for name, ctx := range map[string]context.Context{"background": context.Background(), "cancellable": b.Context()} {
		for _, stmts := range []int{0, 1} {
			b.Run(fmt.Sprintf("%s/%d", name, stmts), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					tx, err := db.Begin(ctx)
					if err != nil {
						b.Fatal(err)
					}
					for range stmts {
						if _, err := tx.ExecContext(ctx, "SELECT 1"); err != nil {
							b.Fatal(err)
						}
					}
					if err := tx.Commit(ctx); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkTransactionRows reads 1,000 rows in a transaction.
func BenchmarkTransactionRows(b *testing.B) {
	db := txDB(b, "pgtx_bench", 1)
	for name, ctx := range map[string]context.Context{"background": context.Background(), "cancellable": b.Context()} {
		b.Run(name, func(b *testing.B) {
			tx, err := db.Begin(ctx)
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback(ctx)
			b.ReportAllocs()
			for b.Loop() {
				rows, err := tx.QueryContext(ctx, "SELECT g, 'text' FROM generate_series(1, 1000) g")
				if err != nil {
					b.Fatal(err)
				}
				for rows.Next() {
					var n int64
					var s string
					if err := rows.Scan(&n, &s); err != nil {
						b.Fatal(err)
					}
				}
				if err := errors.Join(rows.Err(), rows.Close()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
