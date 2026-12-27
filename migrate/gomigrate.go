package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// GoMigration is a migration written as a Go function and known by its name. A
// [GoMigrator] runs it once for each database and keeps its name in a history
// table (see "Go migrations" in the package documentation).
type GoMigration struct {
	// Name identifies the migration in the history, so it must not change once a
	// database has run it. A list holds each name once; a name isn't empty, and has at
	// most 243 characters.
	Name string
	// Up does the work. It is given the transaction it runs in, a *liteorm.BoundTx, or
	// a *liteorm.DB bound to one connection where it runs in none: with NoTx, and
	// always on MySQL and MariaDB. Run every statement on db, since the rest of the
	// pool is outside the transaction. Up may be called again after a rollback, so what
	// it does outside the database must bear that.
	Up func(ctx context.Context, db liteorm.Transactor) error
	// NoTx runs Up outside a transaction, for what can't run in one, such as CREATE
	// INDEX CONCURRENTLY on Postgres or PRAGMA foreign_keys on SQLite.
	// The connection goes back to the pool afterwards, so Up has to undo what it sets for
	// the connection. When Up fails, the connection is closed instead.
	// A remote SQLite session has no connection of the server to itself, so there Up can't
	// turn PRAGMA foreign_keys off, or begin a transaction, with a statement of its own: that
	// returns liteorm.ErrUnsupported. Nothing can tell before Up runs, so the migration is
	// unfinished then. Send such statements and those that need them as one text.
	NoTx bool
}

// GoState is where a Go migration stands in the history of a database.
type GoState uint8

const (
	// StatePending is a migration of the list that hasn't run.
	StatePending GoState = iota
	// StateApplied is one that has run, or was recorded with [GoMigrator.Record].
	StateApplied
	// StateUnfinished is one that was started outside a transaction and didn't come to
	// its end, or is running now (see [UnfinishedError]).
	StateUnfinished
	// StateUnknown is a name in the history that the list doesn't hold.
	StateUnknown
)

// String returns the state in one word.
func (s GoState) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateApplied:
		return "applied"
	case StateUnfinished:
		return "unfinished"
	case StateUnknown:
		return "unknown"
	}
	return fmt.Sprintf("GoState(%d)", uint8(s))
}

// GoStatus is the name of a Go migration and where it stands.
type GoStatus struct {
	Name  string
	State GoState
}

// UnfinishedError is returned when the history says that a Go migration was started
// outside a transaction and never came to its end: Up returned an error, or the process
// died. Some of its work may be in the database. Look at what is there, then call
// [GoMigrator.Record] when the work is complete, or [GoMigrator.Forget] to have it run
// again.
type UnfinishedError struct{ Name string }

// Error names the migration and the way out.
func (e *UnfinishedError) Error() string {
	return fmt.Sprintf("migrate: Go migration %q was started and did not finish; see what it left in the database, then call Record if its work is complete, or Forget to run it again", e.Name)
}

// GoMigrator runs Go migrations on a database and keeps the history of their names.
type GoMigrator struct {
	db            *liteorm.DB
	table, column string
	initial       *GoMigration
	allowUnknown  bool
}

// GoOption configures a [GoMigrator].
type GoOption func(*GoMigrator)

const (
	defaultHistoryTable  = "go_migrations"
	defaultHistoryColumn = "name"

	// unfinishedMark precedes the name of a migration in the history while it runs
	// outside a transaction, and after it if it didn't come to its end.
	unfinishedMark = "unfinished: "
	// maxHistoryName is the length of the history's column in characters.
	maxHistoryName = 255
)

// WithHistoryTable sets the table that keeps the history, and its column of names. The
// default is "go_migrations" and "name". A table that exists is used as it is, so
// WithHistoryTable("migrations", "id") takes over the history gormigrate kept under its
// default options. Any other column of the table must have a default or accept NULL.
func WithHistoryTable(table, column string) GoOption {
	return func(m *GoMigrator) { m.table, m.column = table, column }
}

// WithInitialSchema gives a database that has no tables yet its schema in one go: initial
// runs, and then the history gets its name and those of the whole list, which don't run.
// A database with tables but without a history is taken to be older than the first
// migration, so there initial doesn't run and every migration does.
//
// gormigrate's InitSchema keeps the name "SCHEMA_INIT", and also runs on a database
// that has tables.
func WithInitialSchema(initial GoMigration) GoOption {
	return func(m *GoMigrator) { m.initial = &initial }
}

