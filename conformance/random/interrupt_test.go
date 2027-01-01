package random_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
)

// faultKind is what happens to a migration at one of its statements.
type faultKind int

const (
	faultCancel    faultKind = iota // its context ends before the statement
	faultCancelIn                   // or while it runs
	faultCanceled                   // or after it
	faultStatement                  // the statement alone fails
	faultKill                       // the server ends the sessions of the database before the statement
	faultKillIn                     // or while it runs
)

func (k faultKind) String() string {
	return []string{"its context ends before", "its context ends during", "its context ends after", "fails at", "its session ends before", "its session ends during"}[k]
}

// breaker is an observer that interrupts what runs with its context.
type breaker struct {
	mu     sync.Mutex
	kind   faultKind
	left   int // statements until it strikes, 0 for never
	count  int
	struck string // the statement
	cancel context.CancelFunc
	kill   func()
	kills  sync.WaitGroup // those that haven't come to their end
}

type breakerKey struct{}

// arm returns the context of an operation to interrupt at its n-th statement.
func (f *breaker) arm(ctx context.Context, kind faultKind, n int) context.Context {
	f.kind, f.left, f.count, f.struck = kind, n, 0, ""
	ctx, f.cancel = context.WithCancel(ctx)
	return context.WithValue(ctx, breakerKey{}, true)
}

func (f *breaker) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if ctx.Value(breakerKey{}) == nil {
		return ctx
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	if f.left--; f.left != 0 {
		return ctx
	}
	f.struck = ev.SQL
	switch f.kind {
	case faultCancel:
		f.cancel()
	case faultCancelIn:
		time.AfterFunc(300*time.Microsecond, f.cancel)
	case faultStatement:
		out, cancel := context.WithCancel(ctx)
		cancel()
		return out
	case faultKill:
		f.kill()
	case faultKillIn:
		f.kills.Go(func() { time.Sleep(300 * time.Microsecond); f.kill() })
	}
	return ctx
}

func (f *breaker) AfterQuery(ctx context.Context, _ *liteorm.QueryEvent) {
	if ctx.Value(breakerKey{}) != nil && f.kind == faultCanceled {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.left == 0 && f.struck != "" {
			f.cancel()
		}
	}
}

// endOtherSessions ends the other sessions of the database, as an administrator does.
func endOtherSessions(ctx context.Context, admin *liteorm.DB, tr *traits) error {
	return admin.RunPinned(ctx, func(db *liteorm.DB) error {
		if tr.name == "postgres" {
			_, err := db.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()")
			return err
		}
		list := "SELECT id FROM information_schema.processlist WHERE db = DATABASE() AND id <> CONNECTION_ID()"
		if tr.name == "mssql" {
			list = "SELECT session_id FROM sys.dm_exec_sessions WHERE database_id = DB_ID() AND session_id <> @@SPID"
		}
		_, ids, err := texts(ctx, db, list)
		for _, id := range ids {
			_, _ = db.Exec(ctx, "KILL "+id[0]) // it may be gone
		}
		return err
	})
}

// interruption is a migration of a world from one version to another, and how it is run.
type interruption struct {
	from, to worldStep
	how      int
}

const (
	byModels        = iota // AutoMigrateAll
	byRunner               // the migration runner, with scripts of GenerateMigration, in transactions
	byRunnerNoTx           // without
	byFunction             // AutoMigrateAll in a migration in Go, in a transaction
	byFunctionNoTx         // without
	interruptedWays        // their number
)

func (in interruption) String() string {
	return fmt.Sprintf("%v\nthen %v, by %s", in.from, in.to, []string{"AutoMigrateAll", "the migration runner", "the migration runner without transactions", "a migration in Go", "a migration in Go without a transaction"}[in.how])
}

type interrupter struct {
	*worldRun
	faults *breaker
	target *target
	admin  *liteorm.DB
	migs   []migrate.Migration // of the runner
	states []catalog           // after each of them, the first before any
}

