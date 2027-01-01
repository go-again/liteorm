// Package random_test compares LiteORM with a model of a database in memory. From a seed
// it makes a sequence of operations on a few models, runs it on a backend and checks what
// each call returns, what its struct holds afterward and every row of every table.
// TestRandomRelations does it with models that refer to each other.
package random_test

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
)

func numberType(c *column) reflect.Type {
	t := c.typ
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct {
		t = t.Field(0).Type
	}
	return t
}

// resolveOp gives o with the values that its references stand for now.
func (st *state) resolveOp(o *op) *op {
	out := *o
	cellOf := func(v val, s *schema, i int) val {
		ref, ok := v.(valueRef)
		if !ok {
			return v
		}
		if rows := st.tables[s.table].rows; len(rows) > 0 {
			return rows[ref.n%len(rows)][ref.col]
		}
		if s.cols[i].pk {
			return st.resolveVal(v, s)
		}
		return s.cols[i].zero()
	}
	s := o.schema
	cell := func(v val, i int) val { return cellOf(v, s, i) }
	out.from = st.resolveFrom(o.from, s, cellOf)
	out.rows = make([]row, len(o.rows))
	for i, r := range o.rows {
		out.rows[i] = make(row, len(r))
		for j, v := range r {
			out.rows[i][j] = cell(v, j)
		}
	}
	out.keys = make([]row, len(o.keys))
	for i, k := range o.keys {
		out.keys[i] = make(row, len(k))
		for j, v := range k {
			out.keys[i][j] = cell(v, s.keys[j])
		}
	}
	clauses := func(in []clause) []clause {
		res := make([]clause, len(in))
		for i, c := range in {
			res[i] = clause{c.kind, st.resolve(c.cond, s)}
		}
		return res
	}
	out.clauses = clauses(o.clauses)
	out.arms = make([][]clause, len(o.arms))
	for i, a := range o.arms {
		out.arms[i] = clauses(a)
	}
	out.conds = make([]*cond, len(o.conds))
	for i, c := range o.conds {
		out.conds[i] = st.resolve(c, s)
	}
	return &out
}

// ambiguous tells whether the rows of a batch upsert meet each other, which the
// documentation leaves to the backend.
func (st *state) ambiguous(o *op) bool {
	if !slices.Contains([]verb{ormUpsertBatch, queryUpsertMany, ormBatchIfAbsent, queryManyIfAbsent}, o.verb) {
		return false
	}
	t := &table{s: o.schema}
	for _, r := range o.rows {
		stored, _, _, _ := st.prepare(o, r, false)
		if len(t.conflicts(st.traits, stored, -1)) > 0 {
			return true
		}
		t.rows = append(t.rows, stored)
	}
	return false
}

// writes tells whether the conditions of o go into a statement that changes rows.
func (o *op) writes() bool {
	return slices.Contains([]verb{ormSave, ormUpdate, ormUpdateOnly, ormDelete, ormForceDelete, ormRestore, ormDeleteMatching,
		queryUpdate, queryUpdateReturning, queryDelete, queryDeleteReturning}, o.verb)
}

// queries tells whether a condition of o has a subquery on the table of s.
func (o *op) queries(s *schema) bool {
	return slices.ContainsFunc(o.clauses, func(c clause) bool { return c.cond.queries(s) })
}

func (c *cond) queries(s *schema) bool {
	return c != nil && (c.inner == s || c.icond.queries(s) || slices.ContainsFunc(c.subs, func(sub *cond) bool { return sub.queries(s) }))
}

// tooWide tells whether a condition of o compares a 32-bit column with a number beyond it.
func (o *op) tooWide() bool {
	in := func(c clause) bool { return c.cond.tooWide(o.schema) }
	if o.from != nil {
		wide := false
		o.from.conds(o.schema, func(s *schema, list []clause) {
			wide = wide || slices.ContainsFunc(list, func(c clause) bool { return c.cond.tooWide(s) })
		})
		return wide
	}
	return slices.ContainsFunc(o.clauses, in) || slices.ContainsFunc(o.conds, func(c *cond) bool { return c.tooWide(o.schema) }) ||
		slices.ContainsFunc(o.arms, func(arm []clause) bool { return slices.ContainsFunc(arm, in) })
}