// WithUnknownNamesAllowed makes [GoMigrator.Up] go on when the history holds names that
// the list doesn't: of migrations that were taken off the list once every database had run
// them, or that a newer version of the program ran. Without it they are an error.
func WithUnknownNamesAllowed() GoOption { return func(m *GoMigrator) { m.allowUnknown = true } }

// NewGoMigrator returns a GoMigrator for db.
func NewGoMigrator(db *liteorm.DB, opts ...GoOption) *GoMigrator {
	m := &GoMigrator{db: db, table: defaultHistoryTable, column: defaultHistoryColumn}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Up runs the migrations of migs that the history doesn't hold, in the order of the list,
// and returns the names of those this call ran. A migration that was added in the middle
// of the list runs too. It stops at the first that fails, and those before it stay.
//
// Nothing runs when the list is wrong, when the history has a name the list lacks (see
// [WithUnknownNamesAllowed]) or when a migration is unfinished ([UnfinishedError]).
//
// Several processes may call Up at the same time: one runs a migration while the others
// wait until it is done, or until ctx ends.
func (m *GoMigrator) Up(ctx context.Context, migs []GoMigration) (ran []string, err error) {
	if err := m.checkList(migs); err != nil {
		return nil, err
	}
	h, err := m.history(ctx, m.db)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := m.refuseUnknown(h, migs); err != nil {
		return nil, err
	}
	run := func(mig GoMigration, due dueFunc, names []string) error {
		did, err := m.run(ctx, mig, func(ctx context.Context, sess liteorm.Session, now history) (bool, error) {
			h = now
			return due(ctx, sess, now)
		}, names)
		if did {
			ran = append(ran, mig.Name)
			for _, n := range names {
				h[n] = StateApplied
			}
		}
		if _, ok := errors.AsType[*UnfinishedError](err); err != nil && !ok {
			return fmt.Errorf("migrate: Go migration %q: %w", mig.Name, err)
		}
		return err
	}
	if m.initial != nil && len(h) == 0 {
		names := []string{m.initial.Name}
		for _, mig := range migs {
			names = append(names, mig.Name)
		}
		if err := run(*m.initial, m.noTables, names); err != nil {
			return ran, err
		}
	}
	for _, mig := range migs {
		if h[mig.Name] == StateApplied {
			continue
		}
		pending := func(_ context.Context, _ liteorm.Session, h history) (bool, error) {
			return h[mig.Name] != StateApplied, nil
		}
		if err := run(mig, pending, []string{mig.Name}); err != nil {
			return ran, err
		}
	}
	return ran, nil
}

// Status returns where each migration of migs stands, in the order of the list, and then
// the other names of the history, in the order of the alphabet. It changes nothing: a
// database without the history table has run none.
func (m *GoMigrator) Status(ctx context.Context, migs []GoMigration) ([]GoStatus, error) {
	if err := m.checkList(migs); err != nil {
		return nil, err
	}
	h, err := m.history(ctx, m.db)
	if err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	out := make([]GoStatus, 0, len(migs))
	for _, mig := range migs {
		out = append(out, GoStatus{mig.Name, h[mig.Name]})
	}
	for _, name := range m.unlisted(h, migs) {
		st := h[name]
		if st == StateApplied && !m.isInitial(name) {
			st = StateUnknown
		}
		out = append(out, GoStatus{name, st})
	}
	return out, nil
}

// Record adds names to the history without running anything: for the migrations whose work
// a database already has, and for an unfinished one (see [UnfinishedError]) whose work is
// complete. A name that is there already stays.
func (m *GoMigrator) Record(ctx context.Context, names ...string) error {
	for _, n := range names {
		if err := checkName(n); err != nil {
			return err
		}
	}
	err := m.alone(ctx, func(ctx context.Context, tx *liteorm.BoundTx) error {
		h, err := m.history(ctx, tx)
		if err != nil {
			return err
		}
		for _, n := range names {
			if h[n] == StateUnfinished {
				if err := m.remove(ctx, tx, unfinishedMark+n); err != nil {
					return err
				}
			}
			if h[n] != StateApplied {
				if err := m.add(ctx, tx, n); err != nil {
					return err
				}
				h[n] = StateApplied
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("migrate: record %s: %w", quoted(names), err)
	}
	return nil
}

// Forget takes a name off the history, so that the next [GoMigrator.Up] runs the migration
// again: an unfinished one (see [UnfinishedError]) whose work was undone or can be
// repeated. It undoes nothing itself. A name that isn't in the history is an error.
func (m *GoMigrator) Forget(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	err := m.alone(ctx, func(ctx context.Context, tx *liteorm.BoundTx) error {
		h, err := m.history(ctx, tx)
		if err != nil {
			return err
		}
		if _, ok := h[name]; !ok {
			return errors.New("it is not in the history")
		}
		return m.remove(ctx, tx, name, unfinishedMark+name)
	})
	if err != nil {
		return fmt.Errorf("migrate: forget %q: %w", name, err)
	}
	return nil
}

// checkList refuses a list that can't be run as it is meant.
func (m *GoMigrator) checkList(migs []GoMigration) error {
	seen := make(map[string]bool, len(migs)+1)
	all := migs
	if m.initial != nil {
		all = append([]GoMigration{*m.initial}, migs...)
	}
	for _, mig := range all {
		if err := checkName(mig.Name); err != nil {
			return err
		}
		if seen[mig.Name] {
			return fmt.Errorf("migrate: two Go migrations are named %q", mig.Name)
		}
		if mig.Up == nil {
			return fmt.Errorf("migrate: Go migration %q has no Up function", mig.Name)
		}
		seen[mig.Name] = true
	}
	return nil
}

func checkName(name string) error {
	switch longest := maxHistoryName - len(unfinishedMark); {
	case name == "":
		return errors.New("migrate: a Go migration has no name")
	case strings.HasPrefix(name, unfinishedMark):
		return fmt.Errorf("migrate: the name of Go migration %q starts with %q, which marks an unfinished one in the history", name, unfinishedMark)
	case utf8.RuneCountInString(name) > longest:
		return fmt.Errorf("migrate: the name of Go migration %.40q… has more than %d characters", name, longest)
	}
	return nil
}

// refuseUnknown returns an error for a history with names that migs lacks, unless they
// are allowed. One of an unfinished migration is an error either way.
func (m *GoMigrator) refuseUnknown(h history, migs []GoMigration) error {
	names := slices.DeleteFunc(m.unlisted(h, migs), m.isInitial)
	if len(names) == 0 {
		return nil
	}
	if m.allowUnknown {
		if i := slices.IndexFunc(names, func(n string) bool { return h[n] == StateUnfinished }); i >= 0 {
			return &UnfinishedError{names[i]}
		}
		return nil
	}
	return fmt.Errorf("migrate: the history in table %q has names that are not in the list of Go migrations: %s; add them to the list, or allow them with WithUnknownNamesAllowed", m.table, quoted(names))
}

// isInitial reports whether name is that of the initial schema.
func (m *GoMigrator) isInitial(name string) bool { return m.initial != nil && name == m.initial.Name }

// unlisted returns the names of h that migs lacks, sorted.
func (m *GoMigrator) unlisted(h history, migs []GoMigration) []string {
	var out []string
	for name := range h {
		if !slices.ContainsFunc(migs, func(mig GoMigration) bool { return mig.Name == name }) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// quoted returns names, quoted and separated by commas, or the first five of them and how
// many more there are.
func quoted(names []string) string {
	const most = 5
	var b strings.Builder
	for i, n := range names[:min(len(names), most)] {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q", n)
	}
	if len(names) > most {
		fmt.Fprintf(&b, " and %d more", len(names)-most)
	}
	return b.String()
}

// history holds the state of each name in the history table: StateApplied or
// StateUnfinished.
type history map[string]GoState

// history reads the history table through sess. It is empty when there is no table.
func (m *GoMigrator) history(ctx context.Context, sess liteorm.Session) (history, error) {
	h := history{}
	if _, ok := sess.Dialect().(dialect.Introspector); !ok {
		return nil, unsupported.Mark(fmt.Errorf("dialect %q can't list the columns of a table, which the history needs", sess.Dialect().Name()))
	}
	exists, err := tableExists(ctx, sess, m.table)
	if err != nil || !exists {
		return h, err
	}
	names, err := queryNames(ctx, sess, "SELECT "+m.qi(m.column)+" FROM "+m.qi(m.table))
	if err != nil {
		return nil, fmt.Errorf("history table %q: %w", m.table, err)
	}
	for _, name := range names {
		if n, ok := strings.CutPrefix(name, unfinishedMark); ok {
			h[n] = StateUnfinished
		}
	}
	for _, name := range names {
		if !strings.HasPrefix(name, unfinishedMark) {
			h[name] = StateApplied
		}
	}
	return h, nil
}

func (m *GoMigrator) qi(name string) string {
	return string(m.db.Dialect().QuoteIdent(nil, name))
}

// add writes names to the history.
func (m *GoMigrator) add(ctx context.Context, sess liteorm.Session, names ...string) error {
	for _, n := range names {
		q, args, err := sqlgen.Insert{Table: m.table, Columns: []string{m.column}, Rows: [][]any{{n}}}.Build(sess.Dialect())
		if err != nil {
			return err
		}
		if _, err := sess.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("history table %q: %w", m.table, err)
		}
	}
	return nil
}

// remove deletes the rows of names from the history, those it has.
func (m *GoMigrator) remove(ctx context.Context, sess liteorm.Session, names ...string) error {
	where := sqlgen.Expr{SQL: m.qi(m.column) + " IN (?" + strings.Repeat(", ?", len(names)-1) + ")"}
	for _, n := range names {
		where.Args = append(where.Args, n)
	}
	q, args, err := sqlgen.Delete{Table: m.table, Where: []sqlgen.Expr{where}}.Build(sess.Dialect())
	if err != nil {
		return err
	}
	if _, err := sess.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("history table %q: %w", m.table, err)
	}
	return nil
}

// create makes the history table if it isn't there.
func (m *GoMigrator) create(ctx context.Context, sess liteorm.Session) error {
	exists, err := tableExists(ctx, sess, m.table)
	if err != nil || exists {
		return err
	}
	d := sess.Dialect()
	ddl := "CREATE TABLE "
	if d.Features().Has(dialect.FeatCreateTableIfNotExists) {
		ddl += "IF NOT EXISTS "
	}
	typ := d.ColumnType(&dialect.Field{GoType: "string", Size: maxHistoryName, PrimaryKey: true})
	_, err = sess.ExecContext(ctx, ddl+m.qi(m.table)+" ("+m.qi(m.column)+" "+typ+" NOT NULL PRIMARY KEY)")
	return err
}

// noTables is the dueFunc of the initial schema: the history is empty and the database
// has no other table.
func (m *GoMigrator) noTables(ctx context.Context, sess liteorm.Session, h history) (bool, error) {
	if len(h) > 0 {
		return false, nil
	}
	var query string
	switch d := sess.Dialect().(type) {
	case dialect.SchemaTableLister:
		query = d.SchemaTablesQuery()
	case dialect.TableLister:
		query = d.TablesQuery()
	default:
		return false, unsupported.Mark(fmt.Errorf("dialect %q can't list tables, which an initial schema needs", d.Name()))
	}
	tables, err := queryNames(ctx, sess, query)
	return !slices.ContainsFunc(tables, func(t string) bool { return !strings.EqualFold(t, m.table) }), err
}

// dueFunc reports whether a migration has to run, given the history as it is once no
// other runner is at work.
type dueFunc func(ctx context.Context, sess liteorm.Session, h history) (bool, error)

// run runs mig if it is due, records names, and reports whether it did.
func (m *GoMigrator) run(ctx context.Context, mig GoMigration, due dueFunc, names []string) (ran bool, err error) {
	// begin reads the history and reports whether mig has to run.
	begin := func(ctx context.Context, tx *liteorm.BoundTx) (bool, error) {
		h, err := m.history(ctx, tx)
		if err != nil {
			return false, err
		}
		for name, st := range h {
			if st == StateUnfinished {
				return false, &UnfinishedError{name}
			}
		}
		return due(ctx, tx, h)
	}
	if !mig.NoTx && m.transactional() {
		err := m.inTx(ctx, m.db, true, func(ctx context.Context, tx *liteorm.BoundTx) (err error) {
			if ran, err = begin(ctx, tx); err != nil || !ran {
				return err
			}
			if err := mig.Up(ctx, tx); err != nil {
				return err
			}
			return m.add(ctx, tx, names...)
		})
		return ran && err == nil, err
	}
	err = m.locked(ctx, func(db *liteorm.DB, held bool) error {
		mark := unfinishedMark + mig.Name
		started := false
		if err := m.inTx(ctx, db, !held, func(ctx context.Context, tx *liteorm.BoundTx) (err error) {
			if started, err = begin(ctx, tx); err != nil || !started {
				return err
			}
			return m.add(ctx, tx, mark)
		}); err != nil || !started {
			return err
		}
		if err := mig.Up(ctx, db); err != nil {
			return pinned.Discard(fmt.Errorf("%w; it did not run in a transaction, so what it did before stays, and the history has it as unfinished", err))
		}
		// The work is done, whatever has become of ctx.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := m.inTx(ctx, db, !held, func(ctx context.Context, tx *liteorm.BoundTx) error {
			if err := m.remove(ctx, tx, mark); err != nil {
				return err
			}
			return m.add(ctx, tx, names...)
		}); err != nil {
			return pinned.Discard(fmt.Errorf("its work is done, but the history has it as unfinished: %w", err))
		}
		ran = true
		return nil
	})
	return ran, err
}

// transactional reports whether a migration can run in a transaction, schema changes
// included.
func (m *GoMigrator) transactional() bool {
	return m.db.Dialect().Features().Has(dialect.FeatTransactionalDDL)
}

// alone runs fn in a transaction while no other runner is at work.
func (m *GoMigrator) alone(ctx context.Context, fn func(ctx context.Context, tx *liteorm.BoundTx) error) error {
	if m.transactional() {
		return m.inTx(ctx, m.db, true, fn)
	}
	return m.locked(ctx, func(db *liteorm.DB, held bool) error { return m.inTx(ctx, db, !held, fn) })
}

// inTx runs fn in a transaction of db, once the history table exists. With lock the
// transaction holds the migration lock, which it waits for; the caller holds it otherwise.
func (m *GoMigrator) inTx(ctx context.Context, db *liteorm.DB, lock bool, fn func(ctx context.Context, tx *liteorm.BoundTx) error) error {
	return m.whenFree(ctx, func() error {
		if !m.transactional() {
			if err := m.create(ctx, db); err != nil {
				return err
			}
		}
		return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			if lock {
				// The lock comes first: what is read after it is what the last holder
				// committed, and SQLite can't turn a read transaction into a write one
				// while another connection writes.
				if err := m.tryLock(ctx, tx, true); err != nil {
					return err
				}
			}
			if m.transactional() {
				if err := m.create(ctx, tx); err != nil {
					return err
				}
			}
			return fn(ctx, tx)
		})
	})
}

