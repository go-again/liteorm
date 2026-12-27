package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// recHandler records statement events, always debug-enabled.
type recHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.recs = append(h.recs, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *recHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recHandler) WithGroup(string) slog.Handler      { return h }

// TestPinNative_InheritsLogging proves a pinned session logs through the source DB's
// configured logger and honors its WithLogArgs setting — not slog.Default() with
// values exposed (the bug where PinNative built its handle without the DB's options).
func TestPinNative_InheritsLogging(t *testing.T) {
	ctx := context.Background()
	rec := &recHandler{}
	db, err := sqlite.Open(
		t.Context(),
		filepath.Join(t.TempDir(), "pin.db"),
		liteorm.WithLogger(slog.New(rec)),
		liteorm.WithLogArgs(false), // redact arg values
	)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	bound, _, release, err := sqlite.PinNative(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if _, err := bound.Exec(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.Exec(ctx, `INSERT INTO t (v) VALUES (?)`, "secret"); err != nil {
		t.Fatal(err)
	}

	if len(rec.recs) == 0 {
		t.Fatal("pinned session did not log through the configured logger")
	}
	// The INSERT's args must be redacted to a count (WithLogArgs(false) inherited),
	// so the value "secret" never reaches the log.
	redacted := false
	for _, r := range rec.recs {
		if r.Message != liteorm.MsgExec {
			continue
		}
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == liteorm.AttrArgs && a.Value.Kind() == slog.KindInt64 {
				redacted = true
			}
			if a.Key == liteorm.AttrArgs {
				if as, ok := a.Value.Any().([]any); ok {
					for _, v := range as {
						if v == "secret" {
							t.Error("pinned session leaked a redacted arg value")
						}
					}
				}
			}
			return true
		})
	}
	if !redacted {
		t.Fatal("pinned session did not honor the inherited WithLogArgs(false)")
	}
}

