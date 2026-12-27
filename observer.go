package liteorm

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"liteorm.org/internal/typedarg"
)

// QueryOp is the kind of statement a QueryEvent describes.
type QueryOp uint8

const (
	// OpQuery is a statement run through Query: a SELECT, or a write
	// whose RETURNING / OUTPUT rows are read back.
	OpQuery QueryOp = iota
	// OpExec is a statement run through Exec: an INSERT, UPDATE, DELETE,
	// or DDL statement.
	OpExec
	// OpBegin is the start of a transaction, or of a nested one (a savepoint).
	OpBegin
	// OpCommit is the commit of a transaction, or the release of a savepoint.
	OpCommit
	// OpRollback is the rollback of a transaction, or to a savepoint.
	OpRollback
)

// String returns "query", "exec", "begin", "commit" or "rollback", a
// low-cardinality label for metrics and span names.
func (op QueryOp) String() string {
	switch op {
	case OpQuery:
		return "query"
	case OpExec:
		return "exec"
	case OpBegin:
		return "begin"
	case OpCommit:
		return "commit"
	case OpRollback:
		return "rollback"
	}
	return "QueryOp(" + strconv.Itoa(int(op)) + ")"
}

// Message returns the slog message the statement log uses for op: MsgQuery,
// MsgExec, MsgBegin, MsgCommit or MsgRollback.
func (op QueryOp) Message() string {
	switch op {
	case OpQuery:
		return MsgQuery
	case OpExec:
		return MsgExec
	case OpBegin:
		return MsgBegin
	case OpCommit:
		return MsgCommit
	case OpRollback:
		return MsgRollback
	}
	return "liteorm." + op.String()
}

// The SQL of the events that begin and end a transaction. It names the step the
// same way on every backend; the statement a driver sends for it can differ.
const (
	sqlBegin             = "BEGIN"
	sqlCommit            = "COMMIT"
	sqlRollback          = "ROLLBACK"
	sqlSavepoint         = "SAVEPOINT"
	sqlReleaseSavepoint  = "RELEASE SAVEPOINT"
	sqlRollbackSavepoint = "ROLLBACK TO SAVEPOINT"
)

// QueryEvent describes one executed statement, or one step that begins or ends a
// transaction, handed to an Observer around its execution. The same event value is passed to BeforeQuery and AfterQuery, so an
// observer can stash state on the context in BeforeQuery and read the completed
// Duration / Rows / Err in AfterQuery. Op is OpQuery for a query (SELECT or a
// RETURNING write read back) or OpExec for a statement (INSERT/UPDATE/DELETE/DDL).
//
// OpBegin, OpCommit and OpRollback are the steps of a transaction. Their SQL is BEGIN,
// COMMIT or ROLLBACK, and for a nested transaction SAVEPOINT, RELEASE SAVEPOINT or
// ROLLBACK TO SAVEPOINT, on every backend, whatever its driver sends. A Commit or
// Rollback of a transaction that is over, such as a deferred Rollback after the Commit,
// is no event. Neither is the rollback of a transaction whose context has ended, which
// the backend does by itself; a Rollback called after that is an event without an error.
type QueryEvent struct {
	Op  QueryOp // the kind of statement
	SQL string  // the SQL text, with the dialect's placeholders
	// Args is the bind arguments, always the real values — WithLogArgs(false)
	// redacts arguments in the statement LOG only, not here. An observer that
	// forwards Args to a tracing/metrics/audit sink must redact sensitive values
	// itself. The slice is the event's own: replacing an element changes what the
	// observers after it and the statement log see, not what the statement binds. The
	// values are the statement's, so don't change one in place, such as the bytes of
	// a []byte.
	Args     []any
	Start    time.Time     // when execution began
	Duration time.Duration // how long it took, for a query up to its first row (set before AfterQuery)
	Rows     int64         // rows affected for an Exec; -1 for any other Op
	Err      error         // the execution error, if any, but not one met after a query's first row (set before AfterQuery)
}

// Observer wraps statement execution for tracing, metrics, or audit — the seam
// LiteORM's own statement logging rides on. BeforeQuery runs before the statement
// (observers in registration order) and may return a derived context carrying
// per-statement state (an open span, a timer); that context is threaded into the
// executed statement and back to AfterQuery. AfterQuery runs after the statement
// (in reverse order), with the event's Duration, Rows, and Err filled in. Return
// ctx unchanged from BeforeQuery when there is nothing to carry.
//
// A context an observer derives with a cancellation or a deadline of its own
// covers the statement up to AfterQuery, so AfterQuery may cancel it. For a query
// AfterQuery runs once the first row is there: the other rows are read after that,
// under the context the caller passed, and see the derived context's values but
// not its cancellation. A transaction goes on after its BEGIN in the same way, under
// the context the caller passed, whose end alone stops the BEGIN too.
//
// Register observers with WithObserver. They fire for statements on a *DB, on
// any transaction started from it, and on any handle pinned to one of its
// connections (DB.RunPinned, and a backend's pinning accessors such as sqlite.PinNative).
type Observer interface {
	// BeforeQuery runs before the statement; the context it returns is passed
	// on to the statement and to AfterQuery.
	BeforeQuery(ctx context.Context, ev *QueryEvent) context.Context
	// AfterQuery runs after the statement, with ev's Duration, Rows and Err set.
	AfterQuery(ctx context.Context, ev *QueryEvent)
}