// locked runs fn with a handle bound to one connection. held says that a connection holds
// the migration lock meanwhile, which it can where the dialect has one.
func (m *GoMigrator) locked(ctx context.Context, fn func(db *liteorm.DB, held bool) error) error {
	pooled := false
	err := m.db.RunPinned(ctx, func(db *liteorm.DB) error {
		l, held := db.Dialect().(dialect.MigrationLocker)
		if held {
			var err error
			if pooled, err = pinned.Pooled(ctx, db.Querier()); err != nil || pooled {
				return err
			}
			if err := m.whenFree(ctx, func() error { return m.tryLock(ctx, db, false) }); err != nil {
				return err
			}
			// Release it even when ctx has ended: the connection goes back to the pool.
			defer func() {
				uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancel()
				_, _ = db.ExecContext(uctx, l.UnlockMigrationsSQL())
			}()
		}
		return fn(db, held)
	})
	if err != nil || !pooled {
		return err
	}
	return m.lockedBeside(ctx, fn)
}

// errOneConnection refuses a migration whose lock has no connection to be held on.
var errOneConnection = errors.New("behind a connection pooler, a migration without a transaction needs a second connection for the lock: give the GoMigrator a pool of two or more")

// noTimeouts keeps Postgres, the one server with such poolers, from ending the transaction
// it runs in for its age or for having nothing to do. Not every version has both settings.
const noTimeouts = "SELECT set_config(name, '0', true) FROM pg_catalog.pg_settings WHERE name IN ('idle_in_transaction_session_timeout', 'transaction_timeout')"

