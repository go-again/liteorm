package sqlite_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	"gosqlite.org/vfs/crypto"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
)

// closeCounter is a VFSCloser that counts its Close calls.
type closeCounter struct{ n atomic.Int32 }

func (c *closeCounter) Close() error { c.n.Add(1); return nil }

// assertEmptyDir fails the test if dir holds any entry: an open that failed
// must leave no database, journal or WAL file behind.
func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("file left behind: %s", e.Name())
	}
}

// TestOpen_DoneContext: every opener given a context that is already done
// fails with an error matching the context's, before it creates the database
// file or registers a VFS, and closes the VFSCloser it was handed.
func TestOpen_DoneContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	key := make([]byte, 32)

	cases := []struct {
		name string
		open func(ctx context.Context, dir string) (*liteorm.DB, error)
	}{
		{"path", func(ctx context.Context, dir string) (*liteorm.DB, error) {
			return sqlite.Open(ctx, filepath.Join(dir, "app.db"))
		}},
		{"file URI", func(ctx context.Context, dir string) (*liteorm.DB, error) {
			return sqlite.Open(ctx, "file:"+filepath.ToSlash(filepath.Join(dir, "app.db"))+"?_txlock=deferred")
		}},
		{"memory", func(ctx context.Context, _ string) (*liteorm.DB, error) {
			return sqlite.Open(ctx, ":memory:")
		}},
		{"config", func(ctx context.Context, dir string) (*liteorm.DB, error) {
			return sqlite.OpenConfig(ctx, gosqlite.Config{Path: filepath.Join(dir, "app.db"), Pragmas: gosqlite.RecommendedPragmas()})
		}},
		{"encrypted", func(ctx context.Context, dir string) (*liteorm.DB, error) {
			return sqlite.OpenEncrypted(ctx, filepath.Join(dir, "app.db"), key)
		}},
		{"encrypted config", func(ctx context.Context, dir string) (*liteorm.DB, error) {
			return sqlite.OpenEncryptedConfig(ctx, gosqlite.Config{Path: filepath.Join(dir, "app.db")}, crypto.Options{Key: key})
		}},
	}
	for _, done := range []struct {
		name string
		ctx  context.Context
		want error
	}{{"canceled", cancelled, context.Canceled}, {"deadline", expired, context.DeadlineExceeded}} {
		for _, c := range cases {
			t.Run(done.name+"/"+c.name, func(t *testing.T) {
				dir := t.TempDir()
				db, err := c.open(done.ctx, dir)
				if err == nil {
					_ = db.Close()
					t.Fatal("open with a done context succeeded, want an error")
				}
				if !errors.Is(err, done.want) {
					t.Errorf("err = %v, want it to match %v", err, done.want)
				}
				assertEmptyDir(t, dir)
			})
		}
	}

	t.Run("config closes the VFSCloser", func(t *testing.T) {
		for _, path := range []string{"app.db", gosqlite.InMemory} {
			var cc closeCounter
			if path != gosqlite.InMemory {
				path = filepath.Join(t.TempDir(), path)
			}
			db, err := sqlite.OpenConfig(cancelled, gosqlite.Config{Path: path, VFSCloser: &cc})
			if err == nil {
				_ = db.Close()
				t.Fatalf("%s: open with a cancelled context succeeded", path)
			}
			if got := cc.n.Load(); got != 1 {
				t.Errorf("%s: VFSCloser closed %d times, want 1", path, got)
			}
		}
	})
}

// TestOpen_ContextBoundsFirstConnection: a context ending after a local open
// has made its first connection no longer affects the handle, which keeps no
// reference to it, and a live context opens as before.
func TestOpen_ContextBoundsFirstConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	cancel()
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("statement after the open's context ended: %v", err)
	}
}

// TestOpen_RemoteContextExpires: the reachability check of a remote DSN runs
// under the caller's context, so a server that never answers fails Open when
// the context's deadline passes, with an error matching it, and Open closes the
// connection it made.
func TestOpen_RemoteContextExpires(t *testing.T) {
	registerStall.Do(func() {
		gosqlite.RegisterRemoteScheme("liteormtest-stall", func(string) (driver.Conn, error) {
			return newStallConn(), nil
		})
	})
	opened, closed := stallConns.opened.Load(), stallConns.closed.Load()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	db, err := sqlite.Open(ctx, "liteormtest-stall://silent.invalid:7777/app")
	if err == nil {
		_ = db.Close()
		t.Fatal("Open of a remote that never answers succeeded, want an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want it to match context.DeadlineExceeded", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Open returned after %v, want it bounded by the context's deadline", d)
	}
	if o, c := stallConns.opened.Load()-opened, stallConns.closed.Load()-closed; o == 0 || o != c {
		t.Errorf("opened %d connections and closed %d, want every opened connection closed", o, c)
	}
}

// The "liteormtest-stall" remote scheme stands for a server that accepts
// connections and never answers a statement (see stallConn); stallConns counts
// its connections.
var (
	registerStall sync.Once
	stallConns    struct{ opened, closed atomic.Int32 }
)

// stallConn is a remote connection to a server that accepts the connection and
// never answers a statement: each statement waits until its context ends.
type stallConn struct{ once sync.Once }

func newStallConn() *stallConn {
	stallConns.opened.Add(1)
	return &stallConn{}
}

func (c *stallConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("stall: prepare") }
func (c *stallConn) Begin() (driver.Tx, error)           { return nil, errors.New("stall: begin") }
func (c *stallConn) Close() error {
	c.once.Do(func() { stallConns.closed.Add(1) })
	return nil
}

func (c *stallConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (c *stallConn) ExecContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestOpen_CallerVFSCloserClosed: the handle an opener returns closes the
// caller's VFSCloser on Close, including OpenEncryptedConfig, whose cipher VFS
// is torn down first, and an in-memory OpenConfig, whose keeper connection is.
func TestOpen_CallerVFSCloserClosed(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	for name, open := range map[string]func(io.Closer) (*liteorm.DB, error){
		"config": func(c io.Closer) (*liteorm.DB, error) {
			return sqlite.OpenConfig(ctx, gosqlite.Config{Path: filepath.Join(t.TempDir(), "a.db"), VFSCloser: c})
		},
		"memory": func(c io.Closer) (*liteorm.DB, error) {
			return sqlite.OpenConfig(ctx, gosqlite.Config{Path: gosqlite.InMemory, VFSCloser: c})
		},
		"encrypted": func(c io.Closer) (*liteorm.DB, error) {
			return sqlite.OpenEncryptedConfig(ctx, gosqlite.Config{Path: filepath.Join(t.TempDir(), "a.db"), VFSCloser: c}, crypto.Options{Key: key})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var cc closeCounter
			db, err := open(&cc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, "CREATE TABLE t (x)"); err != nil {
				t.Fatal(err)
			}
			if got := cc.n.Load(); got != 0 {
				t.Fatalf("VFSCloser closed %d times before Close", got)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if got := cc.n.Load(); got != 1 {
				t.Fatalf("VFSCloser closed %d times by Close, want 1", got)
			}
		})
	}
}
