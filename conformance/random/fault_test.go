package random_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// statementFault acts at the n-th statement of an operation, the steps that begin and end its
// transactions included.
type statementFault struct {
	left   int
	after  bool
	act    func()
	refuse error // what the statement returns instead of running
	locks  bool  // passes over statements that read no table
	fired  bool
}

// faultObserver runs the statementFault that is set, if any.
type faultObserver struct {
	now atomic.Pointer[statementFault]
}

func (o *faultObserver) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	f := o.now.Load()
	if f == nil || ev.Op == liteorm.OpRollback {
		return ctx
	}
	if f.locks && ev.Op == liteorm.OpQuery && !strings.Contains(ev.SQL, "FROM") && !strings.Contains(ev.SQL, "INTO") {
		return ctx
	}
	if f.left--; f.left == 0 && !f.after {
		f.fired = true
		if f.act != nil {
			f.act()
		}
	}
	return ctx
}

func (o *faultObserver) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	if f := o.now.Load(); f != nil && ev.Op != liteorm.OpRollback && f.left == 0 && f.after && !f.fired {
		f.fired = true
		f.act()
	}
}

// refused returns the error for the statement that runs now, when it is the one to refuse.
func (o *faultObserver) refused() error {
	if f := o.now.Load(); f != nil && f.refuse != nil && f.fired {
		err := f.refuse
		f.refuse = nil
		return err
	}
	return nil
}

// refusing is a backend whose statements can be refused, in place of being sent.
type refusing struct {
	liteorm.Querier
	o *faultObserver
}

func (q refusing) Query(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if err := q.o.refused(); err != nil {
		return nil, err
	}
	return q.Querier.Query(ctx, query, args...)
}

func (q refusing) Exec(ctx context.Context, query string, args ...any) (liteorm.Result, error) {
	if err := q.o.refused(); err != nil {
		return nil, err
	}
	return q.Querier.Exec(ctx, query, args...)
}

func (q refusing) Stats() liteorm.PoolStats { return q.Querier.(liteorm.StatsProvider).Stats() }

func (q refusing) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	return q.BeginTx(ctx, liteorm.TxOptions{})
}

func (q refusing) BeginTx(ctx context.Context, opts liteorm.TxOptions) (liteorm.BackendTx, error) {
	if err := q.o.refused(); err != nil {
		return nil, err
	}
	tx, err := q.Querier.(liteorm.Beginner).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return refusingTx{refusing{tx, q.o}, tx}, nil
}

type refusingTx struct {
	refusing
	tx liteorm.BackendTx
}

func (t refusingTx) Begin(ctx context.Context) (liteorm.BackendTx, error) {
	if err := t.o.refused(); err != nil {
		return nil, err
	}
	tx, err := t.tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return refusingTx{refusing{tx, t.o}, tx}, nil
}

func (t refusingTx) Commit(ctx context.Context) error {
	if err := t.o.refused(); err != nil {
		return errors.Join(err, t.tx.Rollback(ctx)) // as a server does
	}
	return t.tx.Commit(ctx)
}

func (t refusingTx) Rollback(ctx context.Context) error { return t.tx.Rollback(ctx) }

// faultMode is the session that an operation runs on.
type faultMode string

const (
	onDB     faultMode = "on the database"
	inTx     faultMode = "in a transaction"
	inNested faultMode = "in a nested transaction whose error is ignored"
	inOwn    faultMode = "in a nested transaction with a context of its own"
)

// faultHunt runs operations, one thing of each goes wrong, and checks what is left.
type faultHunt struct {
	tg       *target
	own      *liteorm.DB // of the test itself, past everything that fails
	observed *liteorm.DB // the operations run on it
	refuses  *liteorm.DB // the same, where a statement can be refused
	o        *faultObserver
	p        *proxy // nil on SQLite

	seed   *faultSeed
	before string
	fresh  bool // the tables hold before

	runs, unknown, done int
	stale               int // statements that found out about a connection that was cut in the pool
	failed, stored      map[string]int
}