func (c *cond) tooWide(s *schema) bool {
	if c == nil {
		return false
	}
	if col := &s.cols[c.col]; (col.kind == kindInt || col.kind == kindUint) && slices.Contains([]string{"int8", "int16", "int32", "uint8", "uint16"}, numberType(col).Kind().String()) &&
		slices.ContainsFunc(c.vals, func(v val) bool {
			i, signed := v.(int64)
			u, _ := v.(uint64)
			return signed && int64(int32(i)) != i || u > math.MaxInt32
		}) {
		return true
	}
	return c.icond.tooWide(c.inner) || slices.ContainsFunc(c.subs, func(sub *cond) bool { return sub.tooWide(s) })
}

// target is a database to run sequences on.
type target struct {
	traits traits
	open   func(ctx context.Context, clock func() time.Time, more ...liteorm.Option) (*liteorm.DB, error)
	again  func(ctx context.Context, more ...liteorm.Option) (*liteorm.DB, error) // the database that open made, with connections of its own
}

// failure is a difference between the database and the model in memory.
type failure struct {
	at   int
	verb verb
	err  error
	code []string // the calls up to the failure
}

// key says whether two failures are likely the same one.
func (f *failure) key() string {
	text := f.err.Error()
	if i := strings.IndexAny(text, "\n0123456789"); i > 0 {
		text = text[:i]
	}
	return string(f.verb) + ": " + text[:min(len(text), 60)]
}

type runner struct {
	target          *target
	db              *liteorm.DB
	st              *state
	code            []string
	done            int
	skips           int
	idles           bool // look for connections in use after each operation
	cancels, losses int
	twice           bool            // a MERGE has updated a row twice, which ends the transaction around a nested one too
	begun           context.Context // what the open transaction began with, if that isn't what its calls have
	verb            verb
}

// reset empties the tables, or makes them again when fresh is set.
func (r *runner) reset(ctx context.Context, fresh bool) error {
	r.st = &state{tables: map[string]*table{}, traits: &r.target.traits, now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)}
	r.code = nil
	for _, m := range modelList {
		s := m.describe()
		r.st.tables[s.table] = &table{s: s}
		name := string(r.db.Dialect().QuoteIdent(nil, s.table))
		if fresh {
			if _, err := r.db.Exec(ctx, "DROP TABLE IF EXISTS "+name); err != nil {
				return err
			}
			if err := m.migrate(ctx, r.db); err != nil {
				return err
			}
			continue
		}
		if _, err := r.db.Exec(ctx, "DELETE FROM "+name); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) step(ctx context.Context, sess liteorm.Session, o *op, indent string) (class errClass, err error) {
	r.st.now = r.st.now.Add(1001 * time.Millisecond)
	r.verb = o.verb
	if o.verb == transaction {
		return r.transaction(ctx, sess, o, indent)
	}
	o = r.st.resolveOp(o)
	options := r.st.options(o)
	if len(options) == 0 || options[0].want.skipped || r.target.traits.typedParams && o.tooWide() || r.st.ambiguous(o) || r.target.traits.noSelfQuery && o.writes() && o.queries(o.schema) {
		r.skips++
		return noError, nil
	}
	want, next := options[0].want, options[0].next
	if o.cancel > 0 && len(options) == 1 {
		return r.cancelStep(ctx, sess, o, next, want, indent)
	}
	got := models[o.schema.table].run(ctx, sess, o)
	r.done++
	r.wroteTwice(&got)
	r.code = append(r.code, indent+got.code)
	err = want.check(&got)
	if len(options) > 1 {
		err = r.settleOn(ctx, sess, options, &got)
		if err == nil && got.class == noError {
			return noError, nil
		}
	}
	if err != nil {
		if r.ended(ctx) && (isCanceled(got.err) || errors.Is(got.err, sql.ErrTxDone)) {
			return errCanceled, nil
		}
		return got.class, err
	}
	if got.class == noError {
		r.st = next
	}
	if got.class != noError && sess != liteorm.Session(r.db) && got.class != errNoRows && got.class != errRefused && got.class != errUnfiltered {
		return got.class, nil // the transaction is over, on Postgres at least
	}
	if err := r.compare(ctx, sess); err != nil {
		return got.class, err
	}
	return got.class, r.returnedStored(ctx, &want, &got)
}

// wroteTwice notes whether a MERGE has failed for updating a row twice.
func (r *runner) wroteTwice(got *outcome) {
	r.twice = got.class == errTwice && r.target.traits.features.Has(dialect.FeatMerge)
}

// options gives the outcomes that o may have, none when they can't be told.
func (st *state) options(o *op) []possible {
	if o.from != nil {
		return st.insertsFrom(o)
	}
	next := st.clone()
	return []possible{{next.expect(o), next}}
}