// up runs the migration on db.
func (r *interrupter) up(ctx context.Context, db *liteorm.DB, in interruption, models []people) error {
	switch in.how {
	case byRunner, byRunnerNoTx:
		_, err := migrate.New(db, migrate.WithLedgerTable("w_ledger")).Up(ctx, r.migs)
		return err
	case byFunction, byFunctionNoTx:
		step := migrate.GoMigration{Name: "models", NoTx: in.how == byFunctionNoTx, Up: func(ctx context.Context, tx liteorm.Transactor) error {
			return migrateAll(ctx, tx, in.to, models)
		}}
		_, err := migrate.NewGoMigrator(db, migrate.WithHistoryTable("w_history", "name")).Up(ctx, []migrate.GoMigration{step})
		return err
	}
	return in.to.migrate(ctx, db, models)
}

// prepare brings the database to the first version, with rows.
func (r *interrupter) prepare(ctx context.Context, in interruption) error {
	if err := wipe(ctx, r.db, r.tr); err != nil {
		return err
	}
	r.serial, r.keys = map[string]int{}, map[string][]string{}
	return r.step(ctx, in.from)
}

func (r *interrupter) look(ctx context.Context) (catalog, snapshot, error) {
	c, rows, err := r.state(ctx)
	delete(c, "w_history")
	delete(rows, "w_history")
	return c, rows, err
}

// scriptsFor collects the scripts that take the tables to the models, and the schema after each.
func (r *interrupter) scriptsFor(ctx context.Context, in interruption, models []people, before catalog) error {
	r.migs, r.states = nil, []catalog{before}
	for _, m := range models {
		if before[m.table()] == nil {
			continue
		}
		up, down, err := m.generate(ctx, r.db)
		if err != nil {
			return err
		}
		if !runs(up) {
			continue
		}
		v := uint64(len(r.migs) + 1)
		r.migs = append(r.migs, migrate.Migration{Version: v, Name: m.typ().Name(), Up: up, Down: down, UpNoTx: in.how == byRunnerNoTx, DownNoTx: in.how == byRunnerNoTx})
		if _, err := migrate.New(r.db, migrate.WithLedgerTable("w_ledger")).Up(ctx, r.migs); err != nil {
			return err
		}
		now, _, err := r.look(ctx)
		if err != nil {
			return err
		}
		r.states = append(r.states, now)
	}
	return nil
}

// noSerial tells whether a server commits each statement that changes the schema.
func (tr *traits) noSerial() bool { return tr.name == "mysql" || tr.name == "mariadb" }

// run takes the migration once without a fault and then several times with one.
func (r *interrupter) run(ctx context.Context, in interruption, tries int, g *generator) error {
	r.world = int(in.from.seed % uint64(len(worlds)))
	models := r.models(in.to)
	if err := r.prepare(ctx, in); err != nil {
		return err
	}
	for _, m := range models {
		r.keys[m.table()] = keyColumns(m.typ())
	}
	before, rows, err := r.look(ctx)
	if err != nil {
		return err
	}
	if in.how == byRunner || in.how == byRunnerNoTx {
		if err := r.scriptsFor(ctx, in, models, before); err != nil || len(r.migs) == 0 {
			r.stats["nothing to run"]++
			return nil // other tests look at it
		}
		if err := r.prepare(ctx, in); err != nil {
			return err
		}
	}
	armed := r.faults.arm(ctx, faultCancel, 0)
	if err := r.up(armed, r.db, in, models); err != nil {
		r.stats["refused without a fault"]++
		return nil
	}
	total := r.faults.count
	final, _, err := r.look(ctx)
	if err != nil {
		return err
	}
	if len(before.difference(final)) == 0 {
		r.stats["nothing to run"]++
		return nil
	}
	renamed := map[string]string{}
	for _, m := range models {
		prev := previousTable(m)
		if before[m.table()] == nil && before[prev] != nil && final[prev] == nil {
			renamed[prev] = m.table()
		}
	}
	kinds := 6
	if r.tr.name == "sqlite" {
		kinds = 4
	}
	for range tries {
		kind, at := faultKind(g.IntN(kinds)), 1+g.IntN(total)
		beside := g.chance(25)
		if beside && (in.how == byRunner || in.how == byRunnerNoTx) && (in.how == byRunnerNoTx || r.tr.noSerial()) {
			beside = false // such runners are not serialized
		}
		if in.how == byFunctionNoTx || in.how == byFunction && r.tr.noSerial() {
			beside = false // the other finds an unfinished migration, as it should
		}
		if kind >= faultKill {
			beside = false // it would end too
		}
		if err := r.prepare(ctx, in); err != nil {
			return err
		}
		for _, m := range models {
			r.keys[m.table()] = keyColumns(m.typ())
		}
		if err := r.interrupt(ctx, in, models, kind, at, beside, before, final, rows, renamed); err != nil {
			return fmt.Errorf("%v at statement %d of %d, %q, another beside it: %v: %w", kind, at, total, r.faults.struck, beside, err)
		}
	}
	return nil
}

