package random_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models of the programs in which several sessions write the same rows.

// Account is changed under a row lock, at a serializable level, or by its version.
type Account struct {
	ID      int64 `orm:"id,pk,noauto"`
	Balance int64 `orm:"balance,notnull"`
	Hits    int64 `orm:"hits,notnull"`
	Version int64 `orm:"version,notnull"`
}

func (Account) TableName() string { return "cc_accounts" }

// Keyed has one row for each code.
type Keyed struct {
	ID   int64  `orm:"id,pk"`
	Code string `orm:"code,notnull,size:20,uniqueindex:ux_cc_keyed_code"`
	Hits int64  `orm:"hits,notnull"`
}

func (Keyed) TableName() string { return "cc_keyed" }

// Job is done once, by one worker.
type Job struct {
	ID   int64 `orm:"id,pk,noauto"`
	Done int64 `orm:"done,notnull"`
}

func (Job) TableName() string { return "cc_jobs" }

const (
	ccAccounts = 4
	ccCodes    = 5
	ccJobs     = 40
	ccStart    = 1000 // the balance of an account
)

var (
	ccBalance = query.Col[int64]("balance")
	ccHits    = query.Col[int64]("hits")
	ccID      = query.Col[int64]("id")
	ccDone    = query.Col[int64]("done")
)

// tally counts what was done to a row: at least sure, and at most maybe times more.
type tally struct{ sure, maybe atomic.Int64 }

func (c *tally) check(what string, got int64) error {
	if low, high := c.sure.Load(), c.sure.Load()+c.maybe.Load(); got < low || got > high {
		return fmt.Errorf("%s is %d, want %d to %d", what, got, low, high)
	}
	return nil
}

// crowd is what several sessions do to the same rows at once.
type crowd struct {
	db     *liteorm.DB
	seed   *faultSeed
	ends   bool // some contexts end during a call
	killed bool // the server ends sessions

	hits     [ccAccounts]tally
	versions [ccAccounts]tally
	codes    [ccCodes]tally
	made     [ccCodes]tally // CreateIfAbsent or InsertIfAbsent said that it stored the row
	deletes  tally
	restores atomic.Int64

	mu    sync.Mutex
	ids   map[string]int64 // the key that each code has
	tools [][]int64        // the sets that Replace may have stored
	sets  [][]int64        // the same for the many-to-many relation
}

// outcome files the error of a call that runs in one transaction, or is one statement.
// begun says that it got to its commit, or to its statement.
func (c *crowd) outcome(ctx context.Context, err error, begun, tx bool, counts ...*tally) error {
	// A dial that runs into the deadline may return a moment before the context has ended.
	ended := ctx.Err() != nil && errors.Is(err, ctx.Err()) || err != nil && c.ends && strings.Contains(err.Error(), "i/o timeout")
	switch {
	case err == nil:
		for _, n := range counts {
			n.sure.Add(1)
		}
		return nil
	case liteorm.IsRetryable(err): // it is undone
		return nil
	case ended && (tx || !begun), c.killed && plainError(err) && !begun: // no commit was sent
		return nil
	case c.killed && plainError(err) && tx && !errors.Is(err, liteorm.ErrUnknownResult): // the server refused it
		return nil
	case ended, c.killed && plainError(err):
		for _, n := range counts {
			n.maybe.Add(1)
		}
		return nil
	}
	return err
}

// plainError reports whether err is that of a lost connection, which has no class.
func plainError(err error) bool {
	for _, class := range []error{liteorm.ErrNoRows, liteorm.ErrUnique, liteorm.ErrForeignKey, liteorm.ErrNotNull, liteorm.ErrCheck, liteorm.ErrReadOnly, liteorm.ErrPermission, liteorm.ErrAuthentication, liteorm.ErrInvalidArgument, liteorm.ErrManagedTransaction, liteorm.ErrUnsupported, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, class) {
			return false
		}
	}
	return true
}

var ccRetry = liteorm.RetryPolicy{MaxAttempts: 60, Backoff: func(attempt int) time.Duration {
	return time.Duration(rand.IntN(min(attempt, 10)*2000)) * time.Microsecond
}}

