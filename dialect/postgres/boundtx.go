package postgres

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"liteorm.org/internal/openrows"
)

var (
	errTxInUse    = errors.New("postgres: another call is using the transaction's connection, which runs one at a time")
	errRowsClosed = errors.New("postgres: the rows are closed")
)

// owner says who may use a connection.
type owner uint8

const (
	nobody owner = iota
	caller       // a call of the program: a statement, a savepoint, one step through a result
	ender        // the call or goroutine that commits or rolls back
)

// gate gives a connection to one goroutine at a time while a transaction that ends with
// its context is open on it. The program's calls come from its goroutines and the end of
// the context comes from another, and a pgx connection is for one of them:
//
//   - Each call owns the connection from its start to its return. Between two calls
//     nobody does, also while a result is open: it is read in steps, each a call.
//   - Whoever ends the transaction owns the connection until that is done. For a context
//     that ends, this is the goroutine that context.AfterFunc starts, unless a Commit, a
//     Rollback or a statement on the pinned handle finds out first and does it.
//   - When a call owns the connection as the context ends, its own context is canceled,
//     and pgx stops it. The connection changes hands when it has returned.
//
// Closing the network connection is the one thing another goroutine may do meanwhile.
type gate struct {
	mu    sync.Mutex
	freed sync.Cond // on mu: the owner has left

	owner     owner
	cancel    context.CancelCauseFunc // stops the call that runs, or the result that is open, unless its context ends with that of the transaction
	result    openResult              // the result that is open
	abandoned int                     // transactions that a goroutine of abandon still has to end
}

// openResult is a result the server may still be sending.
type openResult interface{ closeInner() }

func (g *gate) init() { g.freed.L = &g.mu }

// free lets go of the connection. g.mu is held.
func (g *gate) free() {
	g.owner = nobody
	if g.result == nil && g.cancel != nil {
		g.cancel(nil)
		g.cancel = nil
	}
	g.freed.Broadcast()
}

// leave ends what enter began.
func (g *gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.free()
}

// settle waits until no transaction is being ended.
func (g *gate) settle() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for g.owner == ender || g.abandoned > 0 {
		g.freed.Wait()
	}
}

// stopped is the cause of a call's context that ended with the transaction's.
type stopped struct{ error }

// stoppable is the context of a call that ends with the transaction's too, and then has
// the error of that one.
type stoppable struct{ context.Context }

func (c stoppable) Err() error {
	err := c.Context.Err()
	if err != nil {
		if s, ok := context.Cause(c.Context).(stopped); ok {
			return s.error
		}
	}
	return err
}

// binding ends a transaction when the context it began with does.
type binding struct {
	*gate
	own  gate // the gate of a connection that only the transaction uses
	ctx  context.Context
	tx   pgx.Tx    // the transaction, unbound
	conn *pgx.Conn // the connection it is on
	pool bool      // the connection goes back to the pool with the end of the transaction
	open *openrows.Set
	of   any // the transaction as the owner of results in open

	// Guarded by gate.mu.
	stop func() bool // ends the watch over ctx
	err  error       // why the transaction takes no more statements
	late bool        // because ctx has ended
	over bool        // it has ended, and nothing here uses the connection anymore
	seen bool        // other code has the pgx.Tx, and may ask it for the *pgx.Conn
	lent bool        // other code has the *pgx.Conn, whose use nothing can see
}

// bind returns tx as a transaction that is rolled back when ctx ends. h is the pinned
// connection it is on, or nil. Nothing is watched before start.
func bind(ctx context.Context, tx pgx.Tx, h *heldConn) *boundTx {
	b := &binding{ctx: ctx, tx: tx, conn: tx.Conn()}
	if h != nil {
		b.gate = &h.gate
		h.bound.Store(b)
	} else {
		b.gate, b.pool = &b.own, true
		b.init()
	}
	return &boundTx{Tx: tx, b: b}
}

func (b *binding) start(open *openrows.Set, of any) {
	b.mu.Lock() // expire may run before b.stop is set
	defer b.mu.Unlock()
	b.open, b.of = open, of
	b.stop = context.AfterFunc(b.ctx, b.expire)
}

// refusal returns why the transaction takes no more statements, or nil. b.mu is held.
func (b *binding) refusal() error {
	if b.err == nil {
		if ended := b.ctx.Err(); ended != nil {
			b.err, b.late = withContextError(b.ctx, pgx.ErrTxClosed), true
		}
	}
	return b.err
}

func (b *binding) check() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refusal()
}

func (b *binding) isOver() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

// gone reports whether there is no transaction on the connection anymore.
func (b *binding) gone() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refusal() != nil || b.owner == nobody && noTransaction(b.conn)
}