// settleOn finds the outcome that o has had, by what it gave and by the rows of the tables.
func (r *runner) settleOn(ctx context.Context, sess liteorm.Session, options []possible, got *outcome) error {
	var first error
	before := r.st
	for _, p := range options {
		err := p.want.check(got)
		if err == nil && got.class == noError {
			r.st = p.next
			if err = r.compare(ctx, sess); err == nil {
				err = r.returnedStored(ctx, &p.want, got)
			}
		}
		if err == nil || isReadError(err) {
			return err
		}
		r.st = before
		first = cmp.Or(first, err)
	}
	return fmt.Errorf("none of the possible outcomes: %w", first)
}

// returnedStored checks that the rows that a write returned are those of the table.
func (r *runner) returnedStored(ctx context.Context, want *expectation, got *outcome) error {
	if !want.stored || got.class != noError || r.ended(ctx) {
		return nil
	}
	table := r.st.tables[want.table]
	for _, back := range got.rows {
		if !slices.ContainsFunc(table.rows, func(r row) bool { return sameRow(r, back) }) {
			return fmt.Errorf("a returned row isn't in the table: %s", showRow(back))
		}
	}
	return nil
}

// readError is the error of a database that couldn't read a table.
type readError struct {
	table string
	err   error
}

func (e *readError) Error() string { return "reading table " + e.table + ": " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

func isReadError(err error) bool {
	_, ok := errors.AsType[*readError](err)
	return ok
}

// compare reads every table in full. It can't once the context has ended.
func (r *runner) compare(ctx context.Context, sess liteorm.Session) error {
	if r.ended(ctx) {
		return nil
	}
	ctx = uncounted(ctx)
	for _, m := range modelList {
		s := m.describe()
		got, err := m.dump(ctx, sess)
		if err != nil && r.ended(ctx) {
			return nil // it ended just now
		}
		if err != nil {
			return &readError{s.table, err}
		}
		if err := r.st.tables[s.table].reconcile(got); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) transaction(ctx context.Context, sess liteorm.Session, o *op, indent string) (errClass, error) {
	before := r.st.clone()
	r.twice = false
	parent, outer := ctx, indent
	if o.cancel > 0 {
		ctx = cancelAt(ctx, o.cancel, o.cancelAfter, o.cancelWait)
		r.code = append(r.code, indent+"func() {", indent+"\tctx := "+o.cancelCode())
		indent += "\t"
	}
	on, onCode, calls, begun := sess.(liteorm.Transactor), "db", ctx, r.begun
	if o.cancelBegin && sess == liteorm.Session(r.db) {
		// The calls and the Commit have a context that goes on, and still count.
		on, onCode, calls, r.begun = begunWith{r.db, ctx}, "begun", context.WithoutCancel(ctx), ctx
		r.code = append(r.code, indent+"begun := begunWith{db, ctx}", indent+"ctx = context.WithoutCancel(ctx)")
	}
	r.code = append(r.code, indent+"liteorm.Transaction(ctx, "+onCode+", func(db *liteorm.Tx) error {")
	var lost error
	gone := false // no statement of the transaction works anymore
	cut := false  // a statement in it was canceled
	got := liteorm.Transaction(calls, on, func(tx *liteorm.Tx) error {
		for _, sub := range o.body {
			class, err := r.step(calls, tx, sub, indent+"\t")
			if err != nil {
				lost = err
				return err
			}
			cut = cut || class == errCanceled
			if class == errCanceled && !r.ended(ctx) {
				if sub.verb != transaction {
					return errAbort
				}
				// The transaction goes on after the nested one, unless it is lost.
				switch err := r.compare(calls, tx); {
				case isReadError(err):
					if !errors.Is(err, liteorm.ErrTransactionLost) {
						lost = fmt.Errorf("the transaction is lost, but its error doesn't say so: %w", err)
						return lost
					}
					gone = true
					r.losses++
				case err != nil:
					lost = fmt.Errorf("after a nested transaction that was canceled: %w", err)
					return lost
				default:
					continue
				}
			}
			if gone || r.ended(ctx) {
				if o.fail {
					r.code = append(r.code, indent+"\treturn errors.New(\"give up\")")
					return errAbort
				}
				break
			}
			switch class {
			case noError, errNoRows, errRefused, errUnfiltered, errCallback:
			default:
				r.code[len(r.code)-1] = indent + "\tif err := show(" + strings.TrimSpace(r.code[len(r.code)-1]) + "); err != nil { return err }"
				if sub.verb == transaction {
					continue // rolled back to its savepoint
				}
				return errAbort
			}
		}
		if o.fail {
			r.code = append(r.code, indent+"\treturn errors.New(\"give up\")")
			return errAbort
		}
		r.code = append(r.code, indent+"\treturn nil")
		return nil
	})
	r.begun = begun
	r.code = append(r.code, indent+"})")
	if o.cancel > 0 {
		r.code = append(r.code, outer+"}()")
	}
	if lost != nil {
		return noError, lost
	}
	r.verb = transaction
	if gone && got == nil {
		return noError, errors.New("a transaction that is lost was committed")
	}
	if ended := gone || cut || r.ended(ctx); ended && got != nil {
		// A savepoint may find the transaction gone before it finds out why.
		if !gone && !isCanceled(got) && !errors.Is(got, errAbort) && (begun == nil || !errors.Is(got, sql.ErrTxDone)) {
			return noError, fmt.Errorf("the transaction was canceled, but failed with: %w", got)
		}
		r.cancels++
		now := r.st.now
		r.st = before
		r.st.now = now
		if sess != liteorm.Session(r.db) {
			return errCanceled, nil
		}
		return errCanceled, r.compare(parent, sess)
	}
	if got != nil && !errors.Is(got, errAbort) {
		return noError, fmt.Errorf("the transaction failed: %w", got)
	}
	class := noError
	if got != nil {
		now := r.st.now
		r.st, class = before, errCallback
		r.st.now = now
		if r.twice && sess != liteorm.Session(r.db) {
			if !errors.Is(got, liteorm.ErrTransactionLost) {
				return noError, fmt.Errorf("the transaction is lost, but its error doesn't say so: %w", got)
			}
			return errCanceled, nil
		}
	}
	return class, r.compare(parent, sess)
}

// run runs a sequence and gives the first difference.
func (r *runner) run(ctx context.Context, ops []*op, fresh bool) (*failure, error) {
	if err := r.reset(ctx, fresh); err != nil {
		return nil, err
	}
	for i, o := range ops {
		if _, err := r.step(ctx, r.db, o, "\t"); err != nil {
			return &failure{at: i, verb: r.verb, err: err, code: slices.Clone(r.code)}, nil
		}
		if r.idles {
			if err := r.idle(); err != nil {
				return &failure{at: i, verb: r.verb, err: err, code: slices.Clone(r.code)}, nil
			}
		}
	}
	return nil, nil
}

func sequence(seed uint64, n int) []*op {
	g := newGenerator(seed)
	ops := make([]*op, n)
	for i := range ops {
		// The first operations fill the tables.
		if i < 2*len(modelList) {
			s := modelList[i%len(modelList)].describe()
			ops[i] = &op{verb: ormCreateBatch, schema: s, rows: g.newRows(s, 3), limit: -1, offset: -1, batch: 1}
			continue
		}
		ops[i] = g.op(2)
	}
	return ops
}

func envInt(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return def
}

// TestRandom runs the sequences of a range of seeds on SQLite and on each server that has a
// DSN set. LITEORM_RANDOM_SEEDS says how many seeds, LITEORM_RANDOM_SEED which is the first
// and LITEORM_RANDOM_OPS how many operations each has. With LITEORM_RANDOM_KEEP the run goes
// on after a difference and lists each kind once.
//
// Each test makes a database of its own on the servers and drops it at the end. With
// LITEORM_RANDOM_DB it takes the database of that name, made anew, and leaves it there.
func TestRandom(t *testing.T) {
	first, count, size := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 50), envInt("LITEORM_RANDOM_OPS", 40)
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := &runner{target: tg}
			db, err := tg.open(ctx, func() time.Time { return r.st.now })
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			r.db = db
			r.target.traits.features = db.Dialect().Features()
			r.hunt(ctx, t, first, count, size, func(seed uint64) []*op { return sequence(seed, size) })
			if stats, ok := db.Stats(); ok && stats.InUse != 0 {
				t.Errorf("%d connections are still in use", stats.InUse)
			}
		})
	}
}

