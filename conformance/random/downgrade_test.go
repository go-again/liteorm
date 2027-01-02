package random_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/migrate"
)

// direction is what a runner is asked to do.
type direction int

const (
	goUp       direction = iota // Up
	goBack                      // Rollback
	goDownTo                    // DownTo
	directions                  // their number
)

// move is one call of the runner.
type move struct {
	Dir    direction
	Target uint64 // of DownTo
	Own    bool   // in a transaction of the caller
}

func (m move) String() string {
	s := []string{"Up", "Rollback", fmt.Sprintf("DownTo %d", m.Target)}[m.Dir]
	if m.Own {
		s += " in a transaction"
	}
	return s
}

func (m move) run(ctx context.Context, db *liteorm.DB, migs []migrate.Migration, opts ...migrate.Option) (int, error) {
	if m.Own {
		m.Own = false
		return liteorm.TransactionValue(ctx, db, func(tx *liteorm.Tx) (int, error) { return m.on(ctx, tx, migs, opts...) })
	}
	return m.on(ctx, db, migs, opts...)
}

func (m move) on(ctx context.Context, sess liteorm.Session, migs []migrate.Migration, opts ...migrate.Option) (int, error) {
	r := migrate.New(sess, opts...)
	migs = slices.Clone(migs)
	switch m.Dir {
	case goUp:
		return r.Up(ctx, migs)
	case goBack:
		return r.Rollback(ctx, migs)
	}
	return r.DownTo(ctx, migs, m.Target)
}

// downgrader takes a world with rows up by a list of migrations, breaks off a step on the way
// down, and looks at what is left.
type downgrader struct {
	*interrupter
	ledger  string
	opts    []migrate.Option
	foreign string             // the statement that makes the ledger as another tool does, or ""
	logs    map[uint64]bool    // the migrations that write their version into x_log
	after   map[uint64]catalog // the schema at each version
	top     snapshot           // the rows at the last version
	refuse  faultObserver
}

func (r *downgrader) look(ctx context.Context) (catalog, snapshot, error) {
	c, rows, err := r.interrupter.look(ctx)
	delete(c, r.ledger)
	delete(rows, r.ledger)
	return c, rows, err
}

func (r *downgrader) newest() uint64 { return r.migs[len(r.migs)-1].Version }

// before is the version below v.
func (r *downgrader) before(v uint64) uint64 {
	i := slices.IndexFunc(r.migs, func(m migrate.Migration) bool { return m.Version == v })
	if i <= 0 {
		return 0
	}
	return r.migs[i-1].Version
}

func (r *downgrader) migration(v uint64) migrate.Migration {
	return r.migs[slices.IndexFunc(r.migs, func(m migrate.Migration) bool { return m.Version == v })]
}

// undoes tells whether a down script has a statement.
func undoes(down string) bool { return runs(strings.ReplaceAll(down, "/* nothing */", "")) }

// steps is the number of steps from one version up to another.
func (r *downgrader) steps(from, to uint64) int {
	n := 0
	for _, m := range r.migs {
		if m.Version > from && m.Version <= to {
			n++
		}
	}
	return n
}

// bottom is where DownTo ends from version v, and whether a step without a down stops it.
func (r *downgrader) bottom(v, target uint64) (uint64, bool) {
	for v > target {
		if !undoes(r.migration(v).Down) {
			return v, true
		}
		v = r.before(v)
	}
	return v, false
}

// direct tells whether a step runs outside a transaction.
func (r *downgrader) direct(m migrate.Migration) bool { return r.tr.noSerial() || m.DownNoTx }

func (r *downgrader) anyDirect() bool {
	return slices.ContainsFunc(r.migs, func(m migrate.Migration) bool { return r.direct(m) || m.UpNoTx })
}

