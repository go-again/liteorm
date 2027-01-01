package random_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

// relOp is an operation of a program with relations. Its tape says what it does with the
// rows that are there when it runs.
type relOp struct {
	verb string
	tape []uint16
	body []*relOp // of a transaction
	fail bool     // it is rolled back
}

type relRunner struct {
	target     *target
	db         *liteorm.DB // the handle that the program uses
	plain      *liteorm.DB
	nullAsZero bool
	st         *state
	code       []string
	last       []string // the statements of the last operation
	on         liteorm.Session
	done       int
	kinds      map[string]int
}

func (r *relRunner) sess() liteorm.Session { return r.on }

func (r *relRunner) logf(format string, args ...any) {
	r.code = append(r.code, fmt.Sprintf(format, args...))
}

// relObserver keeps the statements of the operation for the report of a failure.
type relObserver struct{ r *relRunner }

func (relObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (o relObserver) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	if len(o.r.last) < 12 && len(ev.SQL) < 4000 {
		o.r.last = append(o.r.last, fmt.Sprintf("  %s %v %v", ev.SQL, ev.Args, ev.Err))
	}
}

func (r *relRunner) tables() []*relTable {
	out := slices.Clone(relLinks)
	for _, m := range relModels {
		out = append(out, &relTable{m.schema, m.dump})
	}
	return out
}

func (r *relRunner) reset(ctx context.Context, fresh bool) error {
	r.st = &state{tables: map[string]*table{}, traits: &r.target.traits, now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	r.code = nil
	for _, t := range r.tables() {
		r.st.tables[t.table] = &table{s: t.schema}
		do := "DELETE FROM "
		if fresh {
			do = "DROP TABLE IF EXISTS "
		}
		if _, err := r.plain.Exec(ctx, do+t.table); err != nil {
			return err
		}
	}
	if fresh {
		return orm.AutoMigrateAll(ctx, r.plain, []any{Org{}, Person{}, Desk{}, Note{}, Site{}, Grant{}, Skill{}, Ward{}, Friend{}})
	}
	return nil
}

func (r *relRunner) step(ctx context.Context, sess liteorm.Session, o *relOp) (errClass, error) {
	r.st.now = r.st.now.Add(1001 * time.Millisecond)
	r.last = nil
	t := &tape{vals: o.tape}
	before := len(r.code)
	class, err := noError, error(nil)
	r.done++
	r.kinds[o.verb]++
	switch o.verb {
	case "transaction":
		return r.transaction(ctx, sess, o)
	case "create":
		class, err = r.createStep(ctx, sess, t)
	case "change":
		class, err = r.changeStep(ctx, sess, t)
	case "assoc":
		class, err = r.assocStep(ctx, sess, t)
	case "graph":
		class, err = r.graphStep(ctx, sess, t)
	case "friends":
		class, err = r.noteFriends(ctx, sess, t)
	case "load":
		return class, r.loadStep(ctx, sess, t)
	case "find":
		return class, r.findStep(ctx, sess, t)
	case "join":
		return class, r.joinStep(ctx, sess, t)
	case "compound":
		return class, r.compoundStep(ctx, sess, t)
	case "write":
		class, err = r.writeStep(ctx, sess, t)
	}
	if err == nil && len(r.code) > before && (class == noError || class == errRefused || sess == liteorm.Session(r.db)) {
		err = r.compare(ctx, sess)
	}
	return class, err
}

// compare reads every table.
func (r *relRunner) compare(ctx context.Context, sess liteorm.Session) error {
	last := r.last
	for _, t := range r.tables() {
		got, err := t.dump(ctx, sess)
		if err != nil {
			return &readError{t.table, err}
		}
		if err := r.st.tables[t.table].reconcile(got); err != nil {
			r.last = last
			return err
		}
	}
	r.last = last
	return nil
}

func (r *relRunner) transaction(ctx context.Context, sess liteorm.Session, o *relOp) (errClass, error) {
	was := r.st.clone()
	var lost error
	r.logf("%s: begin", sessName(sess))
	err := liteorm.Transaction(ctx, sess.(liteorm.Transactor), func(tx *liteorm.Tx) error {
		for _, sub := range o.body {
			class, err := r.step(ctx, tx, sub)
			if err != nil {
				lost = err
				return err
			}
			if class != noError && class != errRefused && sub.verb != "transaction" {
				return errAbort
			}
		}
		if o.fail {
			return errAbort
		}
		return nil
	})
	if lost != nil {
		return noError, lost
	}
	if err != nil {
		now := r.st.now
		r.st = was
		r.st.now = now
		r.logf("%s: rolled back", sessName(sess))
		if !errors.Is(err, errAbort) {
			return noError, err
		}
	} else {
		r.logf("%s: committed", sessName(sess))
	}
	return noError, r.compare(ctx, sess)
}

func (r *relRunner) run(ctx context.Context, ops []*relOp, fresh bool) (*failure, error) {
	if err := r.reset(ctx, fresh); err != nil {
		return nil, err
	}
	for i, o := range ops {
		if err := r.guarded(ctx, o); err != nil {
			return &failure{at: i, verb: verb(o.verb), err: err, code: append(slices.Clone(r.code), r.last...)}, nil
		}
	}
	return nil, nil
}

// guarded runs o and turns a panic into an error.
func (r *relRunner) guarded(ctx context.Context, o *relOp) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	_, err = r.step(ctx, r.db, o)
	return err
}

