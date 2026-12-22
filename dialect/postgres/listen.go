package postgres

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// Pool returns the underlying *pgxpool.Pool for a liteorm.Session opened by this
// package, so Postgres-specific features (LISTEN/NOTIFY) can acquire a dedicated
// connection. The second result is false for any other backend. The pgx type
// stays out of the core: this lives in the Postgres backend, which owns it.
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
	_, err := sess.ExecContext(ctx, "SELECT pg_notify($1, $2)", channel, payload)
	return err
}

// Listener subscribes to one or more LISTEN channels on a single dedicated
// connection (LISTEN is connection-scoped, so it cannot use the pool's
// round-robin). Receive blocks until a notification arrives or ctx is cancelled.
// Run one Receive loop per Listener: Add, Remove and Receive are not for
// concurrent use, and one called while another runs returns an error. Close may
// be called from any goroutine at any time. Always Close it to UNLISTEN and
// return the connection to the pool.
type Listener struct {
	use     sync.Mutex         // held by the call that is using pc
	pc      *pgxpool.Conn      // guarded by use; nil once closed
	closing context.Context    // done as soon as Close is called
	close   context.CancelFunc // ends closing
}

// ErrListenerClosed is returned by a Listener's Add, Remove and Receive once
// the Listener is closed, and by a Receive that Close interrupts.
var ErrListenerClosed = errors.New("postgres: the Listener is closed")

// errListenerBusy refuses a second concurrent call.
var errListenerBusy = errors.New("postgres: the Listener is in use by another goroutine")

// Listen acquires a dedicated connection from sess's pool and issues LISTEN for
// each channel. sess must be a *liteorm.DB opened by this package.
func Listen(ctx context.Context, sess liteorm.Session, channels ...string) (*Listener, error) {
	pool, ok := Pool(sess)
	if !ok {
		return nil, errors.New("postgres: Listen requires a *liteorm.DB opened by dialect/postgres")
	}
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	l := &Listener{pc: pc}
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
	return l.with(ctx, func(ctx context.Context, pc *pgxpool.Conn) error {
		// LISTEN takes an identifier, not a parameter; quote it safely.
		_, err := pc.Exec(ctx, "LISTEN "+quoteIdent(channel))
		return err
	})
}

// Remove unsubscribes from a channel. On a closed Listener it returns
// ErrListenerClosed.
func (l *Listener) Remove(ctx context.Context, channel string) error {
	return l.with(ctx, func(ctx context.Context, pc *pgxpool.Conn) error {
		_, err := pc.Exec(ctx, "UNLISTEN "+quoteIdent(channel))
		return err
	})
}

// Receive blocks until the next notification arrives on a subscribed channel,
// ctx is done or the Listener is closed. The returned error matches ctx.Err()
// on cancellation and is ErrListenerClosed on a closed Listener.
func (l *Listener) Receive(ctx context.Context) (Notification, error) {
	var out Notification
	err := l.with(ctx, func(ctx context.Context, pc *pgxpool.Conn) error {
		n, err := pc.Conn().WaitForNotification(ctx)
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
func (l *Listener) with(ctx context.Context, f func(context.Context, *pgxpool.Conn) error) error {
	if !l.use.TryLock() {
		if l.closing.Err() != nil {
			return ErrListenerClosed
		}
		return errListenerBusy
	}
	defer l.use.Unlock()
	if l.pc == nil || l.closing.Err() != nil {
		return ErrListenerClosed
	}
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(l.closing, cancel)()
	err := f(fctx, l.pc)
	if err != nil && l.closing.Err() != nil && ctx.Err() == nil {
		return ErrListenerClosed
	}
	return err
}

// Close unsubscribes the dedicated connection from every channel (UNLISTEN *),
// discards any notification it has already received, and returns it to the
// pool, so a later user of that connection sees no notification meant for this
// Listener. UNLISTEN runs with a short timeout of its own, so a cancelled ctx
// does not prevent it; when it fails the connection is closed and dropped from
// the pool instead of being returned. Close may run while a Receive is blocked
// in another goroutine, which then returns ErrListenerClosed. It is idempotent,
// safe for concurrent use and always returns nil, once the connection is given
// back.
func (l *Listener) Close(ctx context.Context) error {
	if l.close != nil {
		l.close()
	}
	l.use.Lock() // an interrupted call returns promptly
	defer l.use.Unlock()
	pc := l.pc
	if pc == nil {
		return nil
	}
	l.pc = nil
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlistenTimeout)
	defer cancel()
	if _, err := pc.Exec(uctx, "UNLISTEN *"); err != nil {
		_ = pc.Hijack().Close(uctx)
		return nil
	}
	discardNotifications(pc.Conn())
	pc.Release()
	return nil
}

// unlistenTimeout bounds the UNLISTEN * that Close sends.
const unlistenTimeout = 5 * time.Second

// discardNotifications drops the notifications c has buffered. After UNLISTEN *
// completes no more can arrive, so draining with an already-cancelled context
// returns each buffered one and then stops without touching the connection.
func discardNotifications(c *pgx.Conn) {
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for {
		n, _ := c.WaitForNotification(done)
		if n == nil {
			return
		}
	}
}

// quoteIdent double-quotes a Postgres identifier via the dialect's quoting (the
// single source of quoting truth) for use in LISTEN/UNLISTEN channel names.
func quoteIdent(s string) string { return string(sqlgen.Postgres.QuoteIdent(nil, s)) }