func (r *interrupter) interrupt(ctx context.Context, in interruption, models []people, kind faultKind, at int, beside bool, before, final catalog, rows snapshot, renamed map[string]string) error {
	other, err := r.target.dial(ctx, r.target.dsn)
	if err != nil {
		return err
	}
	defer other.Close()
	armed := r.faults.arm(ctx, kind, at)
	besideErr := make(chan error, 1)
	if beside {
		go func() { besideErr <- r.up(ctx, other, in, models) }()
	}
	failed := r.up(armed, r.db, in, models)
	r.faults.cancel()
	if beside {
		select {
		case err := <-besideErr:
			if err != nil {
				return fmt.Errorf("the one beside it: %w", err)
			}
		case <-time.After(time.Minute):
			return errors.New("the one beside it still waits after a minute")
		}
	}
	if kind >= faultKill { // the pool notices only when it uses such a connection
		other.Close()
		r.faults.kills.Wait() // or it ends the next session too
		if other, err = r.target.dial(ctx, r.target.dsn); err != nil {
			return err
		}
		defer other.Close()
	}
	if err := r.quiet(ctx, other); err != nil {
		return err
	}
	mine := r.db
	r.db = other
	defer func() { r.db = mine }()

	now, still, err := r.look(ctx)
	if err != nil {
		return err
	}
	moved := map[string]string{}
	for from, to := range renamed {
		if still[from] == nil {
			moved[from] = to
		}
	}
	if err := rows.lost(still, moved, func(string, string) bool { return false }); err != nil {
		return fmt.Errorf("%w, after %v", err, failed)
	}
	transactional := !r.tr.noSerial()
	runner := migrate.New(other, migrate.WithLedgerTable("w_ledger"))
	switch {
	case failed == nil:
		if d := final.difference(now); len(d) > 0 {
			return fmt.Errorf("no error, but the schema is another:\n  %s", strings.Join(d, "\n  "))
		}
		r.stats["went on all the same"]++
	case transactional && in.how == byModels:
		// Each table is as it was, or as it will be, apart from the foreign keys that come last.
		for t := range merged(now, final) {
			was := before[t]
			for from, to := range moved {
				if to == t {
					was = before[from]
				}
			}
			if n := withoutKeys(now[t]); !maps.Equal(n, withoutKeys(was)) && !maps.Equal(n, withoutKeys(final[t])) {
				return fmt.Errorf("table %s is half changed after %w:\n  %s", t, failed, strings.Join(catalog{t: was}.difference(catalog{t: now[t]}), "\n  "))
			}
		}
	case transactional && in.how == byFunction:
		if d := before.difference(now); len(d) > 0 && !beside && len(final.difference(now)) > 0 {
			return fmt.Errorf("the migration in Go is half done after %w:\n  %s", failed, strings.Join(d, "\n  "))
		}
	}
	r.stats[fmt.Sprintf("interrupted: %v", kind)]++

	if in.how == byRunner || in.how == byRunnerNoTx {
		ver, dirty, err := runner.Version(ctx)
		if err != nil {
			return err
		}
		if dirty && in.how == byRunner && transactional {
			return fmt.Errorf("the ledger is dirty at %d after %w", ver, failed)
		}
		if !dirty {
			if d := r.states[ver].difference(now); len(d) > 0 {
				return fmt.Errorf("the ledger is at %d, but the schema isn't, after %w:\n  %s", ver, failed, strings.Join(d, "\n  "))
			}
		} else {
			r.stats["left dirty"]++
			var de *migrate.DirtyError
			if _, err := runner.Up(ctx, r.migs); !errors.As(err, &de) {
				return fmt.Errorf("a second Up with a dirty ledger: %v", err)
			}
			if ver == 0 || ver > uint64(len(r.migs)) {
				return fmt.Errorf("the ledger is dirty at %d", ver)
			}
			switch {
			case len(r.states[ver].difference(now)) == 0:
				err = runner.Force(ctx, ver)
			case len(r.states[ver-1].difference(now)) == 0:
				err = runner.Force(ctx, ver-1)
			default:
				r.stats["left half done"]++
				return r.settings(ctx, mine, kind)
			}
			if err != nil {
				return err
			}
		}
	}
	again, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if in.how == byFunctionNoTx || in.how == byFunction && !transactional {
		m := migrate.NewGoMigrator(other, migrate.WithHistoryTable("w_history", "name"))
		list, err := m.Status(ctx, nil)
		if err != nil {
			return err
		}
		for _, st := range list {
			if st.State != migrate.StateUnfinished {
				continue
			}
			r.stats["left unfinished"]++
			if r.tr.name != "sqlite" { // which waits for it, since it may be running still
				var unfinished *migrate.UnfinishedError
				if err := r.up(again, other, in, models); !errors.As(err, &unfinished) {
					return fmt.Errorf("another run with an unfinished migration: %v", err)
				}
			}
			if err := m.Forget(ctx, st.Name); err != nil {
				return err
			}
		}
	}
	err = r.up(again, other, in, models)
	if err != nil {
		return fmt.Errorf("after %v it doesn't finish: %w", failed, err)
	}
	now, still, err = r.look(ctx)
	if err != nil {
		return err
	}
	if d := final.difference(now); len(d) > 0 {
		return fmt.Errorf("after %v and another run the schema is another:\n  %s", failed, strings.Join(d, "\n  "))
	}
	if err := rows.lost(still, renamed, func(string, string) bool { return false }); err != nil {
		return fmt.Errorf("after another run: %w", err)
	}
	return r.settings(ctx, mine, kind)
}

