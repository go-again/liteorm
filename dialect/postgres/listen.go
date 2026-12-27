package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Pool returns the underlying *pgxpool.Pool for a liteorm.Session opened by this
// package, for what pgx offers beyond it. The second result is false for any other
// backend. The pgx type stays out of the core: this lives in the Postgres backend, which
// owns it.
func Pool(sess liteorm.Session) (*pgxpool.Pool, bool) {
	qp, ok := sess.(interface{ Querier() liteorm.Querier })
	if !ok {
		return nil, false
	}
	c, ok := qp.Querier().(*conn)
	if !ok {
		return nil, false
	}
	return c.pool, true
}

// Notification is a delivered LISTEN/NOTIFY message. It is a liteorm value type —
// pgconn.Notification is copied into it so no driver type leaks.
type Notification struct {
	Channel string // the channel the payload arrived on
	Payload string // the NOTIFY payload (possibly empty)
	PID     uint32 // backend PID that issued the NOTIFY
}

// Notify sends an asynchronous notification on channel with an optional payload,
// using any pooled connection. Listeners on the same database receive it. The
// channel name is an identifier, so it is passed through pg_notify's first
// argument as a bound parameter (no identifier interpolation).
func Notify(ctx context.Context, sess liteorm.Session, channel, payload string) error {
	_, err := sess.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload)
	return err
}

// Listener subscribes to LISTEN channels on a connection of its own, since LISTEN counts
// for one connection. Receive blocks until a notification arrives or ctx is canceled.
// Run one Receive loop per Listener: Add, Remove and Receive are not for
// concurrent use, and one called while another runs returns an error. Close may
// be called from any goroutine at any time. Always Close it: nothing else closes the
// connection, DB.Close included.
type Listener struct {
	use         sync.Mutex         // held by the call that is using conn
	conn        *pgx.Conn          // guarded by use; nil once closed
	beforeClose func(*pgx.Conn)    // the pool's hook, or nil
	closing     context.Context    // done as soon as Close is called
	close       context.CancelFunc // ends closing
}

// ErrListenerClosed is returned by a Listener's Add, Remove and Receive once
// the Listener is closed, and by a Receive that Close interrupts.
var ErrListenerClosed = errors.New("postgres: the Listener is closed")

// errListenerBusy refuses a second concurrent call.
var errListenerBusy = errors.New("postgres: the Listener is in use by another goroutine")

// Listen takes a connection out of sess's pool for good and issues LISTEN for each
// channel. sess must be a *liteorm.DB opened by this package; with another the error
// matches liteorm.ErrUnsupported.
//
// The connection is made as every one of the pool, with its BeforeConnect and AfterConnect
// hooks, but doesn't count for the pool anymore: the pool keeps its size, and each
// Listener is one server connection above it. Listen waits until the pool has a connection
// to give, or room to make one, until ctx ends. DB.Close neither waits for a Listener nor
// ends it: it goes on until its own Close.
//
// Listen doesn't work through a pooler that shares its connections by the transaction. It
// returns an error when the pooler says so at the login, as a recent PgBouncer does. Behind
// another one, Receive gets no notifications.
func Listen(ctx context.Context, sess liteorm.Session, channels ...string) (*Listener, error) {
	pool, ok := Pool(sess)
	if !ok {
		return nil, unsupported.Mark(errors.New("postgres: Listen requires a *liteorm.DB opened by dialect/postgres"))
	}
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	if mode := poolMode(pc.Conn()); mode != "" && mode != sessionPooling {
		pc.Release()
		return nil, fmt.Errorf("postgres: Listen needs a connection of its own to the server, and PgBouncer shares this one (pool_mode %s): it would receive nothing", mode)
	}
	l := &Listener{conn: pc.Hijack(), beforeClose: pool.Config().BeforeClose}
	l.closing, l.close = context.WithCancel(context.Background())
	for _, ch := range channels {
		if err := l.Add(ctx, ch); err != nil {
			_ = l.Close(ctx)
			return nil, err
		}
	}
	return l, nil
}

// Add subscribes to an additional channel on the same connection. On a closed
// Listener it returns ErrListenerClosed.
func (l *Listener) Add(ctx context.Context, channel string) error {
	return l.with(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		// LISTEN takes an identifier, not a parameter; quote it safely.
		_, err := conn.Exec(ctx, "LISTEN "+quoteIdent(channel))
		return err
	})
}

// Remove unsubscribes from a channel. On a closed Listener it returns
// ErrListenerClosed.
func (l *Listener) Remove(ctx context.Context, channel string) error {
	return l.with(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "UNLISTEN "+quoteIdent(channel))
		return err
	})
}

// Receive blocks until the next notification arrives on a subscribed channel,
// ctx is done or the Listener is closed. The returned error matches ctx.Err()
// on cancellation and is ErrListenerClosed on a closed Listener.
func (l *Listener) Receive(ctx context.Context) (Notification, error) {
	var out Notification
	err := l.with(ctx, func(ctx context.Context, conn *pgx.Conn) error {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		out = Notification{Channel: n.Channel, Payload: n.Payload, PID: n.PID}
		return nil
	})
	return out, err
}

// with runs f on the Listener's connection, under a context that is also done
// once Close is called.
func (l *Listener) with(ctx context.Context, f func(context.Context, *pgx.Conn) error) error {
	if !l.use.TryLock() {
		if l.closing.Err() != nil {
			return ErrListenerClosed
		}
		return errListenerBusy
	}
	defer l.use.Unlock()
	if l.conn == nil || l.closing.Err() != nil {
		return ErrListenerClosed
	}
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(l.closing, cancel)()
	err := f(fctx, l.conn)
	if err != nil && l.closing.Err() != nil && ctx.Err() == nil {
		return ErrListenerClosed
	}
	return err
}

// Close closes the connection, after the BeforeClose hook of the pool's configuration. A
// canceled ctx doesn't prevent it. Close may run while a Receive is blocked in another
// goroutine, which then returns ErrListenerClosed. It is idempotent, safe for concurrent use
// and always returns nil, once the connection is closed.
func (l *Listener) Close(ctx context.Context) error {
	if l.close != nil {
		l.close()
	}
	l.use.Lock() // an interrupted call returns promptly
	defer l.use.Unlock()
	conn := l.conn
	if conn == nil {
		return nil
	}
	l.conn = nil
	if l.beforeClose != nil {
		l.beforeClose(conn)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	_ = conn.Close(ctx)
	select {
	case <-conn.PgConn().CleanupDone(): // pgx is still closing one whose call was cut off
	case <-ctx.Done():
	}
	return nil
}

// quoteIdent double-quotes a Postgres identifier via the dialect's quoting (the
// single source of quoting truth) for use in LISTEN/UNLISTEN channel names.
func quoteIdent(s string) string { return string(sqlgen.Postgres.QuoteIdent(nil, s)) }