func newFaultHunt(t *testing.T, tg *target) *faultHunt {
	t.Helper()
	ctx := t.Context()
	own, err := tg.open(ctx, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = own.Close() })
	h := &faultHunt{tg: tg, own: own, o: &faultObserver{}, failed: map[string]int{}, stored: map[string]int{}}
	dsn := tg.dsn
	if tg.traits.name != "sqlite" {
		h.p = newProxy(t, serverOf(t, dsn))
		dsn = h.p.through(t, dsn)
	}
	if h.observed, err = tg.dial(ctx, dsn, liteorm.WithObserver(h.o)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.observed.Close() })
	h.refuses = liteorm.New(refusing{h.observed.Querier(), h.o}, h.observed.Dialect(), liteorm.WithObserver(h.o))
	if err := faultSchema(ctx, own); err != nil {
		t.Fatal(err)
	}
	return h
}

// reset puts the rows back that are there before an operation.
func (h *faultHunt) reset(ctx context.Context) error {
	if h.fresh {
		return nil
	}
	seed, err := seedFaults(ctx, h.own)
	if err != nil {
		return err
	}
	h.seed, h.fresh = seed, true
	h.before, err = dumpFaults(ctx, h.own)
	return err
}

// fault is one thing that goes wrong.
type fault struct {
	name string
	// set prepares it and returns the context and the handle for the operation, and a
	// function that says whether it went wrong.
	set func(ctx context.Context, h *faultHunt, at int) (context.Context, *liteorm.DB, func() bool)
	// unsent says that the server never got the statement, so that a call that returns an
	// error has stored nothing.
	unsent bool
	// server says that it needs one.
	server bool
	wants  error // an error the call has to return matches it, when set
}

var errMadeUp = errors.New("refused")

func atStatement(f func(cancel func(), h *faultHunt) statementFault) func(context.Context, *faultHunt, int) (context.Context, *liteorm.DB, func() bool) {
	return func(ctx context.Context, h *faultHunt, at int) (context.Context, *liteorm.DB, func() bool) {
		ctx, cancel := context.WithCancel(ctx)
		sf := f(cancel, h)
		sf.left = at
		h.o.now.Store(&sf)
		db := h.observed
		if sf.refuse != nil {
			db = h.refuses
		}
		return ctx, db, func() bool { h.o.now.Store(nil); cancel(); return sf.fired }
	}
}

func atRequest(kind cutKind) func(context.Context, *faultHunt, int) (context.Context, *liteorm.DB, func() bool) {
	return func(ctx context.Context, h *faultHunt, at int) (context.Context, *liteorm.DB, func() bool) {
		ctx, cancel := context.WithCancel(ctx)
		h.p.arm(kind, at, cancel)
		return ctx, h.observed, func() bool { fired := h.p.disarm(); cancel(); return fired }
	}
}

func atHook(fail func(cancel func(), h *faultHunt) error) func(context.Context, *faultHunt, int) (context.Context, *liteorm.DB, func() bool) {
	return func(ctx context.Context, h *faultHunt, at int) (context.Context, *liteorm.DB, func() bool) {
		ctx, cancel := context.WithCancel(ctx)
		f := &hookFault{left: at, fail: func() error { return fail(cancel, h) }}
		return context.WithValue(ctx, hookKey{}, f), h.observed, func() bool { cancel(); return f.left <= 0 }
	}
}

var faults = []fault{
	{name: "cancel before statement", unsent: true, wants: context.Canceled, set: atStatement(func(cancel func(), _ *faultHunt) statementFault { return statementFault{act: cancel} })},
	{name: "cancel after statement", wants: context.Canceled, set: atStatement(func(cancel func(), _ *faultHunt) statementFault { return statementFault{act: cancel, after: true} })},
	{name: "refuse statement", unsent: true, wants: errMadeUp, set: atStatement(func(func(), *faultHunt) statementFault { return statementFault{refuse: errMadeUp} })},
	{name: "deadlock at statement", unsent: true, wants: liteorm.ErrDeadlock, set: atStatement(func(func(), *faultHunt) statementFault {
		return statementFault{locks: true, refuse: fmt.Errorf("%w: made up", liteorm.ErrDeadlock)}
	})},
	{name: "cut before statement", unsent: true, server: true, set: atStatement(func(_ func(), h *faultHunt) statementFault { return statementFault{act: h.p.cutAll} })},
	{name: "cut after statement", server: true, set: atStatement(func(_ func(), h *faultHunt) statementFault { return statementFault{act: h.p.cutAll, after: true} })},
	{name: "cut request", unsent: true, server: true, set: atRequest(cutRequest)},
	{name: "cut answer", server: true, set: atRequest(cutAnswer)},
	{name: "cut in the answer", server: true, set: atRequest(cutMiddle)},
	{name: "cancel at request", server: true, wants: context.Canceled, set: atRequest(cancelRequest)},
	{name: "cancel at answer", server: true, wants: context.Canceled, set: atRequest(cancelAnswer)},
	{name: "error in hook", wants: errMadeUp, set: atHook(func(func(), *faultHunt) error { return errMadeUp })},
	{name: "cancel in hook", wants: context.Canceled, set: atHook(func(cancel func(), _ *faultHunt) error { cancel(); return nil })},
	{name: "panic in hook", wants: errPanic, set: atHook(func(func(), *faultHunt) error { panic(errPanic) })},
	{name: "exit in hook", wants: errExit, set: atHook(func(func(), *faultHunt) error { runtime.Goexit(); return nil })},
}