// hunter runs the programs of a range of seeds. Its O is an operation.
type hunter[O any] struct {
	run      func(ctx context.Context, ops []O, fresh bool) (*failure, error)
	generate func(seed uint64) []O
	simpler  func(o O) []O // versions of o with one thing less
	show     func(f *failure, ops []O) string
}

// hunt runs the sequences of count seeds. It reports a difference with the shortest sequence
// that has it and stops there, unless LITEORM_RANDOM_KEEP is set.
func (h *hunter[O]) hunt(ctx context.Context, t *testing.T, first, count, size int) {
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	fresh := true
	seen := map[string]int{}
	for seed := uint64(first); seed < uint64(first+count); seed++ {
		ops := h.generate(seed)
		f, err := h.run(ctx, ops, fresh)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		fresh = f != nil
		if f == nil {
			continue
		}
		seen[f.key()]++
		if seen[f.key()] > 1 {
			continue
		}
		small, sf := h.shrink(ctx, ops[:f.at+1], f)
		t.Errorf("seed %d, operation %d of %d, %d after shrinking\n%s", seed, f.at, size, len(small), h.show(sf, small))
		if !keep {
			break
		}
	}
	for k, n := range seen {
		t.Logf("%5d x %s", n, k)
	}
}

func (r *runner) hunt(ctx context.Context, t *testing.T, first, count, size int, generate func(seed uint64) []*op) {
	name := r.target.traits.name
	h := &hunter[*op]{run: r.run, generate: generate, simpler: (*op).simpler, show: func(f *failure, ops []*op) string { return f.program(name, ops) }}
	h.hunt(ctx, t, first, count, size)
	t.Logf("%s: %d seeds of %d operations, %d calls, %d skipped", name, count, size, r.done, r.skips)
}