// step is one thing that a session does.
type step struct {
	name string
	run  func(ctx context.Context, c *crowd, r *rand.Rand) error
}

// inRetry runs fn in a transaction, and reports whether fn came to its end.
func (c *crowd) inRetry(ctx context.Context, opts liteorm.TxOptions, fn func(tx *liteorm.Tx) error) (ended bool, err error) {
	err = liteorm.TransactionRetry(ctx, c.db, ccRetry, func(tx *liteorm.Tx) error {
		ended = false
		err := fn(tx)
		ended = err == nil
		return err
	}, opts)
	return ended, err
}

var errUndone = errors.New("taken back")

var steps = []step{
	{"transfer", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		from, to, amount := r.IntN(ccAccounts), r.IntN(ccAccounts-1), int64(r.IntN(50))
		if to >= from {
			to++
		}
		opts, lock := liteorm.TxOptions{}, true
		if r.IntN(3) == 0 {
			opts.IsoLevel = liteorm.IsoSerializable
			lock = r.IntN(2) == 0
		}
		nested, undo := r.IntN(3) == 0, r.IntN(5) == 0
		ended, err := c.inRetry(ctx, opts, func(tx *liteorm.Tx) error {
			change := func(sess liteorm.Session, id int, by int64) error {
				q := query.Select[Account](sess).Filter(ccID.Eq(int64(id)))
				if lock {
					q.ForUpdate()
				}
				a, err := q.First(ctx)
				if err != nil {
					return err
				}
				a.Balance += by
				return orm.NewRepo[Account](sess).UpdateOnly(ctx, &a, "balance")
			}
			if err := change(tx, from, -amount); err != nil {
				return err
			}
			if nested { // what it does is taken back, whatever becomes of the rest
				if err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
					if err := change(sp, to, 7); err != nil {
						return err
					}
					return errUndone
				}); !errors.Is(err, errUndone) {
					return err
				}
			}
			if err := change(tx, to, amount); err != nil {
				return err
			}
			if undo {
				return errUndone
			}
			return nil
		})
		if errors.Is(err, errUndone) {
			return nil
		}
		return c.outcome(ctx, err, ended, true)
	}},
	{"Inc", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		id := r.IntN(ccAccounts)
		n, err := query.Update[Account](c.db).Set(ccHits.Inc(1)).Filter(ccID.Eq(int64(id))).Exec(ctx)
		if err == nil && n != 1 {
			return fmt.Errorf("changed %d rows", n)
		}
		return c.outcome(ctx, err, true, false, &c.hits[id])
	}},
	{"read, then write under a lock", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		id := r.IntN(ccAccounts)
		ended, err := c.inRetry(ctx, liteorm.TxOptions{}, func(tx *liteorm.Tx) error {
			a, err := query.Select[Account](tx).Filter(ccID.Eq(int64(id))).ForUpdate().First(ctx)
			if err != nil {
				return err
			}
			a.Hits++
			return orm.NewRepo[Account](tx).UpdateOnly(ctx, &a, "hits")
		})
		return c.outcome(ctx, err, ended, true, &c.hits[id])
	}},
	{"optimistic update", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		id := r.IntN(ccAccounts)
		repo := orm.NewRepo[Account](c.db)
		a, err := repo.Get(ctx, int64(id))
		if err != nil {
			return c.outcome(ctx, err, false, false)
		}
		read := a.Version
		a.Version++
		err = repo.Where("version = ?", read).UpdateOnly(ctx, &a, "version")
		if errors.Is(err, liteorm.ErrNoRows) {
			return nil // another was faster
		}
		return c.outcome(ctx, err, true, false, &c.versions[id])
	}},
	{"Upsert", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		n := r.IntN(ccCodes)
		v := &Keyed{Code: fmt.Sprint("code", n), Hits: 1}
		oc := query.OnConflict("code").Set(ccHits.Inc(1))
		var err error
		if r.IntN(2) == 0 {
			err = orm.NewRepo[Keyed](c.db).Upsert(ctx, v, oc)
		} else {
			err = query.NewRepo[Keyed](c.db).Upsert(ctx, v, oc)
		}
		if err == nil {
			if err := c.keyOf(v); err != nil {
				return err
			}
		}
		return c.outcome(ctx, err, true, false, &c.codes[n])
	}},
	{"insert if absent", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		n := r.IntN(ccCodes)
		v := &Keyed{Code: fmt.Sprint("code", n)}
		var stored bool
		var err error
		if r.IntN(2) == 0 {
			stored, err = orm.NewRepo[Keyed](c.db).CreateIfAbsent(ctx, v, "code")
		} else {
			stored, err = query.NewRepo[Keyed](c.db).InsertIfAbsent(ctx, v, "code")
		}
		if err == nil && !stored {
			return nil
		}
		if err == nil {
			if err := c.keyOf(v); err != nil {
				return err
			}
		}
		return c.outcome(ctx, err, true, false, &c.made[n])
	}},
	{"many if absent", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		var vs []Keyed
		for _, n := range r.Perm(ccCodes)[:3] {
			vs = append(vs, Keyed{Code: fmt.Sprint("code", n)})
		}
		stored, err := query.NewRepo[Keyed](c.db).InsertManyIfAbsent(ctx, vs, "code")
		if err == nil && (stored < 0 || stored > 3) {
			return fmt.Errorf("stored %d rows of 3", stored)
		}
		if err = c.outcome(ctx, err, true, false); err == nil {
			// Which rows they are is not said.
			for i := range c.made {
				c.made[i].maybe.Add(1)
			}
		}
		return err
	}},
	{"take jobs", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		_, err := c.inRetry(ctx, liteorm.TxOptions{}, func(tx *liteorm.Tx) error {
			jobs, err := query.Select[Job](tx).Filter(ccDone.Eq(0)).OrderBy(query.Asc(ccID)).Limit(1 + r.IntN(3)).SkipLocked().All(ctx)
			if err != nil {
				return err
			}
			for _, j := range jobs {
				if _, err := query.Update[Job](tx).Set(ccDone.Inc(1)).Filter(ccID.Eq(j.ID)).Exec(ctx); err != nil {
					return err
				}
			}
			return nil
		})
		return c.outcome(ctx, err, true, true)
	}},
	{"Replace has-many", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		a, err := orm.AssociationOf[Crew, Tool](c.db, c.seed.crews[0], "Tools")
		if err != nil {
			return err
		}
		tools := c.seed.copies()
		r.Shuffle(len(tools), func(i, j int) { tools[i], tools[j] = tools[j], tools[i] })
		tools = tools[:1+r.IntN(3)]
		err = c.retry(ctx, func() error { return a.Replace(ctx, tools...) })
		var n tally
		if err := c.outcome(ctx, err, true, true, &n); err != nil {
			return err
		}
		c.note(&n, &c.tools, keysFrom(tools, func(t *Tool) int64 { return t.ID }))
		return nil
	}},
	{"Replace many-to-many", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		a, err := orm.AssociationOf[Crew, Depot](c.db, c.seed.crews[0], "Depots")
		if err != nil {
			return err
		}
		places := slices.Clone(c.seed.places)
		r.Shuffle(len(places), func(i, j int) { places[i], places[j] = places[j], places[i] })
		places = places[:1+r.IntN(3)]
		err = c.retry(ctx, func() error { return a.Replace(ctx, places...) })
		var n tally
		if err := c.outcome(ctx, err, true, true, &n); err != nil {
			return err
		}
		c.note(&n, &c.sets, keysFrom(places, func(p *Depot) int64 { return p.ID }))
		return nil
	}},
	{"Attach and Detach", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		p := c.seed.places[r.IntN(len(c.seed.places))]
		err := c.retry(ctx, func() error { return orm.Attach(ctx, c.db, c.seed.crews[1], "Depots", p) })
		if err := c.outcome(ctx, err, true, false); err != nil {
			return err
		}
		err = c.retry(ctx, func() error { return orm.Detach(ctx, c.db, c.seed.crews[1], "Depots", p) })
		return c.outcome(ctx, err, true, false)
	}},
	{"delete and restore", func(ctx context.Context, c *crowd, r *rand.Rand) error {
		t := *c.seed.tools[3]
		repo := orm.NewRepo[Tool](c.db)
		if r.IntN(2) == 0 {
			c.restores.Add(1) // before it runs, so that no delete comes between
			return c.outcome(ctx, c.retry(ctx, func() error { return repo.Restore(ctx, &t) }), true, false)
		}
		n, err := repo.Where("id = ?", t.ID).DeleteMatching(ctx)
		if err == nil && n == 0 {
			return nil // it is deleted
		}
		return c.outcome(ctx, err, true, false, &c.deletes)
	}},
	{"read a transfer", func(ctx context.Context, c *crowd, _ *rand.Rand) error {
		sum, err := query.Sum(ctx, query.Select[Account](c.db), ccBalance)
		if err != nil {
			return c.outcome(ctx, err, false, false)
		}
		if sum != ccAccounts*ccStart && c.snapshots() {
			return fmt.Errorf("one statement reads a sum of %d, want %d", sum, ccAccounts*ccStart)
		}
		return nil
	}},
}