var (
	errPanic = errors.New("a panic")
	errExit  = errors.New("the goroutine ended")
)

// call runs f on a goroutine of its own, and returns an error when it takes too long, panics
// or ends its goroutine.
func call(f func() error) (err error) {
	done := make(chan error, 1)
	go func() {
		err := errExit
		defer func() {
			if v := recover(); v != nil {
				err = fmt.Errorf("%w: %v", errPanic, v)
			}
			done <- err
		}()
		err = f()
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		buf := make([]byte, 1<<20)
		return fmt.Errorf("%w\n%s", errHang, buf[:runtime.Stack(buf, true)])
	}
}

var errHang = errors.New("the call hangs")

// runFault runs op with f at its n-th place, and reports whether the operation got that far.
func (h *faultHunt) runFault(op *faultOp, mode faultMode, f *fault, at int, after string) (fired bool, err error) {
	ctx := context.Background()
	if err := h.reset(ctx); err != nil {
		return false, fmt.Errorf("preparing: %w", err)
	}
	h.runs++
	run, check := op.make(h.seed)
	fctx, db, ended := f.set(ctx, h, at)
	var inner error
	innerRan := false
	got := call(func() error {
		switch mode {
		case onDB:
			return run(fctx, db)
		case inTx:
			return liteorm.Transaction(fctx, db, func(tx *liteorm.Tx) error { return run(fctx, tx) })
		}
		octx := fctx
		if mode == inOwn {
			octx = ctx
		}
		return liteorm.Transaction(octx, db, func(tx *liteorm.Tx) error {
			if _, err := tx.Exec(octx, "INSERT INTO ft_trails (what) VALUES ('first')"); err != nil {
				return err
			}
			inner, innerRan = errExit, true
			inner = liteorm.Transaction(fctx, tx, func(sp *liteorm.Tx) error { return run(fctx, sp) })
			_, err := tx.Exec(octx, "INSERT INTO ft_trails (what) VALUES ('last')")
			return err
		})
	})
	fired = ended()
	if errors.Is(got, errHang) {
		return fired, got
	}
	if errors.Is(got, errShort) {
		return fired, got
	}

	// The pool is as it was.
	if err := h.usable(ctx, f.server); err != nil {
		return fired, fmt.Errorf("after the error %v: %w", got, err)
	}
	if got != nil && h.p != nil {
		if err := h.settled(ctx); err != nil {
			return fired, err
		}
	}

	want := after
	if mode == inNested || mode == inOwn {
		want = withTrails(after, "first", "last")
		if innerRan && inner != nil {
			want = withTrails(h.before, "first", "last")
		}
	}
	dumpCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	now, err := dumpFaults(dumpCtx, h.own)
	if err != nil {
		return fired, fmt.Errorf("after the error %v, reading the tables: %w", got, err)
	}
	h.fresh = now == h.before
	switch {
	case got == nil && now != want:
		return fired, fmt.Errorf("no error (nested: %v), and the tables are wrong:\n%s", inner, diffLines(want, now))
	case got == nil:
		h.done++
		if !fired {
			break
		}
	case now == h.before:
	case now == want && f.unsent && mode != onDB && !op.reads:
		return fired, fmt.Errorf("all is stored in spite of the error %v, though the server never got the statement", got)
	case now == want:
		h.unknown++
		h.stored[fmt.Sprintf("%s %s: %s", op.name, mode, f.name)]++
	case op.hooked && mode == onDB: // the hooks and the row are statements of their own
	default:
		return fired, fmt.Errorf("the error %v, and a part is stored:\n%s", got, diffLines(h.before, now))
	}
	if got != nil {
		if !fired {
			return fired, fmt.Errorf("nothing went wrong, but: %w", got)
		}
		if f.wants != nil && !errors.Is(got, f.wants) {
			return fired, fmt.Errorf("the error is %v, want one that matches %v", got, f.wants)
		}
		for _, wrong := range []error{liteorm.ErrNoRows, liteorm.ErrUnique, liteorm.ErrForeignKey, liteorm.ErrNotNull, liteorm.ErrCheck, liteorm.ErrSerialization, liteorm.ErrLockTimeout, liteorm.ErrReadOnly, liteorm.ErrPermission, liteorm.ErrAuthentication, liteorm.ErrInvalidArgument, liteorm.ErrManagedTransaction, liteorm.ErrUnsupported, liteorm.ErrDeadlock} {
			if errors.Is(got, wrong) && !errors.Is(wrong, f.wants) {
				return fired, fmt.Errorf("the error %v matches %v", got, wrong)
			}
		}
		if !errors.Is(f.wants, context.Canceled) && (errors.Is(got, context.Canceled) || errors.Is(got, context.DeadlineExceeded)) {
			return fired, fmt.Errorf("the error %v is a context's, and none has ended", got)
		}
	}
	if mode == onDB || got == nil && inner == nil {
		if op.hooked && got != nil {
			return fired, nil // the row may be there, with an error of what came after it
		}
		if got != nil && now != h.before && !op.reads {
			return fired, nil // the caller can't tell either
		}
		if err := check(ctx, h.own, mode == onDB, got); err != nil {
			return fired, fmt.Errorf("after the error %v: %w", got, err)
		}
	}
	return fired, nil
}