// aborted reports whether the transaction takes a rollback only, because a statement failed.
func (b *binding) aborted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refusal() == nil && b.owner == nobody && failedTransaction(b.conn)
}

// enter takes the connection for a call with ctx, and returns the context to make it with.
// leave gives the connection back.
func (b *binding) enter(ctx context.Context) (context.Context, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.refusal(); err != nil {
		return nil, err
	}
	if b.owner != nobody {
		return nil, errTxInUse
	}
	return b.take(ctx), nil
}

// enterBeside is enter for a call on the pinned handle that the transaction began on. Once
// the transaction has ended, the call has the connection without it, and the result is
// false. When its context has ended and nobody has rolled it back yet, the call does.
func (b *binding) enterBeside(ctx context.Context) (context.Context, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		switch {
		case b.over:
			return ctx, false, nil
		case b.owner == caller:
			return nil, false, errTxInUse
		case b.owner == ender:
			b.freed.Wait()
		case b.refusal() != nil:
			_ = b.cut()
		default:
			return b.take(ctx), true, nil
		}
	}
}

// take gives the connection to a call with ctx. b.mu is held.
func (b *binding) take(ctx context.Context) context.Context {
	b.owner = caller
	if b.result != nil || ctx.Done() == b.ctx.Done() {
		return ctx // pgx refuses the call, or ctx ends with the transaction's
	}
	ctx, b.cancel = context.WithCancelCause(ctx)
	return stoppable{ctx}
}

// expire ends the transaction, whose context has ended. When other code has the connection,
// it only closes that, for the server to roll back; the pool gets its place back when the
// transaction is committed or rolled back.
func (b *binding) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.over {
		return
	}
	_ = b.refusal()
	if b.cancel != nil {
		b.cancel(stopped{b.ctx.Err()})
	}
	for !b.lent && b.owner != nobody {
		b.freed.Wait()
	}
	switch {
	case b.over:
	case b.lent:
		b.kill()
	default:
		_ = b.cut()
	}
}

// kill closes the network connection, which is safe while another goroutine uses it.
func (b *binding) kill() { _ = b.conn.PgConn().Conn().Close() }

// cut rolls back a transaction whose context has ended, or that was abandoned, on a
// context of its own. A connection that other code may still ask the pgx.Tx for doesn't go
// back to the pool: that code can't know yet that it is no longer in the transaction. b.mu
// is held, but not while cut works, and nobody owns the connection.
func (b *binding) cut() error {
	if ended := b.ctx.Err(); ended != nil && b.cancel != nil {
		b.cancel(stopped{ended}) // closing the result must not read what is left of it
	}
	result, drop := b.result, b.pool && b.seen
	return b.finish(func() error {
		if result != nil {
			result.closeInner()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), closeTimeout)
		defer cancel()
		if drop {
			_, _ = b.conn.Exec(ctx, "rollback")
			_ = b.conn.Close(ctx)
		}
		err := b.tx.Rollback(ctx)
		if drop {
			err = nil // that of the closed connection
		}
		b.open.CloseOthers(b.of)
		b.open.Forget(b.of)
		return err
	})
}

// finish runs end, which ends the transaction. b.mu is held, but not while end runs, and
// nobody owns the connection.
func (b *binding) finish(end func() error) error {
	b.owner = ender
	b.stop()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.over, b.result = true, nil
		if b.err == nil {
			b.err = pgx.ErrTxClosed
		}
		b.free()
	}()
	return end()
}

// claim waits until a Commit or Rollback may end the transaction. b.mu is held. It returns
// an error when that has happened. It doesn't wait for a call of another goroutine, unless
// the end of the context stops that; it abandons the transaction.
func (b *binding) claim() error {
	for {
		switch {
		case b.over:
			return b.err
		case b.owner == nobody:
			return nil
		case b.owner == caller && b.refusal() == nil:
			b.abandon()
			return errTxInUse
		}
		b.freed.Wait()
	}
}

// abandon breaks the connection under the call that uses it, and leaves it to a goroutine
// to end the transaction once that has returned. b.mu is held.
func (b *binding) abandon() {
	b.err = pgx.ErrTxClosed
	b.abandoned++
	go func() {
		b.kill()
		b.mu.Lock()
		defer b.mu.Unlock()
		for b.owner != nobody {
			b.freed.Wait()
		}
		if !b.over {
			_ = b.cut()
		}
		b.abandoned--
		b.freed.Broadcast()
	}()
}

// commit commits the transaction. When its context has ended, it is rolled back instead,
// and the error is the context's.
func (b *binding) commit(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.claim(); err != nil {
		return err
	}
	if ended := b.ctx.Err(); ended != nil {
		_ = b.cut()
		return ended
	}
	return b.finish(func() error { return commit(ctx, b.tx) })
}