// snapshots reports whether a statement reads the rows as they were at one moment. SQL
// Server reads them one by one at its default level.
func (c *crowd) snapshots() bool { return c.db.Dialect().Name() != "mssql" }

// retry repeats f while the database says that it may work the next time.
func (c *crowd) retry(ctx context.Context, f func() error) error {
	var err error
	for attempt := 1; attempt <= ccRetry.MaxAttempts; attempt++ {
		if err = f(); !liteorm.IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		time.Sleep(ccRetry.Backoff(attempt))
	}
	return err
}

// keyOf checks that each code always has the same key.
func (c *crowd) keyOf(v *Keyed) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id, ok := c.ids[v.Code]; ok && id != v.ID {
		return fmt.Errorf("%s has the key %d, and another call got %d", v.Code, v.ID, id)
	}
	c.ids[v.Code] = v.ID
	return nil
}

func keysFrom[T any](vs []T, key func(T) int64) []int64 {
	ids := make([]int64, len(vs))
	for i, v := range vs {
		ids[i] = key(v)
	}
	slices.Sort(ids)
	return ids
}

// note keeps a set of links that a Replace stored, or may have.
func (c *crowd) note(n *tally, sets *[][]int64, ids []int64) {
	if n.sure.Load()+n.maybe.Load() == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	*sets = append(*sets, ids)
}