func withoutKeys(parts map[string]string) map[string]string {
	out := maps.Clone(parts)
	maps.DeleteFunc(out, func(p, _ string) bool { return strings.HasPrefix(p, "foreign key") || strings.HasPrefix(p, "index") })
	return out
}

// quiet waits until no session runs a statement on the database: MySQL and MariaDB finish one
// whose client has gone.
func (r *interrupter) quiet(ctx context.Context, db *liteorm.DB) error {
	if !r.tr.noSerial() {
		return nil
	}
	for range 1000 {
		_, busy, err := texts(ctx, db, "SELECT COUNT(*) FROM information_schema.processlist WHERE db = DATABASE() AND command <> 'Sleep' AND id <> CONNECTION_ID()")
		if err != nil || busy[0][0] == "0" {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("a statement still runs after ten seconds")
}

// settings checks that no connection of the pool has kept a lock or a setting.
func (r *interrupter) settings(ctx context.Context, db *liteorm.DB, kind faultKind) error {
	get, want := "PRAGMA foreign_keys", "1"
	switch r.tr.name {
	case "postgres":
		get, want = "SELECT (SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())) + (SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%')", "0"
	case "mysql", "mariadb":
		get, want = "SELECT @@foreign_key_checks + @@autocommit", "2"
	case "mssql":
		get, want = "SELECT (SELECT count(*) FROM sys.dm_tran_locks WHERE resource_type = 'APPLICATION' AND resource_database_id = DB_ID()) + (SELECT count(*) FROM sys.dm_exec_sessions WHERE database_id = DB_ID() AND open_transaction_count > 0 AND status = 'sleeping')", "0"
	}
	for i := range 3 {
		var got [][]string
		var err error
		for wait := range 200 {
			_, got, err = texts(ctx, db, get)
			if err != nil && kind >= faultKill && wait < 20 {
				continue // a connection that the server ended
			}
			if err != nil || got[0][0] == want || r.tr.name == "sqlite" {
				break
			}
			time.Sleep(10 * time.Millisecond) // the server cleans up after a session by itself
		}
		if err != nil {
			return fmt.Errorf("connection %d of the pool: %w", i, err)
		}
		if got[0][0] != want {
			return fmt.Errorf("%s = %s after two seconds, want %s", get, got[0][0], want)
		}
	}
	return nil
}

// TestRandomInterruptions ends a migration of a world at one of its statements: its context
// ends, a statement fails, or the server ends the session. No row may be lost, no table of a
// database with transactional DDL be half changed, and another run has to finish the work, to
// the schema it has without a fault. The variables are those of TestRandom.
func TestRandomInterruptions(t *testing.T) {
	first, count, tries := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 3), envInt("LITEORM_RANDOM_STEPS", 3)
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	second := targets(t)
	for i, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			f := &breaker{}
			r := &interrupter{worldRun: &worldRun{tr: &tg.traits, ddl: &ddlObserver{}, stats: map[string]int{}}, faults: f, target: tg}
			var err error
			if r.db, err = tg.open(ctx, time.Now, liteorm.WithObserver(f)); err != nil {
				t.Fatal(err)
			}
			defer r.db.Close()
			if r.fresh, err = second[i].open(ctx, time.Now); err != nil {
				t.Fatal(err)
			}
			defer r.fresh.Close()
			if tg.traits.name != "sqlite" {
				if r.admin, err = tg.dial(ctx, tg.dsn); err != nil {
					t.Fatal(err)
				}
				defer r.admin.Close()
				f.kill = func() {
					if err := endOtherSessions(ctx, r.admin, r.tr); err != nil {
						t.Error(err)
					}
				}
			}
			seen := map[string]int{}
			for seed := uint64(first); seed < uint64(first+count); seed++ {
				g := newGenerator(seed)
				world := int(seed) % len(worlds)
				steps := g.worldSteps(world, 2)
				in := interruption{from: steps[0], to: steps[1], how: g.IntN(interruptedWays)}
				in.from.seed, in.from.mode, in.to.mode = uint64(world+len(worlds)*int(seed)), worldAll, worldAll
				in.from.missing = false
				if in.to.version == in.from.version {
					in.to.version = (in.to.version + 1) % len(worlds[world])
				}
				if tg.traits.name == "sqlite" {
					in.to.missing = false
				}
				if err := r.run(ctx, in, tries, g); err != nil {
					key := generatedNames.ReplaceAllString(firstLineOf(err), "#")
					if seen[key]++; seen[key] > 1 {
						continue
					}
					t.Errorf("%s: seed %d, world %d: %v\n%v", tg.traits.name, seed, world, in, err)
					if !keep {
						break
					}
				}
			}
			for _, k := range slices.Sorted(maps.Keys(r.stats)) {
				t.Logf("%6d %s", r.stats[k], k)
			}
			for k, n := range seen {
				t.Logf("%5d x %s", n, k)
			}
		})
	}
}

func firstLineOf(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}