// lockedBeside is locked behind a pooler of connections. The server's connection that would
// hold the lock may be another one by the next statement, and one that this program can't
// get back to can't be unlocked: every runner would wait for it. So a transaction of a
// second connection holds the lock, which keeps its connection of the server.
func (m *GoMigrator) lockedBeside(ctx context.Context, fn func(db *liteorm.DB, held bool) error) error {
	if s, ok := m.db.Stats(); !ok || s.MaxOpenConnections == 1 {
		return errOneConnection
	}
	var lock *liteorm.BoundTx
	if err := m.whenFree(ctx, func() error {
		tx, err := m.db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoReadCommitted})
		if err != nil {
			return err
		}
		err = m.tryLock(ctx, tx, true)
		if err == nil {
			_, err = tx.ExecContext(ctx, noTimeouts)
		}
		if err == nil {
			// The server keeps the snapshot of a query until the transaction runs something
			// else, and CREATE INDEX CONCURRENTLY waits for that. A savepoint has none.
			_, err = tx.Begin(ctx)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		lock = tx
		return nil
	}); err != nil {
		return err
	}
	defer func() { _ = lock.Rollback(context.WithoutCancel(ctx)) }()
	return m.db.RunPinned(ctx, func(db *liteorm.DB) error { return fn(db, true) })
}