// relProgram makes the operations of a seed.
func relProgram(seed uint64, size int) []*relOp {
	rnd := rand.New(rand.NewPCG(seed, 0x4e1a7))
	op := func(verb string) *relOp {
		o := &relOp{verb: verb, tape: make([]uint16, 90)}
		for i := range o.tape {
			o.tape[i] = uint16(rnd.UintN(1 << 16))
		}
		return o
	}
	verbs := []string{"create", "create", "create", "change", "change", "assoc", "assoc", "assoc", "assoc", "graph", "graph", "friends", "load", "load", "load", "find", "find", "join", "join", "join", "join", "compound", "write"}
	var any func(depth int) *relOp
	any = func(depth int) *relOp {
		if depth > 0 && rnd.IntN(12) == 0 {
			t := &relOp{verb: "transaction", fail: rnd.IntN(3) == 0}
			for range 1 + rnd.IntN(5) {
				t.body = append(t.body, any(depth-1))
			}
			return t
		}
		return op(verbs[rnd.IntN(len(verbs))])
	}
	out := make([]*relOp, size)
	for i := range out {
		if i < min(size/2, 24) { // rows first
			out[i] = op([]string{"create", "create", "create", "graph", "assoc"}[rnd.IntN(5)])
			continue
		}
		out[i] = any(2)
	}
	return out
}

func (o *relOp) simpler() []*relOp {
	var out []*relOp
	add := func(change func(c *relOp)) {
		c := *o
		change(&c)
		out = append(out, &c)
	}
	for i := range o.body {
		add(func(c *relOp) { c.body = without(o.body, i) })
		for _, b := range o.body[i].simpler() {
			add(func(c *relOp) { c.body = slices.Clone(o.body); c.body[i] = b })
		}
	}
	for n := len(o.tape) / 2; n > 0; n /= 2 {
		add(func(c *relOp) { c.tape = o.tape[:len(o.tape)-n] })
	}
	for i, v := range o.tape {
		if v != 0 {
			add(func(c *relOp) { c.tape = slices.Clone(o.tape); c.tape[i] = 0 })
		}
	}
	return out
}

// TestRandomRelations runs programs on models that refer to each other: writes with
// CreateWithRelations and associations, loads, reads with relations, and joins. It takes the
// variables of TestRandom. Every other seed reads a NULL as the zero value.
func TestRandomRelations(t *testing.T) {
	first, count, size := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 20), envInt("LITEORM_RANDOM_OPS", 60)
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := &relRunner{target: tg, kinds: map[string]int{}}
			db, err := tg.open(ctx, func() time.Time { return r.st.now }, liteorm.WithObserver(relObserver{r}))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r.plain = db
			handles := []*liteorm.DB{db, liteorm.New(db.Querier(), db.Dialect(), liteorm.WithNullAsZero(true), liteorm.WithClock(func() time.Time { return r.st.now }), liteorm.WithObserver(relObserver{r}))}
			r.target.traits.features = db.Dialect().Features()
			h := &hunter[*relOp]{run: r.run, simpler: (*relOp).simpler, generate: func(seed uint64) []*relOp {
				r.nullAsZero = seed%2 == 1
				r.db = handles[seed%2]
				return relProgram(seed, size)
			}, show: func(f *failure, _ []*relOp) string {
				return fmt.Sprintf("%s on %s: %v\n\n%s", f.verb, tg.traits.name, f.err, strings.Join(f.code, "\n"))
			}}
			h.hunt(ctx, t, first, count, size)
			t.Logf("%s: %d operations, %v", tg.traits.name, r.done, r.kinds)
			if stats, ok := db.Stats(); ok && stats.InUse != 0 {
				t.Errorf("%d connections are still in use", stats.InUse)
			}
		})
	}
}
