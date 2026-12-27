package conformance_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/migrate"
	"liteorm.org/query"
)

// poolerConn is a connection to Postgres whose login names a process that isn't the
// server's, as a pooler does, and the pool_mode, if there is one, as PgBouncer does.
type poolerConn struct {
	net.Conn
	mode string
	rest bytes.Buffer // read from the server and not by the client
	done bool
}

func (c *poolerConn) Read(p []byte) (int, error) {
	if c.rest.Len() == 0 {
		if c.done {
			return c.Conn.Read(p)
		}
		head := make([]byte, 5)
		if _, err := io.ReadFull(c.Conn, head); err != nil {
			return 0, err
		}
		body := make([]byte, binary.BigEndian.Uint32(head[1:])-4)
		if _, err := io.ReadFull(c.Conn, body); err != nil {
			return 0, err
		}
		if head[0] == 'K' { // BackendKeyData: the process, then the secret
			binary.BigEndian.PutUint32(body, 1<<30)
			c.done = true
			if c.mode != "" { // ParameterStatus
				status := "pgbouncer.pool_mode\x00" + c.mode + "\x00"
				c.rest.WriteByte('S')
				_ = binary.Write(&c.rest, binary.BigEndian, uint32(4+len(status)))
				c.rest.WriteString(status)
			}
		}
		c.rest.Write(head)
		c.rest.Write(body)
	}
	return c.rest.Read(p)
}

// behindPooler reports whether db is a Postgres database behind a pooler: the login names
// another process than the server does.
func behindPooler(t *testing.T, db *liteorm.DB) (is bool) {
	t.Helper()
	pool, ok := postgres.Pool(db)
	if !ok {
		return false
	}
	ctx := context.Background()
	if err := pool.AcquireFunc(ctx, func(c *pgxpool.Conn) error {
		var pid uint32
		err := c.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid)
		is = pid != c.Conn().PgConn().PID()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return is
}

// poolerDB opens the Postgres test database as if it were behind a pooler that names mode as
// its pool_mode, or none. settings are names and values of settings for its sessions.
func poolerDB(t *testing.T, conns int32, mode string, settings ...string) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres pooler scenario")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.TLSConfig != nil {
		t.Skip("the login can't be changed under TLS")
	}
	plain, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Close() }()
	if behindPooler(t, plain) {
		t.Skip("LITEORM_PG_DSN goes through a pooler of its own")
	}
	cfg.MaxConns = conns
	for s := range slices.Chunk(settings, 2) {
		cfg.ConnConfig.RuntimeParams[s[0]] = s[1]
	}
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &poolerConn{Conn: c, mode: mode}, nil
	}
	db, err := postgres.OpenConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestGoMigrationBehindPooler: behind a pooler the lock of a migration without a transaction
// doesn't belong to the connection that the migration runs on, where the pooler would lose
// it. Runners take turns all the same, and one that failed leaves no lock.
func TestGoMigrationBehindPooler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := poolerDB(t, 2, "transaction")
	gmClean(t, db)
	held := func(sess liteorm.Session, where string) int64 {
		t.Helper()
		n, err := query.Raw[int64](ctx, sess, "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())"+where)
		if err != nil {
			t.Fatal(err)
		}
		return n[0]
	}
	boom := errors.New("boom")
	fail := true
	var calls, busy atomic.Int64
	migs := []migrate.GoMigration{
		{Name: "users", Up: gmUsers},
		{Name: "index", NoTx: true, Up: func(ctx context.Context, db liteorm.Transactor) error {
			if busy.Add(1) != 1 {
				t.Error("two runners at once")
			}
			defer busy.Add(-1)
			if all, own := held(db, ""), held(db, " AND pid = pg_backend_pid()"); all != 1 || own != 0 {
				t.Errorf("%d migration locks, %d of the migration's connection; want 1 and 0", all, own)
			}
			if fail {
				return boom
			}
			calls.Add(1)
			return gmExec("CREATE INDEX CONCURRENTLY gm_users_name ON gm_users (name)")(ctx, db)
		}},
	}
	if _, err := migrate.NewGoMigrator(db).Up(ctx, migs); !errors.Is(err, boom) {
		t.Fatalf("Up = %v, want the migration's error", err)
	}
	if n := held(db, ""); n != 0 {
		t.Fatalf("%d locks are left after a migration that failed", n)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM go_migrations WHERE name <> 'users'"); err != nil {
		t.Fatal(err)
	}
	fail = false
	var wg sync.WaitGroup
	for range 6 { // more than the pool has connections
		wg.Go(func() {
			if _, err := migrate.NewGoMigrator(db).Up(ctx, migs); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("the migration ran %d times", calls.Load())
	}

	// Without a second connection there is nowhere to hold the lock.
	never := []migrate.GoMigration{{Name: "never", NoTx: true, Up: func(context.Context, liteorm.Transactor) error {
		t.Error("the migration ran without a lock")
		return nil
	}}}
	if _, err := migrate.NewGoMigrator(poolerDB(t, 1, "")).Up(ctx, never); err == nil {
		t.Error("a pool of one connection: no error")
	}
	if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
		_, err := migrate.NewGoMigrator(p).Up(ctx, never)
		return err
	}); err == nil {
		t.Error("a pinned handle: no error")
	}
	always := append(migs, migrate.GoMigration{Name: "always", NoTx: true, Up: func(context.Context, liteorm.Transactor) error { return nil }})
	if _, err := migrate.NewGoMigrator(poolerDB(t, 1, "session")).Up(ctx, always); err != nil {
		t.Errorf("a pooler that keeps the connection for the session: %v", err)
	}
}

// TestListenBehindPooler: a listener that would receive nothing is refused when PgBouncer
// says that it shares the connection.
func TestListenBehindPooler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for mode, works := range map[string]bool{"": true, "session": true, "transaction": false, "statement": false} {
		db := poolerDB(t, 1, mode)
		l, err := postgres.Listen(ctx, db, "pooler_listen")
		if (err == nil) != works {
			t.Errorf("pool_mode %q: Listen = %v, want it to work: %t", mode, err, works)
		}
		if err == nil {
			_ = l.Close(ctx)
		}
		if stats, _ := db.Stats(); stats.InUse != 0 {
			t.Errorf("pool_mode %q: a connection is still in use", mode)
		}
	}
}

// TestPoolerMigrationLockOutlastsIdleTimeout: the transaction that holds the lock of a
// migration behind a pooler has nothing else to do, and the server doesn't end it for that.
func TestPoolerMigrationLockOutlastsIdleTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := poolerDB(t, 4, "transaction")
	gmClean(t, db)
	short := poolerDB(t, 4, "transaction", "idle_in_transaction_session_timeout", "300ms")
	started := make(chan struct{})
	var calls atomic.Int64
	migs := []migrate.GoMigration{{Name: "slow", NoTx: true, Up: func(context.Context, liteorm.Transactor) error {
		if calls.Add(1) == 1 {
			close(started)
			time.Sleep(1200 * time.Millisecond)
		}
		return nil
	}}}
	first := make(chan error, 1)
	go func() { _, err := migrate.NewGoMigrator(short).Up(ctx, migs); first <- err }()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("the migration didn't start: %v", err)
	}
	time.Sleep(600 * time.Millisecond)
	if ran, err := migrate.NewGoMigrator(short).Up(ctx, migs); err != nil || len(ran) != 0 {
		t.Errorf("a second runner: ran %v, %v; want it to wait for the first", ran, err)
	}
	if err := <-first; err != nil {
		t.Error(err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the migration ran %d times", n)
	}
}