// errLockHeld says that another runner holds the migration lock.
var errLockHeld = errors.New("another runner holds the migration lock")

// tryLock takes the migration lock for sess, until the end of its transaction with inTx
// and for the connection without, or returns errLockHeld. A dialect without a lock has
// nothing to take, and the key of the history table is what keeps a migration from being
// recorded twice.
func (m *GoMigrator) tryLock(ctx context.Context, sess liteorm.Session, inTx bool) error {
	switch d := sess.Dialect().(type) {
	case dialect.MigrationLocker:
		rows, err := sess.QueryContext(ctx, d.TryLockMigrationsSQL(inTx))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		var got int64
		if rows.Next() {
			if err := rows.Scan(&got); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if got != 1 {
			return errLockHeld
		}
	case dialect.DatabaseLocker:
		if !inTx {
			return nil
		}
		_, err := sess.ExecContext(ctx, d.LockDatabaseSQL())
		if liteorm.IsRetryable(err) { // it has waited for as long as the database lets it
			return errLockHeld
		}
		return err
	}
	return nil
}

// whenFree calls try until it finds no other runner at work. It waits for the migration
// lock until ctx ends. A failure that is worth another attempt, such as a deadlock, gets
// as many as defaultRetry allows, and so does an unfinished migration where the dialect has
// no lock that would tell one that is still running.
func (m *GoMigrator) whenFree(ctx context.Context, try func() error) error {
	_, sure := m.db.Dialect().(dialect.MigrationLocker)
	for wait, failed := 1, 0; ; wait++ {
		err := try()
		if err == nil {
			return nil
		}
		if !errors.Is(err, errLockHeld) {
			_, unfinished := errors.AsType[*UnfinishedError](err)
			if failed++; failed >= defaultRetry.Max || !liteorm.IsRetryable(err) && (!unfinished || sure) {
				return err
			}
		}
		timer := time.NewTimer(defaultRetry.Backoff(wait))
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w; the last attempt failed: %w", ctx.Err(), err)
		case <-timer.C:
		}
	}
}

// tableExists reports whether the database has the table, as far as the dialect can tell.
func tableExists(ctx context.Context, sess liteorm.Session, table string) (bool, error) {
	intro, ok := sess.Dialect().(dialect.Introspector)
	if !ok {
		return false, nil
	}
	rows, err := sess.QueryContext(ctx, intro.ColumnsQuery(table))
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	return rows.Next(), rows.Err()
}

// queryNames runs a query of one column of text.
func queryNames(ctx context.Context, sess liteorm.Session, query string) ([]string, error) {
	rows, err := sess.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
