package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
)

// pingProxy passes bytes between a client and a server until it is stalled, and counts
// the ones the server sent.
type pingProxy struct {
	addr    string
	replies atomic.Int64
	stalled atomic.Bool
}

func newPingProxy(t *testing.T, server string) *pingProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	p := &pingProxy{addr: l.Addr().String()}
	pipe := func(dst, src net.Conn, count *atomic.Int64) {
		defer func() { _, _ = dst.Close(), src.Close() }()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 && !p.stalled.Load() {
				if _, err := dst.Write(buf[:n]); err != nil {
					return
				}
				count.Add(int64(n))
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", server)
			if err != nil {
				_ = client.Close()
				continue
			}
			go pipe(up, client, new(atomic.Int64))
			go pipe(client, up, &p.replies)
		}
	}()
	return p
}

// TestPing: Ping succeeds on a handle and on a pinned one, doesn't reach the observers,
// and reports a context that has ended, a released connection and a closed database.
func TestPing(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ping.db"), log.options()...) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			log.query = liteorm.QueryEvent{}
			if err := db.Ping(ctx); err != nil {
				t.Fatal(err)
			}
			var pinned *liteorm.DB
			if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
				pinned = p
				return p.Ping(ctx)
			}); err != nil {
				t.Errorf("pinned: %v", err)
			}
			if err := pinned.Ping(ctx); !errors.Is(err, sql.ErrConnDone) {
				t.Errorf("a released connection: %v, want sql.ErrConnDone", err)
			}
			if log.query.SQL != "" {
				t.Errorf("the observer saw %q", log.query.SQL)
			}
			ended, cancel := context.WithCancel(ctx)
			cancel()
			if err := db.Ping(ended); !errors.Is(err, context.Canceled) {
				t.Errorf("an ended context: %v, want context.Canceled", err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if err := db.Ping(ctx); err == nil {
				t.Error("a closed database answered")
			}
		})
	}
}

// TestPingRoundTrip: Ping hears from the server on a connection that is already open,
// and fails when the server doesn't answer. SQLite has no server.
func TestPingRoundTrip(t *testing.T) {
	ctx := context.Background()
	host := regexp.MustCompile(`(localhost|127\.0\.0\.1):\d+`)
	for _, b := range []struct {
		id   conformance.BackendID
		dsn  string
		open func(context.Context, string, ...liteorm.Option) (*liteorm.DB, error)
	}{
		{conformance.BackendPostgres, os.Getenv("LITEORM_PG_DSN"), postgres.Open},
		{conformance.BackendMySQL, os.Getenv("LITEORM_MYSQL_DSN"), mysql.Open},
		{conformance.BackendMariaDB, os.Getenv("LITEORM_MARIADB_DSN"), mysql.Open},
		{conformance.BackendMSSQL, os.Getenv("LITEORM_MSSQL_DSN"), mssql.Open},
	} {
		server := host.FindString(b.dsn)
		if server == "" {
			continue // no such backend, or a server the test can't stand in front of
		}
		t.Run(string(b.id), func(t *testing.T) {
			proxy := newPingProxy(t, server)
			db, err := b.open(ctx, strings.Replace(b.dsn, server, proxy.addr, 1), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1}))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { go func() { _ = db.Close() }() }()
			for range 2 {
				before := proxy.replies.Load()
				if err := db.Ping(ctx); err != nil {
					t.Fatal(err)
				}
				if proxy.replies.Load() == before {
					t.Error("Ping succeeded without an answer from the server")
				}
			}
			proxy.stalled.Store(true)
			short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
			defer cancel()
			if err := db.Ping(short); err == nil {
				t.Error("Ping succeeded on a server that doesn't answer")
			}
		})
	}
}