// check compares the rows with what was done to them.
func (c *crowd) check(ctx context.Context, db *liteorm.DB) error {
	var errs []error
	accounts, err := query.Select[Account](db).All(ctx)
	if err != nil {
		return err
	}
	var sum int64
	for _, a := range accounts {
		sum += a.Balance
		errs = append(errs, c.hits[a.ID].check(fmt.Sprintf("the counter of account %d", a.ID), a.Hits), c.versions[a.ID].check(fmt.Sprintf("the version of account %d", a.ID), a.Version))
	}
	if sum != ccAccounts*ccStart {
		errs = append(errs, fmt.Errorf("the balances add up to %d, want %d", sum, ccAccounts*ccStart))
	}
	keyed, err := query.Select[Keyed](db).All(ctx)
	if err != nil {
		return err
	}
	rows := map[string]int{}
	for _, k := range keyed {
		rows[k.Code]++
		if id, ok := c.ids[k.Code]; ok && id != k.ID {
			errs = append(errs, fmt.Errorf("a call got the key %d for %s, whose row has %d", id, k.Code, k.ID))
		}
		var n int
		fmt.Sscanf(k.Code, "code%d", &n)
		errs = append(errs, c.codes[n].check("the counter of "+k.Code, k.Hits))
	}
	for n := range c.codes {
		code := fmt.Sprint("code", n)
		if sure := c.codes[n].sure.Load() + c.made[n].sure.Load(); rows[code] > 1 || rows[code] == 0 && sure > 0 {
			errs = append(errs, fmt.Errorf("%s has %d rows after %d inserts", code, rows[code], sure))
		}
		if made := c.made[n].sure.Load(); made > 1 {
			errs = append(errs, fmt.Errorf("%d calls say that they stored %s", made, code))
		}
	}
	twice, err := query.Select[Job](db).Filter(ccDone.Gt(1)).Count(ctx)
	if err != nil {
		return err
	}
	if twice > 0 {
		errs = append(errs, fmt.Errorf("%d jobs were done more than once", twice))
	}
	tools, err := orm.NewRepo[Tool](db).IncludeDeleted().Where("crew_id = ?", c.seed.crews[0].ID).Find(ctx)
	if err != nil {
		return err
	}
	places, err := query.Raw[int64](ctx, db, fmt.Sprint("SELECT place_id FROM ft_crew_places WHERE crew_id = ", c.seed.crews[0].ID))
	if err != nil {
		return err
	}
	slices.Sort(places)
	for _, links := range []struct {
		name string
		got  []int64
		sets [][]int64
	}{{"has-many", keysFrom(tools, func(t Tool) int64 { return t.ID }), c.tools}, {"many-to-many", places, c.sets}} {
		if len(links.sets) > 0 && !slices.ContainsFunc(links.sets, func(ids []int64) bool { return slices.Equal(ids, links.got) }) {
			errs = append(errs, fmt.Errorf("the %s links are %v, and no Replace gave that set: %v", links.name, links.got, links.sets))
		}
	}
	if deleted := c.deletes.sure.Load(); deleted > c.restores.Load()+1 {
		errs = append(errs, fmt.Errorf("one row was deleted %d times and restored %d times", deleted, c.restores.Load()))
	}
	return errors.Join(errs...)
}