func (b *binding) rollback(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.claim(); err != nil {
		return err
	}
	if b.ctx.Err() != nil {
		return b.cut()
	}
	return b.finish(func() error { return b.tx.Rollback(ctx) })
}

// share notes that other code gets the pgx.Tx.
func (b *binding) share() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = true
}

// lend notes that other code gets the *pgx.Conn. When the context of the transaction has
// ended, that code finds a closed connection.
func (b *binding) lend() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.owner == ender {
		b.freed.Wait()
	}
	b.lent = true
	if _ = b.refusal(); b.late && (!b.over || !b.pool) { // else cut has closed it
		b.kill()
	}
	b.freed.Broadcast() // expire no longer waits
}

// opened returns what a query of a call that owns the connection returned.
func (b *binding) opened(rows pgx.Rows, err error) (pgx.Rows, error) {
	r := &boundRows{Rows: rows, cursor: cursor{b: b}}
	if err != nil {
		r.done, r.err = true, withContextError(b.ctx, err)
		return r, r.err
	}
	b.result = r
	return r, nil
}

// boundTx is a transaction, or a savepoint of one, that takes the connection through a
// binding. The methods of pgx.Tx that it doesn't have go to the transaction unseen.
type boundTx struct {
	pgx.Tx
	b         *binding
	savepoint bool
}

func (t *boundTx) Begin(ctx context.Context) (pgx.Tx, error) {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer t.b.leave()
	sp, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, withContextError(t.b.ctx, err)
	}
	return &boundTx{Tx: sp, b: t.b, savepoint: true}, nil
}

func (t *boundTx) Commit(ctx context.Context) error {
	if !t.savepoint {
		return t.b.commit(ctx)
	}
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return err
	}
	defer t.b.leave()
	return withContextError(t.b.ctx, t.Tx.Commit(ctx))
}

func (t *boundTx) Rollback(ctx context.Context) error {
	if !t.savepoint {
		return t.b.rollback(ctx)
	}
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return err
	}
	defer t.b.leave()
	return withContextError(t.b.ctx, t.Tx.Rollback(ctx))
}

func (t *boundTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer t.b.leave()
	tag, err := t.Tx.Exec(ctx, query, args...)
	return tag, withContextError(t.b.ctx, err)
}

func (t *boundTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return &boundRows{cursor: cursor{b: t.b, done: true, err: err}}, err
	}
	defer t.b.leave()
	return t.b.opened(t.Tx.Query(ctx, query, args...))
}

func (t *boundTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	rows, _ := t.Query(ctx, query, args...)
	return boundRow{rows}
}

func (t *boundTx) Prepare(ctx context.Context, name, query string) (*pgconn.StatementDescription, error) {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer t.b.leave()
	sd, err := t.Tx.Prepare(ctx, name, query)
	return sd, withContextError(t.b.ctx, err)
}

func (t *boundTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return 0, err
	}
	defer t.b.leave()
	n, err := t.Tx.CopyFrom(ctx, table, columns, src)
	return n, withContextError(t.b.ctx, err)
}

func (t *boundTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	ctx, err := t.b.enter(ctx)
	if err != nil {
		return pgx.FailedBatchResults(batch, err)
	}
	defer t.b.leave()
	r := &boundBatch{BatchResults: t.Tx.SendBatch(ctx, batch), cursor: cursor{b: t.b}}
	t.b.result = r
	return r
}

// LargeObjects works on the connection unseen, as Conn does.
func (t *boundTx) LargeObjects() pgx.LargeObjects {
	t.b.lend()
	return t.Tx.LargeObjects()
}

func (t *boundTx) Conn() *pgx.Conn {
	t.b.lend()
	return t.Tx.Conn()
}

// cursor is the state of a result that is read in steps.
type cursor struct {
	b    *binding
	part bool // the result of one query of a batch

	// Written by the owner of the connection, or under b.mu once the transaction is refused.
	done bool // read to its end, closed, or cut off by the end of the transaction
	err  error
}

// hold takes the connection for a step, and leave gives it back. It returns false when the
// result is done, as it is when the transaction has ended.
func (c *cursor) hold() bool {
	b := c.b
	b.mu.Lock()
	defer b.mu.Unlock()
	for !c.done && b.refusal() == nil && b.owner != nobody {
		b.freed.Wait()
	}
	if !c.done && b.err != nil {
		c.done, c.err = true, b.err
	}
	if c.done {
		return false
	}
	b.owner = caller
	return true
}

// finish says that the result ended with err. The connection is held.
func (c *cursor) finish(err error) {
	c.done, c.err = true, withContextError(c.b.ctx, err)
	if !c.part {
		c.b.result = nil
	}
}