// prepare brings the database to the first version of the world, with rows, and adds the tables
// that the migrations written by hand use.
func (r *downgrader) prepare(ctx context.Context, in interruption) error {
	if err := r.interrupter.prepare(ctx, in); err != nil {
		return err
	}
	for _, m := range r.models(in.to) {
		r.keys[m.table()] = keyColumns(m.typ())
	}
	r.keys["x_p"], r.keys["x_c"] = []string{"id"}, []string{"id"}
	for _, m := range r.migs {
		r.keys[fmt.Sprintf("x_%d", m.Version)] = []string{"id"}
	}
	stmts := []string{
		"CREATE TABLE x_log (v INTEGER NOT NULL)",
		"CREATE TABLE x_p (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20))",
		"CREATE TABLE x_c (id INTEGER NOT NULL PRIMARY KEY, p_id INTEGER NOT NULL, CONSTRAINT x_c_p FOREIGN KEY (p_id) REFERENCES x_p (id) ON DELETE CASCADE)",
		"INSERT INTO x_p (id, name) VALUES (1, 'a')", "INSERT INTO x_p (id, name) VALUES (2, 'b')",
		"INSERT INTO x_c (id, p_id) VALUES (1, 1)", "INSERT INTO x_c (id, p_id) VALUES (2, 2)",
	}
	if r.foreign != "" {
		stmts = append(stmts, r.foreign)
	}
	for _, s := range stmts {
		if _, err := r.db.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// byHand writes a migration as people do.
func (r *downgrader) byHand(g *generator, v uint64, rebuild *bool) migrate.Migration {
	m := migrate.Migration{Version: v}
	kind := g.weighted(40, 15, 30, 15)
	if kind == 2 && *rebuild {
		kind = 0
	}
	mysql := r.tr.noSerial()
	r.logs[v] = true
	up, down := fmt.Sprintf("INSERT INTO x_log (v) VALUES (%d);\n", v), fmt.Sprintf("DELETE FROM x_log WHERE v = %d;\n", v)
	switch kind {
	case 0:
		m.Name = "table"
		m.Up = fmt.Sprintf("CREATE TABLE x_%d (id INTEGER NOT NULL PRIMARY KEY, n INTEGER);\nINSERT INTO x_%d (id, n) VALUES (1, 1);\n%sINSERT INTO x_%d (id, n) VALUES (2, 2);", v, v, up, v)
		m.Down = fmt.Sprintf("DELETE FROM x_%d WHERE id = 1;\n%sDROP TABLE x_%d;", v, down, v)
	case 1:
		m.Name = "nothing to undo"
		m.Up, m.Down = up, pickOne(g, "", "\n", "-- nothing\n", "/* nothing */")
	case 2:
		*rebuild = true
		m.Name = "rebuild"
		table := func(more, cols string) string {
			return "CREATE TABLE x_p_new (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20)" + more + ");\nINSERT INTO x_p_new (" + cols + ") SELECT " + cols + " FROM x_p;\nDROP TABLE x_p;\nALTER TABLE x_p_new RENAME TO x_p;\n"
		}
		switch {
		case r.tr.name == "sqlite":
			m.Up = "PRAGMA foreign_keys=OFF;\n" + up + table(", note VARCHAR(20)", "id, name") + "PRAGMA foreign_keys=ON;"
			m.Down = "PRAGMA foreign_keys=OFF;\n" + table("", "id, name") + down + "PRAGMA foreign_keys=ON;"
			m.UpNoTx, m.DownNoTx = true, true
		case mysql:
			m.Up = "SET foreign_key_checks=0;\n" + up + table(", note VARCHAR(20)", "id, name") + "SET foreign_key_checks=1;"
			m.Down = "SET foreign_key_checks=0;\n" + table("", "id, name") + down + "SET foreign_key_checks=1;"
		default:
			m.Up = "ALTER TABLE x_p ADD note VARCHAR(20);\n" + up
			m.Down = down + "ALTER TABLE x_p DROP COLUMN note;"
		}
	case 3:
		m.Name = "rows"
		m.Up = up
		m.Down = down
		if r.tr.name == "postgres" {
			m.Name, m.UpNoTx, m.DownNoTx = "index", true, true
			m.Up = fmt.Sprintf("CREATE INDEX CONCURRENTLY x_i_%d ON x_log (v) WHERE v > %d;\n%s", v, v, up)
			m.Down = fmt.Sprintf("%sDROP INDEX CONCURRENTLY x_i_%d;", down, v)
		}
	}
	return m
}

// list makes the migrations: the scripts that take the tables to the models, and some written by
// hand among them. It leaves the database at the last one.
func (r *downgrader) list(ctx context.Context, g *generator, in interruption) error {
	r.migs, r.logs, r.after = nil, map[uint64]bool{}, map[uint64]catalog{}
	start, _, err := r.look(ctx)
	if err != nil {
		return err
	}
	r.after[0] = start
	add := func(m migrate.Migration) error {
		r.migs = append(r.migs, m)
		if _, err := migrate.New(r.db, r.opts...).Up(ctx, r.migs); err != nil {
			return err
		}
		now, _, err := r.look(ctx)
		r.after[m.Version] = now
		return err
	}
	v, rebuild := uint64(0), false
	next := func() uint64 { v += uint64(1 + g.IntN(3)); return v }
	written := 0
	for _, m := range r.models(in.to) {
		for g.chance(40) && written < 4 {
			written++
			if err := add(r.byHand(g, next(), &rebuild)); err != nil {
				return err
			}
		}
		if start[m.table()] == nil {
			continue
		}
		up, down, err := m.generate(ctx, r.db)
		if err != nil {
			return err
		}
		if !runs(up) {
			continue
		}
		mig := migrate.Migration{Version: next(), Name: m.typ().Name(), Up: up, Down: down}
		mig.UpNoTx = in.how == byRunnerNoTx
		mig.DownNoTx = g.chance(30)
		if undoes(down) && g.chance(70) {
			r.logs[v] = true
			mig.Up += fmt.Sprintf("\nINSERT INTO x_log (v) VALUES (%d);", v)
			mig.Down = fmt.Sprintf("DELETE FROM x_log WHERE v = %d;\n", v) + down
		}
		if err := add(mig); err != nil {
			return err
		}
	}
	for written < 2 {
		written++
		if err := add(r.byHand(g, next(), &rebuild)); err != nil {
			return err
		}
	}
	return nil
}

// fill brings the database to the last version again.
func (r *downgrader) fill(ctx context.Context, in interruption) error {
	if err := r.prepare(ctx, in); err != nil {
		return err
	}
	if _, err := migrate.New(r.db, r.opts...).Up(ctx, slices.Clone(r.migs)); err != nil {
		return fmt.Errorf("up: %w", err)
	}
	var err error
	_, r.top, err = r.look(ctx)
	return err
}

// keeps checks the rows of the tables and columns that each of the schemas has against those
// at the last version.
func (r *downgrader) keeps(rows snapshot, schemas ...catalog) error {
	in := func(table, part string) bool {
		return !slices.ContainsFunc(schemas, func(c catalog) bool {
			if part == "" {
				return c[table] == nil
			}
			_, ok := c[table][part]
			return !ok
		})
	}
	want := snapshot{}
	for t, had := range r.top {
		if t != "x_log" && in(t, "") {
			want[t] = had
		}
	}
	return want.lost(rows, nil, func(table, col string) bool { return !in(table, "column "+col) })
}

// log checks that x_log has the versions up to v, which each step writes with the rest.
func (r *downgrader) log(rows snapshot, v uint64) error {
	var got, want []string
	for _, row := range rows["x_log"] {
		got = append(got, row["v"])
	}
	for l := range r.logs {
		if l <= v {
			want = append(want, strconv.FormatUint(l, 10))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("the log of the steps has %q, want %q", got, want)
	}
	return nil
}

// agrees checks that the database is what it should be at version v. again says that a step
// may have gone up once more, so that the columns it adds have lost their values.
func (r *downgrader) agrees(v uint64, now catalog, rows snapshot, again bool) error {
	if d := r.after[v].difference(now); len(d) > 0 {
		return fmt.Errorf("the schema isn't that of version %d:\n  %s", v, strings.Join(d, "\n  "))
	}
	if err := r.log(rows, v); err != nil {
		return fmt.Errorf("at version %d: %w", v, err)
	}
	schemas := []catalog{r.after[v]}
	if again {
		schemas = slices.Collect(maps.Values(r.after))
	}
	if err := r.keeps(rows, schemas...); err != nil {
		return fmt.Errorf("at version %d: %w", v, err)
	}
	return nil
}

var stepInError = regexp.MustCompile(`migration (\d+) "[^"]*" \((up|down)\)`)

// byHandAgain finishes the down step of version v as a person does: with those of its
// statements that still work.
func (r *downgrader) byHandAgain(ctx context.Context, db *liteorm.DB, v uint64) error {
	return db.RunPinned(ctx, func(conn *liteorm.DB) error {
		for s := range strings.SplitSeq(r.migration(v).Down, ";\n") {
			if runs(s) {
				_, _ = conn.Exec(ctx, s)
			}
		}
		return nil
	})
}

// settle waits until no session runs a statement on the database: some servers finish one whose
// client has gone.
func (r *downgrader) settle(ctx context.Context, db *liteorm.DB) error {
	q := ""
	switch r.tr.name {
	case "sqlite":
		return nil
	case "postgres":
		q = "SELECT COUNT(*) FROM pg_stat_activity WHERE datname = current_database() AND state <> 'idle' AND pid <> pg_backend_pid()"
	case "mssql":
		q = "SELECT COUNT(*) FROM sys.dm_exec_sessions WHERE database_id = DB_ID() AND (status = 'running' OR open_transaction_count > 0) AND session_id <> @@SPID"
	default:
		return r.quiet(ctx, db)
	}
	for range 1000 {
		_, busy, err := texts(ctx, db, q)
		if err != nil || busy[0][0] == "0" {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	what := "SELECT pid, state, wait_event, query FROM pg_stat_activity WHERE datname = current_database()"
	if r.tr.name == "mssql" {
		what = "SELECT s.session_id, s.status, s.open_transaction_count, s.last_request_start_time, s.last_request_end_time, t.text FROM sys.dm_exec_sessions s LEFT JOIN sys.dm_exec_connections c ON c.session_id = s.session_id OUTER APPLY sys.dm_exec_sql_text(c.most_recent_sql_handle) t WHERE s.database_id = DB_ID()"
	}
	_, all, err := texts(ctx, db, what)
	return fmt.Errorf("a session is still busy after ten seconds: %q, %w", all, err)
}

// left checks what a move that broke off with failed has left, goes on as the documentation
// says, down to target and up again, and checks that too. n is what the move returned, or -1.
// beside says that another runner was at work. db is a handle of its own.
func (r *downgrader) left(ctx context.Context, db *liteorm.DB, start uint64, mv move, target uint64, n int, failed error, beside bool) error {
	mine := r.db
	r.db = db
	defer func() { r.db = mine }()
	if err := r.settle(ctx, db); err != nil {
		return err
	}
	now, rows, err := r.look(ctx)
	if err != nil {
		return err
	}
	runner := migrate.New(db, r.opts...)
	ver, dirty, err := runner.Version(ctx)
	if err != nil {
		return err
	}
	where := fmt.Sprintf("after %v the ledger is at %d, dirty %v", failed, ver, dirty)
	if dirty && !r.anyDirect() {
		return fmt.Errorf("%s, though every step has a transaction", where)
	}
	lacking := false // going on, the runner meets a version that it can't undo
	// DownTo records a target below the first migration when it has undone that one. No
	// migration is left then, as at 0.
	if ver != 0 && ver < r.migs[0].Version && !dirty {
		if !beside && (mv.Dir != goDownTo || ver != target) {
			return fmt.Errorf("%s, and not what it was asked for", where)
		}
		r.stats["at a target below the list"]++
		lacking = ver > target
		ver = 0
	}
	if ver != 0 && r.after[ver] == nil {
		return fmt.Errorf("%s, which is no version", where)
	}
	if failed != nil && !beside {
		if m := stepInError.FindStringSubmatch(failed.Error()); m != nil {
			step, _ := strconv.ParseUint(m[1], 10, 64)
			if (m[2] == "up") != (mv.Dir == goUp) {
				return fmt.Errorf("%s: the error names the wrong direction", where)
			}
			reached := step // the ledger when the step is not done
			done := r.before(step)
			if m[2] == "up" {
				reached, done = done, step
			}
			// The end of a transaction, or the last write of the ledger outside one, may have been
			// reached without an answer. A transaction of the caller took earlier steps back with
			// it, on a database that commits at each change of the schema back to the last of them.
			if mv.Own {
				reached = ver
				if dirty && r.tr.noSerial() {
					step = ver
				}
			}
			if dirty && ver != step || !dirty && ver != reached && (ver != done || !r.unanswered(failed, step)) {
				return fmt.Errorf("%s: the error names the wrong step", where)
			}
		}
	}
	if mv.Own && failed != nil {
		n = -1 // what it did is rolled back with the transaction
		if !r.tr.noSerial() && ver != start && !errors.Is(failed, liteorm.ErrUnknownResult) {
			return fmt.Errorf("%s: the transaction began at %d and was rolled back", where, start)
		}
	}
	if n >= 0 && !beside {
		made := r.steps(min(start, ver), max(start, ver))
		if dirty && mv.Dir == goUp {
			made--
		}
		last := ver // the step that was made last
		if mv.Dir != goUp {
			for _, m := range slices.Backward(r.migs) {
				if m.Version > ver {
					last = m.Version
				}
			}
		}
		if n != made && (n != made-1 || !r.unanswered(failed, last)) {
			return fmt.Errorf("%s: it returned %d steps, and made %d", where, n, made)
		}
	}
	if !dirty {
		if err := r.agrees(ver, now, rows, beside); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
	} else {
		r.stats["left dirty"]++
		for _, m := range []move{{Dir: goUp}, {Dir: goBack}, {Dir: goDownTo}, {Dir: goDownTo, Target: ver}, {Dir: goDownTo, Target: r.newest()}} {
			n, err := m.run(ctx, db, r.migs, r.opts...)
			if de, ok := errors.AsType[*migrate.DirtyError](err); !ok || de.Version != ver || n != 0 {
				return fmt.Errorf("%s: then %v gives %d, %w", where, m, n, err)
			}
		}
		prev := r.before(ver)
		if !beside {
			schemas := []catalog{r.after[ver], r.after[prev]}
			if strings.Contains(r.migration(ver).Name, "rebuild") {
				for i := range schemas {
					schemas[i] = schemas[i].clone()
					delete(schemas[i], "x_p")
				}
			}
			if err := r.keepsCount(rows, r.after[ver], r.after[prev], now); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			if err := r.keeps(rows, schemas...); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		}
		whole := func(v uint64) bool { return r.agrees(v, now, rows, beside) == nil }
		to := ver
		switch {
		case whole(ver):
			r.stats["dirty, and nothing done"]++
		case whole(prev):
			to = prev
			r.stats["dirty, and all done"]++
		case mv.Dir == goUp || beside:
			r.stats["left half done"]++
			return nil
		default:
			r.stats["finished by hand"]++
			if err := r.byHandAgain(ctx, db, ver); err != nil {
				return err
			}
			if now, rows, err = r.look(ctx); err != nil {
				return err
			}
			if err := r.agrees(prev, now, rows, beside); err != nil {
				return fmt.Errorf("%s: finished by hand: %w", where, err)
			}
			to = prev
		}
		if err := runner.Force(ctx, to); err != nil {
			return err
		}
		ver = to
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	end, stopped := r.bottom(ver, target)
	n, err = runner.DownTo(ctx, slices.Clone(r.migs), target)
	if lacking {
		if n != 0 || err == nil || !strings.Contains(err.Error(), "no migration found") {
			return fmt.Errorf("%s: going on, DownTo %d gives %d, %w", where, target, n, err)
		}
		err = nil
	}
	if stopped != (err != nil && strings.Contains(err.Error(), "irreversible")) || !stopped && err != nil || n != r.steps(end, ver) {
		return fmt.Errorf("%s: going on, DownTo %d gives %d, %w, want %d steps, stopped %v", where, target, n, err, r.steps(end, ver), stopped)
	}
	if ver != 0 {
		want := end
		if end == 0 {
			want = target
		}
		if v, dirty, err := runner.Version(ctx); err != nil || v != want || dirty {
			return fmt.Errorf("%s: going on, DownTo %d left the ledger at %d, %v, %w", where, target, v, dirty, err)
		}
	}
	if now, rows, err = r.look(ctx); err != nil {
		return err
	}
	if err := r.agrees(end, now, rows, beside || mv.Dir == goUp); err != nil {
		return fmt.Errorf("%s: after going on: %w", where, err)
	}
	if n, err := runner.Up(ctx, slices.Clone(r.migs)); err != nil || n != r.steps(end, r.newest()) {
		return fmt.Errorf("%s: then up again gives %d, %w", where, n, err)
	}
	if now, rows, err = r.look(ctx); err != nil {
		return err
	}
	if v, dirty, err := runner.Version(ctx); err != nil || v != r.newest() || dirty {
		return fmt.Errorf("%s: up again left the ledger at %d, %v, %w", where, v, dirty, err)
	}
	if err := r.agrees(r.newest(), now, rows, true); err != nil {
		return fmt.Errorf("%s: after going on and up again: %w", where, err)
	}
	return nil
}

// unanswered tells whether the step that failed may have been done, all the same.
func (r *downgrader) unanswered(failed error, step uint64) bool {
	return errors.Is(failed, liteorm.ErrUnknownResult) || r.direct(r.migration(step)) && (r.faults.kind == faultCancelIn || r.faults.kind == faultKillIn || r.faults.kind == faultCanceled)
}

// keepsCount checks that no table that stays has lost a row while a step is half done.
func (r *downgrader) keepsCount(rows snapshot, a, b, now catalog) error {
	for t, had := range r.top {
		if t != "x_log" && a[t] != nil && b[t] != nil && now[t] != nil && len(rows[t]) != len(had) {
			return fmt.Errorf("table %s has %d rows, had %d", t, len(rows[t]), len(had))
		}
	}
	return nil
}

// pick chooses a move, and where it should end, from the version start.
func (r *downgrader) pick(g *generator, start uint64) (move, uint64) {
	if g.chance(35) {
		return move{Dir: goBack}, r.before(start)
	}
	target := uint64(g.IntN(int(start) + 1))
	if g.chance(30) {
		target = 0
	}
	return move{Dir: goDownTo, Target: target}, target
}

// mayMeet tells whether err is one that a runner can return because another was at work.
func (r *downgrader) mayMeet(err error) bool {
	if err == nil {
		return true
	}
	// The other one may have ended at a target below the list that is above the one of this runner.
	if _, lacks, ok := strings.Cut(err.Error(), "no migration found for current version "); ok {
		v, err := strconv.ParseUint(lacks, 10, 64)
		return err == nil && v < r.migs[0].Version
	}
	_, dirty := errors.AsType[*migrate.DirtyError](err)
	return dirty && r.anyDirect() || strings.Contains(err.Error(), "irreversible") || strings.Contains(err.Error(), "ledger moved from version")
}

func (r *downgrader) String() string {
	var b strings.Builder
	for _, m := range r.migs {
		fmt.Fprintf(&b, "migration %d %s, DownNoTx %v\n-- up\n%s\n-- down\n%s\n", m.Version, m.Name, m.DownNoTx, m.Up, m.Down)
	}
	return b.String()
}

// setup makes the list and takes it down once without a fault. It returns how many statements
// that took, or 0 when there is nothing to run.
func (r *downgrader) setup(ctx context.Context, in interruption, g *generator) (int, error) {
	r.world = int(in.from.seed % uint64(len(worlds)))
	r.ledger = pickOne(g, "w_ledger", "Ledger of x")
	quoted := string(r.db.Dialect().QuoteIdent(nil, r.ledger))
	r.foreign = ""
	if g.chance(30) { // as golang-migrate makes it
		boolean := map[string]string{"mssql": "BIT", "sqlite": "bool"}[r.tr.name]
		r.foreign = "CREATE TABLE " + quoted + " (version BIGINT NOT NULL PRIMARY KEY, dirty " + cmp.Or(boolean, "BOOLEAN") + " NOT NULL)"
	}
	r.opts = []migrate.Option{migrate.WithLedgerTable(r.ledger)}
	if g.chance(50) {
		r.opts = append(r.opts, migrate.WithNewerVersionAllowed())
	}
	if g.chance(50) {
		r.opts = append(r.opts, migrate.WithRetryPolicy(liteorm.RetryPolicy{MaxAttempts: 10, Backoff: func(int) time.Duration { return time.Millisecond }}))
	}
	if err := r.prepare(ctx, in); err != nil {
		return 0, err
	}
	if err := r.list(ctx, g, in); err != nil {
		r.stats["refused without a fault: "+withoutNames(err)]++
		return 0, nil // other tests look at it
	}
	if err := r.fill(ctx, in); err != nil {
		return 0, err
	}
	lowest, _ := r.bottom(r.newest(), 0)
	all := r.steps(lowest, r.newest())
	armed := r.faults.arm(ctx, faultCancel, 0)
	if n, err := (move{Dir: goDownTo}).run(armed, r.db, r.migs, r.opts...); n != all || (lowest == 0) != (err == nil) {
		return 0, fmt.Errorf("without a fault DownTo 0 gives %d, %w", n, err)
	}
	total := r.faults.count
	now, rows, err := r.look(ctx)
	if err != nil {
		return 0, err
	}
	if err := r.agrees(lowest, now, rows, false); err != nil {
		return 0, fmt.Errorf("without a fault: %w", err)
	}
	return total, nil
}

// run makes the list and breaks off several moves.
func (r *downgrader) run(ctx context.Context, in interruption, tries int, g *generator) error {
	total, err := r.setup(ctx, in, g)
	if total == 0 {
		return err
	}
	lowest, _ := r.bottom(r.newest(), 0)
	all := r.steps(lowest, r.newest())
	kinds := 6
	if r.tr.name == "sqlite" {
		kinds = 4
	}
	for range tries {
		if err := r.fill(ctx, in); err != nil {
			return err
		}
		start := r.newest()
		mv, target := r.pick(g, start)
		end, _ := r.bottom(start, target)
		at := 1 + g.IntN(max(5, total*(1+r.steps(end, start))/(1+all)))
		mv.Own = g.chance(25) && !slices.ContainsFunc(r.migs, func(m migrate.Migration) bool { return m.DownNoTx })
		kind, beside := faultKind(g.IntN(kinds)), !mv.Own && g.chance(30)
		other := move{}
		if beside {
			kind = faultKind(g.IntN(4))
			if g.chance(30) {
				at = 0 // neither is broken off
			}
			if other, _ = r.pick(g, start); g.chance(40) {
				other = move{Dir: goUp}
			}
		}
		if !mv.Own && !beside && !r.anyDirect() && g.chance(25) {
			if err := r.again(ctx, start, mv, target, at); err != nil {
				return fmt.Errorf("%v from %d, with a deadlock at statement %d: %w", mv, start, at, err)
			}
			continue
		}
		if err := r.try(ctx, start, mv, target, kind, at, beside, other); err != nil {
			what := fmt.Sprintf("%v from %d, %v statement %d of %d, %q", mv, start, kind, at, r.faults.count, r.faults.struck)
			if beside {
				what += fmt.Sprintf(", with %v beside it", other)
			}
			return fmt.Errorf("%s: %w", what, err)
		}
	}
	return nil
}

// again makes a move during which the server picks one transaction to break a deadlock. The
// runner takes that step again.
func (r *downgrader) again(ctx context.Context, start uint64, mv move, target uint64, at int) error {
	f := &statementFault{left: at, locks: true, refuse: fmt.Errorf("%w: made up", liteorm.ErrDeadlock)}
	r.refuse.now.Store(f)
	n, failed := mv.run(ctx, liteorm.New(refusing{r.db.Querier(), &r.refuse}, r.db.Dialect(), liteorm.WithObserver(&r.refuse)), r.migs, r.opts...)
	r.refuse.now.Store(nil)
	if f.fired {
		r.stats["taken again after a deadlock"]++
	}
	if failed != nil && (!errors.Is(failed, liteorm.ErrDeadlock) || stepInError.MatchString(failed.Error())) && !strings.Contains(failed.Error(), "irreversible") {
		return fmt.Errorf("a step isn't taken again: %w", failed) // the reads before the steps are not
	}
	second, err := r.target.dial(ctx, r.target.dsn)
	if err != nil {
		return err
	}
	defer second.Close()
	return r.left(ctx, second, start, mv, target, n, failed, false)
}

func (r *downgrader) try(ctx context.Context, start uint64, mv move, target uint64, kind faultKind, at int, beside bool, other move) error {
	second, err := r.target.dial(ctx, r.target.dsn)
	if err != nil {
		return err
	}
	defer func() { second.Close() }()
	done := make(chan error, 1)
	if beside {
		go func() {
			_, err := other.run(ctx, second, r.migs, r.opts...)
			done <- err
		}()
	}
	armed := r.faults.arm(ctx, kind, at)
	n, failed := mv.run(armed, r.db, r.migs, r.opts...)
	struck := r.faults.struck != ""
	r.faults.cancel()
	if beside {
		select {
		case err := <-done:
			if !r.mayMeet(err) {
				return fmt.Errorf("the one beside it: %w", err)
			}
			if err != nil {
				r.stats["beside: "+withoutNames(err)]++
			}
		case <-time.After(time.Minute):
			return errors.New("the one beside it still waits after a minute")
		}
		if !struck && !r.mayMeet(failed) {
			return fmt.Errorf("without a fault, but with %v beside it: %w", other, failed)
		}
	}
	if kind >= faultKill { // the pool notices only when it uses such a connection
		second.Close()
		r.faults.kills.Wait()
		if second, err = r.target.dial(ctx, r.target.dsn); err != nil {
			return err
		}
	}
	if struck {
		r.stats[fmt.Sprintf("interrupted: %v", kind)]++
	}
	if failed == nil {
		r.stats["went on all the same"]++
	}
	if err := r.left(ctx, second, start, mv, target, n, failed, beside); err != nil {
		return err
	}
	if mv.Own && r.tr.noSerial() && failed != nil {
		// The connection of the caller's transaction keeps what a script has set before it failed,
		// as the guide says.
		if err := onConns(ctx, r.db, 4, "SET foreign_key_checks=1"); err != nil && kind < faultKill {
			return err
		}
	}
	return r.settings(ctx, r.db, kind)
}

// onConns runs stmt on n connections of the pool at a time.
func onConns(ctx context.Context, db *liteorm.DB, n int, stmt string) error {
	if n == 0 {
		return nil
	}
	return db.RunPinned(ctx, func(conn *liteorm.DB) error {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return err
		}
		return onConns(ctx, db, n-1, stmt)
	})
}

// TestRandomDowngrades breaks off the migration runner on its way down at a random statement,
// alone or with another runner beside it: its context ends, the statement fails, or the server
// ends the session. The ledger then has to say what the schema and the rows are, or be dirty.
// Where DDL is transactional nothing is half done, a table that the step doesn't touch keeps
// its rows, and going on as the documentation says has to end where a run without a fault
// does. The variables are those of TestRandom.
func TestRandomDowngrades(t *testing.T) {
	eachDowngrade(t, 2, 4, func(ctx context.Context, r *downgrader, in interruption, tries int, g *generator) error {
		return r.run(ctx, in, tries, g)
	})
}

func eachDowngrade(t *testing.T, seeds, steps int, run func(ctx context.Context, r *downgrader, in interruption, tries int, g *generator) error) {
	first, count, tries := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", seeds), envInt("LITEORM_RANDOM_STEPS", steps)
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	second := targets(t)
	for i, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			f := &breaker{}
			r := &downgrader{interrupter: &interrupter{worldRun: &worldRun{tr: &tg.traits, ddl: &ddlObserver{}, stats: map[string]int{}}, faults: f, target: tg}}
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
				in := interruption{from: steps[0], to: steps[1], how: pickOne(g, byRunner, byRunnerNoTx)}
				in.from.seed, in.from.mode = uint64(world+len(worlds)*int(seed)), worldAll
				in.from.missing = false
				if in.to.version == in.from.version {
					in.to.version = (in.to.version + 1) % len(worlds[world])
				}
				if err := run(ctx, r, in, tries, g); err != nil {
					key := generatedNames.ReplaceAllString(firstLineOf(err), "#")
					if seen[key]++; seen[key] > 1 {
						continue
					}
					t.Errorf("%s: seed %d, world %d: %v\n%v\n%v", tg.traits.name, seed, world, in, err, r)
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