// stmtObs is the per-handle observability config shared by *DB and *Tx: the
// registered observers plus the built-in slog logging, which consumes the same
// event last.
type stmtObs struct {
	log       *slog.Logger
	logArgs   bool
	observers []Observer
}

// active reports whether any observation is needed — an observer is registered,
// or statement logging is on. When false, the front door skips the event
// machinery entirely (the zero-overhead fast path).
func (o stmtObs) active(ctx context.Context) bool {
	return len(o.observers) > 0 || o.log.Enabled(ctx, slog.LevelDebug)
}

// begin builds the event and runs the before-chain in registration order,
// threading each observer's returned context forward.
func (o stmtObs) begin(ctx context.Context, op QueryOp, query string, args []any) (context.Context, *QueryEvent) {
	ev := &QueryEvent{Op: op, SQL: query, Args: typedarg.Plain(args), Start: time.Now(), Rows: -1}
	if len(o.observers) > 0 {
		ev.Args = slices.Clone(ev.Args) // an observer may redact them there
	}
	for _, ob := range o.observers {
		ctx = ob.BeforeQuery(ctx, ev)
	}
	return ctx, ev
}

// end fills in the result, runs the after-chain in reverse order (the onion), and
// then emits the built-in statement log from the same event.
func (o stmtObs) end(ctx context.Context, ev *QueryEvent, err error, rows int64) {
	ev.Duration = time.Since(ev.Start)
	ev.Err = err
	ev.Rows = rows
	for _, ob := range slices.Backward(o.observers) {
		ob.AfterQuery(ctx, ev)
	}
	if o.log.Enabled(ctx, slog.LevelDebug) {
		logStmt(ctx, o.log, ev.Op.Message(), ev.SQL, ev.Args, o.logArgs, ev.Duration, rows, err)
	}
}

// startRows advances rows to the first row, which the returned Rows gives again.
// Its Err is then the error of a statement that failed before giving one.
func startRows(rows Rows) *startedRows {
	// A driver may forget the columns of a result once it has no more rows.
	cols, err := rows.Columns()
	return &startedRows{Rows: rows, cols: cols, colsErr: err, held: rows.Next()}
}

// startedRows is a result already advanced to its first row.
type startedRows struct {
	Rows
	cols    []string
	colsErr error
	held    bool // the next Next gives the row rows is already at
}

func (r *startedRows) Next() bool {
	if r.held {
		r.held = false
		return true
	}
	return r.Rows.Next()
}

func (r *startedRows) Close() error {
	r.held = false
	return r.Rows.Close()
}

func (r *startedRows) Columns() ([]string, error) { return r.cols, r.colsErr }

// statementContext returns the context a query runs under, given the caller's
// context and the one the observers derived from it. release must be called with
// the query's rows, before AfterQuery: from then on the derived context's end no
// longer affects them.
//
// Until release, the statement is canceled when either context ends. A derived
// context that adds no cancellation of its own is used as it is.
func statementContext(caller, derived context.Context) (ctx context.Context, release func(Rows) Rows) {
	if done := derived.Done(); done == nil || done == caller.Done() {
		return derived, func(rows Rows) Rows { return rows }
	}
	inner, cancel := context.WithCancel(caller)
	stop := context.AfterFunc(derived, cancel)
	return &queryContext{Context: inner, caller: caller, derived: derived}, func(rows Rows) Rows {
		stop()
		if rows == nil {
			cancel()
			return nil
		}
		return &releasingRows{Rows: rows, cancel: cancel}
	}
}

// transactionContext returns the context a transaction begins with, given the
// caller's context and the one the observers derived from it: the transaction lasts
// as long as the caller's, and carries the derived one's values.
func transactionContext(caller, derived context.Context) context.Context {
	if derived.Done() == caller.Done() {
		return derived
	}
	return &queryContext{Context: caller, caller: caller, derived: derived}
}

// queryContext is the context of a query or a transaction when an observer derived a
// cancelable one: it carries the derived context's values over another cancellation.
type queryContext struct {
	context.Context // whose end is this one's: caller, or for a query a child of it, canceled too when derived ends before release
	caller, derived context.Context
}

// Value returns the derived context's value for key.
func (c *queryContext) Value(key any) any { return c.derived.Value(key) }

// Err reports why the context ended: the caller's reason, else the derived
// context's.
func (c *queryContext) Err() error {
	err := c.Context.Err()
	if err == nil {
		return nil
	}
	return cmp.Or(c.caller.Err(), c.derived.Err(), err)
}

// releasingRows releases the query's context once the rows are closed. It keeps
// the rows' error as of then, so releasing the context never becomes the error.
type releasingRows struct {
	Rows
	cancel context.CancelFunc
	closed bool
	err    error
}

func (r *releasingRows) Close() error {
	err := r.Rows.Close()
	if !r.closed {
		r.closed, r.err = true, r.Rows.Err()
		r.cancel()
	}
	return err
}

func (r *releasingRows) Err() error {
	if r.closed {
		return r.err
	}
	return r.Rows.Err()
}