// failure returns the error the result ended with, and nil while it is open.
func (c *cursor) failure() error {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	if !c.done && c.b.refusal() != nil {
		c.done, c.err = true, c.b.err
	}
	return c.err
}

// closedErr is the error of a step through a result that is done.
func (c *cursor) closedErr() error {
	if err := c.failure(); err != nil {
		return err
	}
	return errRowsClosed
}

// boundRows is the rows of a query in a transaction with a binding.
type boundRows struct {
	pgx.Rows // nil when the query was refused
	cursor
	tag    pgconn.CommandTag
	fields []pgconn.FieldDescription
}

func (r *boundRows) closeInner() { r.Rows.Close() }

func (r *boundRows) end() {
	r.Rows.Close()
	r.tag = r.Rows.CommandTag()
	r.finish(r.Rows.Err())
}

func (r *boundRows) Next() bool {
	if !r.hold() {
		return false
	}
	defer r.b.leave()
	if r.Rows.Next() {
		return true
	}
	r.end()
	return false
}

func (r *boundRows) Scan(dest ...any) error {
	if !r.hold() {
		return r.closedErr()
	}
	defer r.b.leave()
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.end()
	}
	return err
}

func (r *boundRows) Values() ([]any, error) {
	if !r.hold() {
		return nil, r.closedErr()
	}
	defer r.b.leave()
	vals, err := r.Rows.Values()
	if err != nil {
		r.end()
	}
	return vals, err
}

// RawValues returns copies, since the connection's buffer has other uses once the
// transaction has ended.
func (r *boundRows) RawValues() [][]byte {
	if !r.hold() {
		return nil
	}
	defer r.b.leave()
	raw := slices.Clone(r.Rows.RawValues())
	for i, v := range raw {
		raw[i] = slices.Clone(v)
	}
	return raw
}

func (r *boundRows) Close() {
	if r.hold() {
		defer r.b.leave()
		r.end()
	}
}

func (r *boundRows) Err() error { return r.failure() }

func (r *boundRows) CommandTag() pgconn.CommandTag {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.tag
}

// FieldDescriptions copies what the connection keeps for one result at a time. The first
// call after the transaction has ended comes too late, and gets nil.
func (r *boundRows) FieldDescriptions() []pgconn.FieldDescription {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	if r.fields == nil && r.Rows != nil && r.b.refusal() == nil && r.b.owner == nobody {
		r.fields = slices.Clone(r.Rows.FieldDescriptions())
	}
	return r.fields
}

// TypeMap is of the connection, as Conn is.
func (r *boundRows) TypeMap() *pgtype.Map {
	if r.Rows == nil {
		return nil
	}
	r.b.lend()
	return r.Rows.TypeMap()
}

func (r *boundRows) Conn() *pgx.Conn {
	if r.Rows == nil {
		return nil
	}
	r.b.lend()
	return r.Rows.Conn()
}

// boundRow is the first of rows, as pgx's QueryRow gives it.
type boundRow struct{ rows pgx.Rows }

func (r boundRow) Scan(dest ...any) error {
	defer r.rows.Close()
	for _, d := range dest {
		if _, ok := d.(*pgtype.DriverBytes); ok {
			return errors.New("postgres: QueryRow can't scan into *pgtype.DriverBytes")
		}
	}
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}

// boundBatch is the results of a batch in a transaction with a binding.
type boundBatch struct {
	pgx.BatchResults
	cursor
}

func (r *boundBatch) closeInner() { _ = r.BatchResults.Close() }

func (r *boundBatch) Exec() (pgconn.CommandTag, error) {
	if !r.hold() {
		return pgconn.CommandTag{}, r.closedErr()
	}
	defer r.b.leave()
	tag, err := r.BatchResults.Exec()
	return tag, withContextError(r.b.ctx, err)
}

func (r *boundBatch) Query() (pgx.Rows, error) {
	if !r.hold() {
		err := r.closedErr()
		return &boundRows{cursor: cursor{b: r.b, done: true, err: err}}, err
	}
	defer r.b.leave()
	rows, err := r.BatchResults.Query()
	err = withContextError(r.b.ctx, err)
	return &boundRows{Rows: rows, cursor: cursor{b: r.b, part: true, done: err != nil, err: err}}, err
}

func (r *boundBatch) QueryRow() pgx.Row {
	rows, _ := r.Query()
	return boundRow{rows}
}

func (r *boundBatch) Close() error {
	if !r.hold() {
		return r.failure()
	}
	defer r.b.leave()
	err := r.BatchResults.Close()
	r.finish(err)
	return withContextError(r.b.ctx, err)
}

var (
	_ pgx.Tx           = (*boundTx)(nil)
	_ pgx.Rows         = (*boundRows)(nil)
	_ pgx.BatchResults = (*boundBatch)(nil)
)