func withTrails(dump string, what ...string) string {
	lines := strings.Split(dump, "\n")
	for _, w := range what {
		lines = append(lines, "trail "+w)
	}
	return sortLines(lines)
}

// usable checks that the handle of the operations works at once and holds no connection.
// When the connections were cut while the pool had them, the next statement on each may be
// what finds out.
func (h *faultHunt) usable(ctx context.Context, cut bool) error {
	tries := 1
	if stats, ok := h.observed.Stats(); ok && cut {
		tries += stats.Idle
	}
	for ; ; tries-- {
		err := call(func() error {
			var n int
			return h.observed.QueryRow(ctx, "SELECT COUNT(*) FROM ft_crews").Scan(&n)
		})
		if err == nil {
			break
		}
		if tries == 1 || errors.Is(err, errHang) {
			return fmt.Errorf("the next statement fails: %w", err)
		}
		h.stale++
	}
	for range 400 {
		stats, ok := h.observed.Stats()
		if !ok || stats.InUse == 0 {
			return nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	return errors.New("a connection is still in use")
}

// settled waits until the server has no connections but those of the two pools, and no open
// transaction on them.
func (h *faultHunt) settled(ctx context.Context) error {
	ask := map[string]string{
		"postgres": "SELECT COUNT(*), COUNT(CASE WHEN state <> 'idle' AND pid <> pg_backend_pid() THEN 1 END) FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend'",
		"mysql":    "SELECT COUNT(*), COUNT(t.thread_id) FROM performance_schema.threads p LEFT JOIN performance_schema.events_transactions_current t ON t.thread_id = p.thread_id AND t.state = 'ACTIVE' AND t.autocommit = 'NO' WHERE p.processlist_db = DATABASE()",
		"mariadb":  "SELECT COUNT(*), COUNT(t.trx_id) FROM information_schema.processlist p LEFT JOIN information_schema.innodb_trx t ON p.id = t.trx_mysql_thread_id WHERE p.db = DATABASE()",
		"mssql":    "SELECT COUNT(*), COALESCE(SUM(open_transaction_count), 0) FROM sys.dm_exec_sessions WHERE database_id = DB_ID() AND is_user_process = 1",
	}
	var conns, open, pools int
	for start := time.Now(); time.Since(start) < 20*time.Second; {
		if err := h.own.QueryRow(ctx, ask[h.tg.traits.name]).Scan(&conns, &open); err != nil {
			return err
		}
		ours, _ := h.own.Stats()
		theirs, _ := h.observed.Stats()
		if pools = ours.OpenConnections + theirs.OpenConnections; conns <= pools && open == 0 {
			return nil
		}
		pause := 5 * time.Millisecond
		if open > 0 && h.tg.traits.name == "mariadb" {
			// innodb_trx is a cache for the whole server, which is filled again only when nobody
			// has read it for 100ms. The pauses differ, as other tests may read it too.
			pause = time.Duration(110+rand.IntN(200)) * time.Millisecond
		}
		time.Sleep(pause)
	}
	return fmt.Errorf("the server has %d connections and %d transactions, and the pools %d connections", conns, open, pools)
}

// TestFaults runs writes that take several statements, and reads, and lets one thing go wrong
// in each: the context ends, a statement or a hook fails, or the connection breaks, before a
// statement, while it runs and after it. All of a write is stored then, or nothing, the
// structs agree with that, and the pool has working connections only. LITEORM_RANDOM_FAULTS
// says how many cases it picks on each database, or "all" for each of them in turn, and
// LITEORM_RANDOM_FAULT picks those whose name begins with it.
func TestFaults(t *testing.T) {
	number, one := envInt("LITEORM_RANDOM_FAULTS", 40), os.Getenv("LITEORM_RANDOM_FAULT")
	all, seed := os.Getenv("LITEORM_RANDOM_FAULTS") == "all" || one != "", envInt("LITEORM_RANDOM_SEED", 1)
	modes := []faultMode{onDB, inTx, inNested, inOwn}
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			h := newFaultHunt(t, tg)
			before := runtime.NumGoroutine()
			try := func(op *faultOp, mode faultMode, f *fault, at int, after string) (fired bool) {
				kind := fmt.Sprintf("%s %s: %s", op.name, mode, f.name)
				label := fmt.Sprintf("%s %d", kind, at)
				if !strings.HasPrefix(label, one) {
					return at < 40
				}
				fired, err := h.runFault(op, mode, f, at, after)
				if err != nil {
					if h.failed[kind]++; h.failed[kind] <= 2 {
						t.Errorf("%s: %v", label, err)
					}
					h.fresh = false
					if errors.Is(err, errHang) {
						t.FailNow()
					}
				}
				return fired
			}
			if all {
				for i := range faultOps {
					op := &faultOps[i]
					after, _ := h.clean(t, op)
					for _, mode := range modes {
						for j := range faults {
							if faults[j].server && h.p == nil {
								continue
							}
							for at := 1; try(op, mode, &faults[j], at, after); at++ {
							}
						}
					}
				}
			} else {
				rnd := rand.New(rand.NewPCG(uint64(seed), 35))
				for range number {
					op, f := &faultOps[rnd.IntN(len(faultOps))], &faults[rnd.IntN(len(faults))]
					if f.server && h.p == nil {
						continue
					}
					after, steps := h.clean(t, op)
					try(op, modes[rnd.IntN(len(modes))], f, 1+rnd.IntN(steps+1), after)
				}
			}
			for _, kind := range slices.Sorted(maps.Keys(h.stored)) {
				t.Logf("stored with an error, %d times: %s", h.stored[kind], kind)
			}
			t.Logf("%d runs, %d without an error, %d stored with one, %d connections found broken; %d goroutines before, %d after", h.runs, h.done, h.unknown, h.stale, before, runtime.NumGoroutine())
		})
	}
}