func seedCrowd(ctx context.Context, db *liteorm.DB) (*faultSeed, error) {
	seed, err := seedFaults(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, table := range []string{"cc_accounts", "cc_keyed", "cc_jobs"} {
		if _, err := db.Exec(ctx, "DELETE FROM "+table); err != nil {
			return nil, err
		}
	}
	accounts, jobs := make([]Account, ccAccounts), make([]Job, ccJobs)
	for i := range accounts {
		accounts[i] = Account{ID: int64(i), Balance: ccStart}
	}
	for i := range jobs {
		jobs[i].ID = int64(i + 1)
	}
	return seed, errors.Join(query.NewRepo[Account](db).InsertMany(ctx, accounts), query.NewRepo[Job](db).InsertMany(ctx, jobs))
}

// endSessions ends a session of the database of db, and of no other, every few
// milliseconds until ctx ends. The session of db itself is left alone.
func endSessions(ctx context.Context, tg *target, db *liteorm.DB, r *rand.Rand) (ended int, err error) {
	list := map[string]string{
		"postgres": "SELECT pid FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend' AND pid <> pg_backend_pid()",
		"mysql":    "SELECT processlist_id FROM performance_schema.threads WHERE processlist_db = DATABASE() AND processlist_id <> CONNECTION_ID()",
		"mariadb":  "SELECT id FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID()",
		"mssql":    "SELECT session_id FROM sys.dm_exec_sessions WHERE database_id = DB_ID() AND is_user_process = 1 AND session_id <> @@SPID",
	}
	kill := map[string]string{"postgres": "SELECT pg_terminate_backend(%d)", "mysql": "KILL %d", "mariadb": "KILL %d", "mssql": "KILL %d"}
	for ctx.Err() == nil {
		time.Sleep(time.Duration(2+r.IntN(15)) * time.Millisecond)
		ids, err := query.Raw[int64](context.WithoutCancel(ctx), db, list[tg.traits.name])
		if err != nil {
			return ended, err
		}
		if len(ids) == 0 {
			continue
		}
		// It may have gone by itself.
		if _, err := db.Exec(context.WithoutCancel(ctx), fmt.Sprintf(kill[tg.traits.name], ids[r.IntN(len(ids))])); err == nil {
			ended++
		}
	}
	return ended, nil
}

// TestConcurrent lets several sessions do random things to the same rows: transfers,
// counters, upserts of one key, queue workers, Replace, deletes and restores. What can be
// counted has to add up in the end, no row may be there twice, and nothing may hang. In some
// rounds contexts end during the calls, and in others the server ends sessions.
// LITEORM_RANDOM_SEEDS says how many rounds, and LITEORM_RANDOM_OPS how many steps each
// session takes.
func TestConcurrent(t *testing.T) {
	first, rounds, ops := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 3), envInt("LITEORM_RANDOM_OPS", 25)
	const sessions = 6
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			own, err := tg.open(ctx, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = own.Close() })
			if err := errors.Join(faultSchema(ctx, own), orm.AutoMigrate[Account](ctx, own), orm.AutoMigrate[Keyed](ctx, own), orm.AutoMigrate[Job](ctx, own)); err != nil {
				t.Fatal(err)
			}
			for seed := first; seed < first+rounds; seed++ {
				rows, err := seedCrowd(ctx, own)
				if err != nil {
					t.Fatal(err)
				}
				db, err := tg.dial(ctx, tg.dsn, liteorm.WithOptionalRowLocks(true), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: sessions - 1, MaxIdle: sessions - 1}))
				if err != nil {
					t.Fatal(err)
				}
				c := &crowd{db: db, seed: rows, ends: seed%3 == 1, killed: seed%3 == 2 && tg.traits.name != "sqlite", ids: map[string]int64{}}
				c.round(t, tg, own, seed, sessions, ops)
				closed := make(chan error, 1)
				go func() { closed <- db.Close() }()
				select {
				case err := <-closed:
					if err != nil {
						t.Errorf("seed %d: Close: %v", seed, err)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("seed %d: Close hangs", seed)
				}
			}
		})
	}
}