// TestPinNative_InheritsLogArgValues is the positive counterpart: with WithLogArgs(true)
// the pinned session must log the actual arg value, proving the setting is
// inherited rather than hard-coded.
func TestPinNative_InheritsLogArgValues(t *testing.T) {
	ctx := context.Background()
	rec := &recHandler{}
	db, err := sqlite.Open(
		t.Context(),
		filepath.Join(t.TempDir(), "pin2.db"),
		liteorm.WithLogger(slog.New(rec)),
		liteorm.WithLogArgs(true),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	bound, _, release, err := sqlite.PinNative(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if _, err := bound.Exec(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.Exec(ctx, `INSERT INTO t (v) VALUES (?)`, "shown"); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, r := range rec.recs {
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == liteorm.AttrArgs {
				if as, ok := a.Value.Any().([]any); ok {
					for _, v := range as {
						if v == "shown" {
							found = true
						}
					}
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("pinned session with WithLogArgs(true) did not log the arg value")
	}
}

// TestPinNative_RejectsTransaction confirms PinNative requires a *liteorm.DB and rejects a
// transaction handle (a *Tx is not pinnable to a single connection).
func TestPinNative_RejectsTransaction(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "pin3.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, _, _, err := sqlite.PinNative(ctx, tx); err == nil {
		t.Fatal("PinNative of a transaction should return an error")
	}
}

// sqlRecorder is an Observer that records the SQL of every statement it sees.
type sqlRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *sqlRecorder) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (r *sqlRecorder) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	r.mu.Lock()
	r.sql = append(r.sql, ev.SQL)
	r.mu.Unlock()
}

func (r *sqlRecorder) saw(sql string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.sql, sql)
}

// TestPinNative_InheritsObservers proves statements run on a handle from PinNative or PinConn
// pass through the observers registered on the source DB.
func TestPinNative_InheritsObservers(t *testing.T) {
	ctx := context.Background()
	rec := &sqlRecorder{}
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "pinobs.db"), liteorm.WithObserver(rec))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	bound, _, release, err := sqlite.PinNative(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const viaPin = `CREATE TABLE via_pin (id INTEGER PRIMARY KEY)`
	if _, err := bound.Exec(ctx, viaPin); err != nil {
		t.Fatal(err)
	}
	_ = release()
	if !rec.saw(viaPin) {
		t.Error("observer did not see a statement run on the PinNative handle")
	}

	bound, _, release, err = sqlite.PinConn(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const viaPinConn = `CREATE TABLE via_pinconn (id INTEGER PRIMARY KEY)`
	if _, err := bound.Exec(ctx, viaPinConn); err != nil {
		t.Fatal(err)
	}
	_ = release()
	if !rec.saw(viaPinConn) {
		t.Error("observer did not see a statement run on the PinConn handle")
	}
}

// pinners are the two functions that hand out a pinned handle.
var pinners = map[string]func(context.Context, liteorm.Session) (*liteorm.DB, func() error, error){
	"PinNative": func(ctx context.Context, sess liteorm.Session) (*liteorm.DB, func() error, error) {
		bound, _, release, err := sqlite.PinNative(ctx, sess)
		return bound, release, err
	},
	"PinConn": func(ctx context.Context, sess liteorm.Session) (*liteorm.DB, func() error, error) {
		bound, _, release, err := sqlite.PinConn(ctx, sess)
		return bound, release, err
	},
}

// TestPinNative_ReleaseEndsWhatIsOpen: release returns at once whatever the pinned
// handle left open. It closes rows, rolls back a transaction and reports only
// the transaction, also when the context is done, and a one-connection pool is
// usable afterward.
func TestPinNative_ReleaseEndsWhatIsOpen(t *testing.T) {
	insert := func(ctx context.Context, s liteorm.Session) error {
		_, err := s.Exec(ctx, "INSERT INTO t (v) VALUES ('left open')")
		return err
	}
	leave := map[string]struct {
		open    func(ctx context.Context, bound *liteorm.DB) error
		wantErr bool
		rows    int64
	}{
		"nothing": {open: func(ctx context.Context, b *liteorm.DB) error { return insert(ctx, b) }, rows: 2},
		"rows": {open: func(ctx context.Context, b *liteorm.DB) error {
			rows, err := b.Query(ctx, "SELECT v FROM t")
			if err == nil && !rows.Next() {
				err = errors.New("no row to hold open")
			}
			return err
		}, rows: 1},
		"transaction": {open: func(ctx context.Context, b *liteorm.DB) error {
			tx, err := b.Begin(ctx)
			if err != nil {
				return err
			}
			return insert(ctx, tx)
		}, wantErr: true, rows: 1},
		"read-only transaction": {open: func(ctx context.Context, b *liteorm.DB) error {
			_, err := b.BeginTx(ctx, liteorm.TxOptions{ReadOnly: true})
			return err
		}, wantErr: true, rows: 1},
		"transaction in RunPinned": {open: func(ctx context.Context, b *liteorm.DB) error {
			return b.RunPinned(ctx, func(p *liteorm.DB) error {
				_, err := p.Begin(ctx)
				return err
			})
		}, wantErr: true, rows: 1},
		"committed transaction": {open: func(ctx context.Context, b *liteorm.DB) error {
			tx, err := b.Begin(ctx)
			if err != nil {
				return err
			}
			if err := insert(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}, rows: 2},
	}
	for pinner, pin := range pinners {
		for name, tc := range leave {
			t.Run(pinner+"/"+name, func(t *testing.T) {
				ctx := context.Background()
				db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pin.db"), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1}))
				if err != nil {
					t.Fatal(err)
				}
				for _, q := range []string{"CREATE TABLE t (v TEXT)", "INSERT INTO t (v) VALUES ('seed')"} {
					if _, err := db.Exec(ctx, q); err != nil {
						t.Fatal(err)
					}
				}
				bound, release, err := pin(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				if err := tc.open(ctx, bound); err != nil {
					t.Fatal(err)
				}
				if err := releaseWithin(t, release); (err != nil) != tc.wantErr {
					t.Errorf("release = %v, want an error: %v", err, tc.wantErr)
				}
				if n := scalarN(t, db, "SELECT count(*) FROM t"); n != tc.rows {
					t.Errorf("%d rows after release, want %d", n, tc.rows)
				}
				if _, err := db.Exec(ctx, "INSERT INTO t (v) VALUES ('after')"); err != nil {
					t.Errorf("write on the pool after release: %v", err)
				}
				_ = db.Close()
			})
		}
	}
}

// releaseWithin calls release and fails the test if it does not return.
func releaseWithin(t *testing.T, release func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- release() }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("release did not return")
		return nil
	}
}

// TestPinNative_ReleaseWithDoneContext: a done context ends the transaction begun with
// it, and does not keep release from ending one begun with another.
func TestPinNative_ReleaseWithDoneContext(t *testing.T) {
	for pinner, pin := range pinners {
		t.Run(pinner, func(t *testing.T) {
			db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "pin.db"))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			bound, release, err := pin(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bound.Begin(context.Background()); err != nil {
				t.Fatal(err)
			}
			cancel()
			if err := releaseWithin(t, release); err == nil {
				t.Error("release did not report the transaction left open")
			}
			_ = db.Close()
		})
	}
}

// TestPinNative_UseAfterRelease: every use of the pinned handle after release is an
// error wrapping sql.ErrConnDone, and so is a second release.
func TestPinNative_UseAfterRelease(t *testing.T) {
	ctx := context.Background()
	for pinner, pin := range pinners {
		t.Run(pinner, func(t *testing.T) {
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pin.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			bound, release, err := pin(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			_, queryErr := bound.Query(ctx, "SELECT 1")
			_, execErr := bound.Exec(ctx, "CREATE TABLE t (v TEXT)")
			_, beginErr := bound.Begin(ctx)
			for name, err := range map[string]error{"Query": queryErr, "Exec": execErr, "Begin": beginErr, "release": release()} {
				if !errors.Is(err, sql.ErrConnDone) {
					t.Errorf("%s after release = %v, want sql.ErrConnDone", name, err)
				}
			}
		})
	}
}