// helpers are the functions that the printed program calls.
const helpers = `package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

var (
	_ sql.NullString
	_ time.Time
	_ = strings.Repeat
	_ = errors.New
	_ query.Predicate
)

func main() {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, ":memory:") // or the backend that failed
	must(err)
	defer db.Close()
	run(ctx, db)
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// show prints what a call returned and gives its error.
func show(results ...any) error {
	fmt.Printf("%+v\n", results)
	err, _ := results[len(results)-1].(error)
	return err
}

// group is a row of a grouped query.
type group[K any] struct {
	K     K        ` + "`db:\"k\"`" + `
	N     int64    ` + "`db:\"n\"`" + `
	Total *float64 ` + "`db:\"total\"`" + `
	Mean  *float64 ` + "`db:\"mean\"`" + `
	Least *float64 ` + "`db:\"least\"`" + `
	Most  *float64 ` + "`db:\"most\"`" + `
}

func fromJSON[T any](s string) (v T) {
	must(json.Unmarshal([]byte(s), &v))
	return v
}

`

// program writes the failing calls as a Go program.
func (f *failure) program(backend string, ops []*op) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s: %v\n\n", f.verb, backend, f.err)
	src := helpers
	if strings.Contains(strings.Join(f.code, "\n"), "cancelAt(") {
		src = strings.Replace(helpers, "sqlite.Open(ctx, \":memory:\")", "sqlite.Open(ctx, \":memory:\", liteorm.WithObserver(cancelObserver{}))", 1) + cancelHelpers
	}
	b.WriteString(src)
	done := map[reflect.Type]bool{}
	text := strings.Join(f.code, "\n")
	var migrate []string
	for _, m := range modelList {
		s := m.describe()
		if strings.Contains(text, s.typ.Name()) {
			b.WriteString(s.goSource(done))
			migrate = append(migrate, "\tmust(orm.AutoMigrate["+s.typ.Name()+"](ctx, db))")
		}
	}
	b.WriteString("func run(ctx context.Context, db *liteorm.DB) {\n" + strings.Join(migrate, "\n") + "\n")
	for _, c := range f.code {
		indent := c[:len(c)-len(strings.TrimLeft(c, "\t"))]
		c = strings.TrimLeft(c, "\t")
		switch {
		case strings.HasPrefix(c, "})"):
			c = "}))"
		case strings.HasPrefix(c, "func()"), strings.HasPrefix(c, "ctx "), strings.HasPrefix(c, "begun "), strings.HasPrefix(c, "}()"), strings.HasPrefix(c, "return"), strings.HasPrefix(c, "if"), strings.HasPrefix(c, "for"):
		case strings.HasPrefix(c, "liteorm.Transaction"):
			c = "show(" + c
		default:
			c = "show(" + c + ")"
		}
		b.WriteString(indent + c + "\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func targets(t *testing.T) []*target {
	dir := t.TempDir()
	sqliteFeatures := traits{name: "sqlite", nullIsNext: true, noRetype: true, likeFoldsCase: true, batchKeys: true}
	out := []*target{{traits: sqliteFeatures, open: func(ctx context.Context, clock func() time.Time, more ...liteorm.Option) (*liteorm.DB, error) {
		return sqlite.Open(ctx, filepath.Join(dir, "random.db"), append(more, liteorm.WithClock(clock))...)
	}, again: func(ctx context.Context, more ...liteorm.Option) (*liteorm.DB, error) {
		return sqlite.Open(ctx, filepath.Join(dir, "random.db"), more...)
	}}}
	name := os.Getenv("LITEORM_RANDOM_DB")
	own := name == ""
	if own {
		name = fmt.Sprintf("liteorm_random_%d_%d", os.Getpid(), time.Now().UnixNano())
	}
	if only := os.Getenv("LITEORM_RANDOM_BACKEND"); only != "" && only != "sqlite" {
		out = nil
	}
	server := func(tr traits, env string, drop, create string, open func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error), replace func(dsn string) string) {
		dsn := os.Getenv(env)
		if only := os.Getenv("LITEORM_RANDOM_BACKEND"); dsn == "" || only != "" && only != tr.name {
			return
		}
		out = append(out, &target{traits: tr, again: func(ctx context.Context, more ...liteorm.Option) (*liteorm.DB, error) {
			return open(ctx, replace(dsn), more...)
		}, open: func(ctx context.Context, clock func() time.Time, more ...liteorm.Option) (*liteorm.DB, error) {
			admin, err := open(ctx, dsn)
			if err != nil {
				return nil, err
			}
			defer admin.Close()
			for _, stmt := range []string{drop, create} {
				if _, err := admin.Exec(ctx, strings.ReplaceAll(stmt, "{name}", name)); err != nil {
					return nil, err
				}
			}
			if own {
				t.Cleanup(func() { // after the test has closed its connections
					admin, err := open(context.Background(), dsn)
					if err == nil {
						defer admin.Close()
						_, err = admin.Exec(context.Background(), strings.ReplaceAll(drop, "{name}", name))
					}
					if err != nil {
						t.Errorf("dropping the database %s on %s: %v", name, tr.name, err)
					}
				})
			}
			return open(ctx, replace(dsn), append(more, liteorm.WithClock(clock))...)
		}})
	}
	// The databases compare text by its bytes, as Go does.
	server(traits{name: "postgres", batchKeys: true, typedParams: true, updatesOnce: true}, "LITEORM_PG_DSN", "DROP DATABASE IF EXISTS {name} WITH (FORCE)", "CREATE DATABASE {name} TEMPLATE template0 LOCALE 'C' ENCODING 'UTF8'",
		func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return postgres.Open(ctx, dsn, opts...)
		},
		func(dsn string) string { return replacePath(dsn, name) })
	openMySQL := func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
		return mysql.Open(ctx, dsn, opts...)
	}
	server(traits{name: "mysql", anyConflict: true, losesMin: true, nullIsNext: true, noSelfQuery: true}, "LITEORM_MYSQL_DSN", "DROP DATABASE IF EXISTS {name}", "CREATE DATABASE {name} CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin", openMySQL,
		func(dsn string) string { return replacePath(dsn, name) })
	server(traits{name: "mariadb", anyConflict: true, nullIsNext: true, fullUnique: true}, "LITEORM_MARIADB_DSN", "DROP DATABASE IF EXISTS {name}", "CREATE DATABASE {name} CHARACTER SET utf8mb4 COLLATE utf8mb4_nopad_bin", openMySQL,
		func(dsn string) string { return replacePath(dsn, name) })
	server(traits{name: "mssql", batchKeys: true, padsSpace: true, utf16Like: true}, "LITEORM_MSSQL_DSN", "DROP DATABASE IF EXISTS {name}", "CREATE DATABASE {name} COLLATE Latin1_General_100_BIN2",
		func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
			return mssql.Open(ctx, dsn, opts...)
		},
		func(dsn string) string {
			if i := strings.Index(dsn, "database="); i >= 0 {
				rest := dsn[i:]
				if j := strings.IndexByte(rest, '&'); j >= 0 {
					return dsn[:i] + "database=" + name + rest[j:]
				}
				return dsn[:i] + "database=" + name
			}
			return dsn + "&database=" + name
		})
	return out
}

// replacePath puts another database name into a DSN that has it between the last slash and
// the question mark.
func replacePath(dsn, name string) string {
	base, params, ok := strings.Cut(dsn, "?")
	base = base[:strings.LastIndexByte(base, '/')+1] + name
	if ok {
		return base + "?" + params
	}
	return base
}
