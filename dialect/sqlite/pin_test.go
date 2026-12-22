package sqlite_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"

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

// TestPin_InheritsLogging proves a pinned session logs through the source DB's
// configured logger and honors its WithLogArgs setting — not slog.Default() with
// values exposed (the bug where Pin built its handle without the DB's options).
func TestPin_InheritsLogging(t *testing.T) {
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

	bound, _, release, err := sqlite.Pin(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if _, err := bound.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.ExecContext(ctx, `INSERT INTO t (v) VALUES (?)`, "secret"); err != nil {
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

// TestPin_InheritsLogArgValues is the positive counterpart: with WithLogArgs(true)
// the pinned session must log the actual arg value, proving the setting is
// inherited rather than hard-coded.
func TestPin_InheritsLogArgValues(t *testing.T) {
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

	bound, _, release, err := sqlite.Pin(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if _, err := bound.ExecContext(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.ExecContext(ctx, `INSERT INTO t (v) VALUES (?)`, "shown"); err != nil {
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

// TestPin_RejectsTransaction confirms Pin requires a *liteorm.DB and rejects a
// transaction handle (a *BoundTx is not pinnable to a single connection).
func TestPin_RejectsTransaction(t *testing.T) {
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

	if _, _, _, err := sqlite.Pin(ctx, tx); err == nil {
		t.Fatal("Pin of a transaction should return an error")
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

// TestPin_InheritsObservers proves statements run on a handle from Pin or PinConn
// pass through the observers registered on the source DB.
func TestPin_InheritsObservers(t *testing.T) {
	ctx := context.Background()
	rec := &sqlRecorder{}
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "pinobs.db"), liteorm.WithObserver(rec))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	bound, _, release, err := sqlite.Pin(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const viaPin = `CREATE TABLE via_pin (id INTEGER PRIMARY KEY)`
	if _, err := bound.ExecContext(ctx, viaPin); err != nil {
		t.Fatal(err)
	}
	_ = release()
	if !rec.saw(viaPin) {
		t.Error("observer did not see a statement run on the Pin handle")
	}

	bound, _, release, err = sqlite.PinConn(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	const viaPinConn = `CREATE TABLE via_pinconn (id INTEGER PRIMARY KEY)`
	if _, err := bound.ExecContext(ctx, viaPinConn); err != nil {
		t.Fatal(err)
	}
	_ = release()
	if !rec.saw(viaPinConn) {
		t.Error("observer did not see a statement run on the PinConn handle")
	}
}