// round runs the sessions of one seed, and checks the rows they leave.
func (c *crowd) round(t *testing.T, tg *target, own *liteorm.DB, seed, sessions, ops int) {
	ctx := t.Context()
	killing, stop := context.WithCancel(ctx)
	defer stop()
	killed := make(chan error, 1)
	if c.killed {
		// Before the sessions, so that its own connection is open.
		killer, err := tg.dial(ctx, tg.dsn, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1}))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = killer.Close() }()
		go func() {
			n, err := endSessions(killing, tg, killer, rand.New(rand.NewPCG(uint64(seed), 99)))
			t.Logf("seed %d: ended %d sessions", seed, n)
			killed <- err
		}()
	}
	var wg sync.WaitGroup
	for s := range sessions {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(seed), uint64(s)))
			for range ops {
				st := &steps[r.IntN(len(steps))]
				sctx, cancel := ctx, context.CancelFunc(func() {})
				if c.ends && r.IntN(3) == 0 {
					sctx, cancel = context.WithTimeout(ctx, time.Duration(r.IntN(8000))*time.Microsecond)
				}
				err := st.run(sctx, c, r)
				cancel()
				if err != nil {
					t.Errorf("seed %d: %s: %v", seed, st.name, err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		buf := make([]byte, 1<<20)
		t.Fatalf("seed %d: the sessions hang\n%s", seed, buf[:runtime.Stack(buf, true)])
	}
	stop()
	if c.killed {
		if err := <-killed; err != nil {
			t.Errorf("seed %d: ending sessions: %v", seed, err)
		}
		for range 10 { // it may have been one of own, which finds out now
			_, _ = own.Exec(ctx, "SELECT 1")
		}
	}
	if err := c.check(ctx, own); err != nil {
		t.Errorf("seed %d (contexts end: %v, sessions are ended: %v):\n%v", seed, c.ends, c.killed, err)
	}
	for range 400 {
		if stats, ok := c.db.Stats(); !ok || stats.InUse == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("seed %d: a connection is still in use", seed)
}