// clean runs op with nothing wrong, and returns what the tables hold then, and how many
// statements it took.
func (h *faultHunt) clean(t *testing.T, op *faultOp) (after string, steps int) {
	t.Helper()
	ctx := t.Context()
	h.fresh = false
	err := h.reset(ctx)
	if err == nil {
		run, check := op.make(h.seed)
		const many = 1 << 20
		count := &statementFault{left: many}
		h.o.now.Store(count)
		err = run(ctx, h.observed)
		h.o.now.Store(nil)
		steps = many - count.left
		if err == nil {
			err = check(ctx, h.own, true, nil)
		}
	}
	if err == nil {
		h.fresh = false
		after, err = dumpFaults(ctx, h.own)
	}
	if err != nil {
		t.Fatalf("%s: %v", op.name, err)
	}
	return after, steps
}

// TestRefusedRows: when the database refuses a row in the middle of a write that takes
// several statements or batches, none of the others is stored, and the error says why.
func TestRefusedRows(t *testing.T) {
	places := func(n, at int, bad func(*Depot)) []Depot {
		ps := manyPlaces(n)
		bad(&ps[at])
		return ps
	}
	type write struct {
		name string
		n    int // rows
		run  func(ctx context.Context, db liteorm.Transactor, s *faultSeed, at int, unique bool) error
	}
	spoil := func(unique bool) func(*Depot) {
		if unique {
			return func(p *Depot) { p.Name = "place3" }
		}
		return func(p *Depot) { p.Hits = 1000 }
	}
	writes := []write{
		{"InsertMany", 4000, func(ctx context.Context, db liteorm.Transactor, _ *faultSeed, at int, unique bool) error {
			return query.NewRepo[Depot](db).InsertMany(ctx, places(4000, at, spoil(unique)))
		}},
		{"query UpsertMany", 2300, func(ctx context.Context, db liteorm.Transactor, _ *faultSeed, at int, unique bool) error {
			return query.NewRepo[Depot](db).UpsertMany(ctx, places(2300, at, spoil(unique)), query.OnConflict("id").DoUpdate("hits"))
		}},
		{"CreateMany", 7, func(ctx context.Context, db liteorm.Transactor, _ *faultSeed, at int, unique bool) error {
			vs := manyTools(7)
			if unique {
				vs[at].Name = "tool1"
			} else {
				vs[at].Hits = 1000
			}
			err := orm.NewRepo[Tool](db).CreateMany(ctx, vs, 2)
			if _, onDB := db.(*liteorm.DB); onDB && slices.ContainsFunc(vs, func(t *Tool) bool { return t.ID != 0 }) {
				return fmt.Errorf("a struct has a key after the error %v", err)
			}
			return err
		}},
		{"CreateWithRelations", 3, func(ctx context.Context, db liteorm.Transactor, s *faultSeed, at int, unique bool) error {
			c := &Crew{Name: "new", Tools: manyTools(3), Depots: s.places}
			if unique {
				c.Tools[at].Name = "tool1"
			} else {
				c.Tools[at].Hits = 1000
			}
			err := orm.NewRepo[Crew](db).CreateWithRelations(ctx, c)
			if _, onDB := db.(*liteorm.DB); onDB && (c.ID != 0 || c.Tools[0].ID != 0 || c.Tools[0].CrewID != nil) {
				return fmt.Errorf("a struct has a key after the error %v", err)
			}
			return err
		}},
	}
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			h := newFaultHunt(t, tg)
			ctx := t.Context()
			for _, w := range writes {
				for _, at := range []int{0, w.n / 2, w.n - 1} {
					for _, unique := range []bool{false, true} {
						if unique && w.name == "query UpsertMany" && tg.traits.anyConflict {
							continue // it updates the row that has the name
						}
						want := liteorm.ErrCheck
						if unique {
							want = liteorm.ErrUnique
						}
						if err := h.reset(ctx); err != nil {
							t.Fatal(err)
						}
						label := fmt.Sprintf("%s, row %d", w.name, at)
						if err := call(func() error { return w.run(ctx, h.observed, h.seed, at, unique) }); !errors.Is(err, want) {
							t.Errorf("%s: %v, want %v", label, err, want)
						}
						now, err := dumpFaults(ctx, h.own)
						if err != nil {
							t.Fatal(err)
						}
						if now != h.before {
							t.Errorf("%s: a part is stored:\n%s", label, diffLines(h.before, now))
						}
						err = call(func() error {
							return liteorm.Transaction(ctx, h.observed, func(tx *liteorm.Tx) error {
								if err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error { return w.run(ctx, sp, h.seed, at, unique) }); !errors.Is(err, want) {
									return fmt.Errorf("%w, want %v", err, want)
								}
								_, err := tx.Exec(ctx, "INSERT INTO ft_trails (what) VALUES ('last')")
								return err
							})
						})
						if err != nil {
							t.Errorf("%s, in a nested transaction: %v", label, err)
						}
						if now, err = dumpFaults(ctx, h.own); err != nil {
							t.Fatal(err)
						}
						if want := withTrails(h.before, "last"); now != want {
							t.Errorf("%s, in a nested transaction: the tables are wrong:\n%s", label, diffLines(want, now))
						}
						h.fresh = false
						if stats, ok := h.observed.Stats(); ok && stats.InUse != 0 {
							t.Errorf("%s: %d connections in use", label, stats.InUse)
						}
					}
				}
			}
		})
	}
}
