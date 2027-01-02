// Package migrate is liteorm's thin, driver-free migration runner. It applies
// ordered migrations against any liteorm.Session, tracking state in a single-row
// (version, dirty) ledger table created dialect-aware, so it works on SQLite,
// Postgres, MySQL and SQL Server. It does NOT generate DDL — that is
// orm.AutoMigrate / orm.GenerateMigration; this runs the SQL you (or the
// generator) wrote. [Load] reads three on-disk formats.
//
// # Transactional steps
//
// On a dialect whose DDL is transactional (SQLite, Postgres, SQL Server) and a
// [Migrator] built on a *liteorm.DB, each step runs in its own transaction: the
// step's statements and its ledger update commit together, and a failure rolls
// both back, leaving the ledger clean at the previous version with none of the
// step's statements applied. The same transaction serializes concurrent runners
// (several processes booting against one database): each takes the ledger's
// write lock first, re-reads the version, and skips a step another runner has
// already applied, so every version is applied exactly once. A runner that
// waits longer than the database's lock timeout (SQLite's busy_timeout) retries
// the step (see [WithRetryPolicy]).
//
// A step that would run inside a transaction but cannot work there is refused
// before any step runs, with an error naming its file and the directive: one
// that sets PRAGMA foreign_keys (a silent no-op inside a transaction, so a
// SQLite table rebuild relying on it would cascade deletes into child tables),
// or one that issues its own BEGIN, START TRANSACTION, COMMIT, END or ROLLBACK.
// Savepoints are allowed, and so is a trigger, procedure or function whose
// BEGIN … END body is one statement (see the statement rules below).
//
// A step marked no-transaction ([Migration.UpNoTx] / [Migration.DownNoTx], or the
// -- liteorm:no-transaction file directive; see [Load]) runs its statements
// directly instead, for SQL that cannot run inside a transaction such as
// Postgres CREATE INDEX CONCURRENTLY or SQLite PRAGMA foreign_keys (a silent
// no-op inside one). Such a step, and every step on MySQL (which commits
// implicitly on DDL), keeps the dirty-flag protocol: the ledger is marked dirty
// before the statements run and cleared after, so a failure leaves it dirty and
// later runs refuse with [DirtyError] until the schema is repaired and [Migrator.Force]
// is called. A runner that finds the ledger marked by another one returns a DirtyError too,
// so of several that start together one runs the step and the others don't wait for it. All
// its statements run on one connection, so connection-scoped
// state such as a SQLite PRAGMA foreign_keys=OFF before a table rebuild reaches
// the statements after it: on a *liteorm.DB the runner pins one connection of
// the pool for the step ([liteorm.ConnPinner], implemented by every bundled
// backend). On a backend that cannot pin, a step with a connection-scoped
// statement (PRAGMA, ATTACH, DETACH, SET, USE, transaction control) is refused
// rather than run across pooled connections.
//
// A remote SQLite session has no connection of the server to itself outside a transaction.
// A step that turns PRAGMA foreign_keys off or begins a transaction with a statement of its
// own is refused there before any step runs. Put the whole rebuild between StatementBegin
// and StatementEnd: the block is sent as one text, which the server runs on one connection.
//
// What such a step sets for its connection stays set when the connection goes back to the
// pool, so a step undoes it: PRAGMA foreign_keys=ON after the rebuild. When the step fails
// it may not have come to that, and the connection is closed instead; the pool opens
// another one when it needs it. The exception is SQLite's own in-memory database in a pool
// of the caller's (sqlite.WrapDB) or with a shared cache. It can be gone with the
// connection, which is therefore kept, and the error says so. sqlite.Open(ctx, ":memory:")
// is not affected. A [Migrator] on a handle that is pinned already leaves the connection
// to its owner: DB.RunPinned closes it when its function returns the migration's error.
//
// # Statements
//
// A step body is split into statements on top-level ';', ignoring semicolons in
// strings, quoted identifiers, comments and dollar-quoted bodies, and read with
// the session dialect's lexing: '#' starts a line comment on MySQL, block
// comments nest on Postgres and SQL Server, and [name] is a quoted identifier
// on SQLite and SQL Server only (on Postgres '[' is an array subscript). A
// statement is sent with the block comments inside it, so an optimizer hint
// (/*+ … */) reaches the server, and a MySQL executable comment (/*!40101 SET …
// */) is SQL, even as a statement of its own; line comments, and comments
// between statements, are dropped. On MySQL -- starts a comment only before a space
// (x--1 is x - -1), but --note is read as one too, unless it follows an operand
// without a space. On SQL Server a line holding only GO (in any
// case) separates batches, as sqlcmd reads a script: a body with GO lines runs
// batch by batch, each batch whole, so a CREATE PROCEDURE … AS body or a
// variable declared earlier in the batch stays together (GO with a repeat count
// is not supported). A string ends at a quote that is not doubled; in a
// Postgres escape string (E'…') a backslash also escapes a quote, while a MySQL
// backslash-escaped quote is misread (write it doubled, or use a StatementBegin
// block). The BEGIN … END body of a CREATE [OR REPLACE | OR ALTER] [TEMP]
// [DEFINER = …] TRIGGER, PROCEDURE or FUNCTION statement stays one statement;
// inside it, END IF / LOOP / WHILE / REPEAT, the CASE of END CASE and a BEGIN
// TRAN / TRANSACTION / DISTRIBUTED / WORK / DIALOG / CONVERSATION don't open or
// close the body. The lines between goose's -- +goose StatementBegin and --
// +goose StatementEnd (or sql-migrate's -- +migrate StatementBegin and
// StatementEnd) run as one statement. The refusal checks still look at each
// statement inside such a block, and at each statement of a GO batch. The
// transaction-control checks stop at the block's first CREATE TRIGGER,
// PROCEDURE or FUNCTION whose body the splitter may misread (a BEGIN … END
// body, or a T-SQL AS body: an AS outside parentheses not followed by a quote),
// as that body may hold transaction control of its own; a dollar-quoted or
// quoted body does not stop them. The PRAGMA foreign_keys check covers every
// statement of the step, block or not, over a split that ignores BEGIN … END,
// so it does not depend on reading a body's end correctly (no body can hold
// that pragma). As in goose, those markers and the section markers are read
// line by line, so a marker line inside a string or a dollar-quoted body is
// still a marker, and an unmatched statement marker is an error.
//
// # Versions below the ledger
//
// The ledger records one version, the last step applied, not the set of steps
// that ran. Up runs only the migrations numbered above it, so a migration
// numbered below the applied version is never run: one merged from a branch
// after a higher-numbered migration of another branch was deployed, say. It
// can't be told apart from a step that ran, so [Migrator.Status] reports it
// Applied, and [Migrator.Rollback] stepping back past it records its version
// without its up step ever having run. Number each new migration above every
// version a database may already have applied (a timestamp version keeps
// branches apart), and renumber a merged migration that falls below the
// deployed version before it ships.
//
// # Versions above the list
//
// A ledger at a version above every migration in the list was migrated by a newer version
// of the program. [Migrator.Up] and [Migrator.UpTo] return an error then that matches
// [ErrDatabaseAhead], since they can't tell whether this program still works with that schema. [WithNewerVersionAllowed] lets
// them go on, for a rolling update, in which old and new programs start on one database.
// The runner compares versions only, so early migrations can be taken off the list once
// every database has run them.
//
// # Caller-owned transaction
//
// A [Migrator] built on a *liteorm.Tx runs every step inline in that
// transaction and never commits or rolls back itself: the caller owns the
// outcome. Committing applies the run; rolling back (for example after Up
// returned an error) leaves the schema and the ledger as they were, including a
// ledger created by that run. Serializing concurrent runners is then the
// caller's concern. A no-transaction step cannot be honored inside the
// caller's transaction, so Up, UpTo, Rollback and DownTo refuse a run that
// includes one.
//
// # Go migrations
//
// A [GoMigrator] runs migrations written as Go functions ([GoMigration]), for work that
// takes more than SQL: a call of orm.AutoMigrate, rows read and written through models, a
// check of what is there. They have names instead of versions, and a history table with
// the name of each that ran instead of the ledger, so one that was added in the middle of
// the list runs too. The two runners know nothing of each other.
//
// On a dialect whose DDL is transactional each Go migration runs in a transaction of its
// own, and its name goes into the history in that transaction: a failure, or the death of
// the process, leaves neither. A Go migration with NoTx, and every one on MySQL and
// MariaDB, which commit at each DDL statement, runs outside a transaction on one
// connection. Its name is in the history as unfinished meanwhile, and stays so when it
// fails or the process dies, whatever part of its work is done by then. When it fails its
// connection is closed, as with a no-transaction step. [GoMigrator.Up]
// then returns an [UnfinishedError] until [GoMigrator.Record] or [GoMigrator.Forget] is
// called.
//
// Runners that start together take turns. Postgres, MySQL and SQL Server have a lock for
// it (see [dialect.MigrationLocker]) and SQLite its write lock, which a migration outside a
// transaction doesn't hold: there the others wait about ten seconds for it to finish, and
// then return an UnfinishedError.
package migrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/pinned"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Migration is one versioned step. A Down with no statements (empty, or only
// comments) makes the step irreversible: [Migrator.Rollback] and [Migrator.DownTo]
// refuse to roll it back.
//
// UpNoTx and DownNoTx opt the corresponding direction out of the per-step
// transaction: its statements run directly under the dirty-flag protocol (see
// the package documentation). Set them for statements that cannot run inside a
// transaction. [Load] fills them from the file directives.
type Migration struct {
	Version  uint64
	Name     string
	Up       string
	Down     string
	UpNoTx   bool
	DownNoTx bool

	upFile, downFile string // source files, set by Load; used in error messages
}

// Status is a migration plus whether the ledger has reached its version.
//
// Applied reports that the ledger version is at or above Version, so Up does
// not run the migration. The ledger records a single version, so Applied is
// also true for a migration numbered below the ledger version that never ran
// (one added after the ledger passed its number; see "Versions below the
// ledger" in the package documentation).
type Status struct {
	Version uint64
	Name    string
	Applied bool
}

// ErrDatabaseAhead is matched by the error of [Migrator.Up] and [Migrator.UpTo] for a ledger
// at a version above every migration in the list, whose message names both versions: a newer
// version of the program has migrated the database, or migrations are missing from the list.
// They run nothing on a database that is ahead when they begin. A program that may start on such a database, as in a rolling update,
// passes [WithNewerVersionAllowed] and gets no error; one that handles it otherwise tests
// for this one with errors.Is.
var ErrDatabaseAhead = errors.New("migrate: the database is ahead of the migrations")

// aheadError is an ErrDatabaseAhead with a message of its own.
type aheadError string

func (e aheadError) Error() string        { return string(e) }
func (e aheadError) Is(target error) bool { return target == ErrDatabaseAhead }

// DirtyError is returned when the ledger is dirty (a previous migration failed
// part-way). Resolve the database manually, then Force to the correct version.
type DirtyError struct{ Version uint64 }

// Error names the dirty version and the way out.
func (e *DirtyError) Error() string {
	return fmt.Sprintf("migrate: database is dirty at version %d; resolve it and call Force", e.Version)
}

// Migrator applies migrations against a session.
type Migrator struct {
	sess       liteorm.Session
	table      string
	retry      liteorm.RetryPolicy
	allowNewer bool
}

// Option configures a Migrator.
type Option func(*Migrator)

// The ledger is a one-row table holding the applied version and the dirty flag.
const (
	defaultLedgerTable = "schema_migrations"
	ledgerVersion      = "version" // the applied version column
	ledgerDirty        = "dirty"   // the dirty flag column
)

// WithLedgerTable overrides the ledger table name (default "schema_migrations").
func WithLedgerTable(name string) Option { return func(m *Migrator) { m.table = name } }

// WithRetryPolicy sets how a step transaction is retried when it fails with a
// retryable error ([liteorm.IsRetryable]): typically a runner that waited on
// another runner's long step for longer than the database's lock timeout
// (SQLite's busy_timeout). Retrying is safe because each attempt re-reads the
// ledger and skips a step another runner applied. The default allows 50
// attempts with a backoff growing to 250ms; raise MaxAttempts for steps that hold the
// lock for minutes.
func WithRetryPolicy(p liteorm.RetryPolicy) Option { return func(m *Migrator) { m.retry = p } }

// WithNewerVersionAllowed makes [Migrator.Up] and [Migrator.UpTo] go on when the ledger is
// at a version above every migration in the list, which a newer version of the program has
// brought it to. They run nothing then, and return 0. Without it that is [ErrDatabaseAhead]. Set it
// in a program whose older version may start on the database of a newer one, as in a
// rolling update; the changes must be ones the older version can work with.
func WithNewerVersionAllowed() Option { return func(m *Migrator) { m.allowNewer = true } }

// defaultRetry is the step-transaction retry policy unless WithRetryPolicy is set.
var defaultRetry = liteorm.RetryPolicy{
	MaxAttempts: 50,
	Backoff: func(attempt int) time.Duration {
		return min(time.Duration(attempt)*10*time.Millisecond, 250*time.Millisecond)
	},
}

// New constructs a Migrator bound to sess.
func New(sess liteorm.Session, opts ...Option) *Migrator {
	m := &Migrator{sess: sess, table: defaultLedgerTable, retry: defaultRetry}
	for _, o := range opts {
		o(m)
	}
	return m
}

func sortMigs(migs []Migration) {
	slices.SortFunc(migs, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
}

// syntax returns how the splitter reads the session dialect's SQL.
func (m *Migrator) syntax() syntax { return syntaxOf(m.sess.Dialect().Features()) }

func (m *Migrator) qi(name string) string {
	return string(m.sess.Dialect().QuoteIdent(nil, name))
}

// Version returns the current applied version, 0 for none, and whether the ledger is dirty.
// It creates the ledger table if it does not exist yet.
func (m *Migrator) Version(ctx context.Context) (version uint64, dirty bool, err error) {
	if err := m.ensureLedger(ctx); err != nil {
		return 0, false, err
	}
	v, flag, found, err := m.findLedger(ctx, m.sess)
	if err != nil || !found {
		return 0, false, err
	}
	if dirty, err = toBool(flag); err != nil {
		return 0, false, fmt.Errorf("migrate: column %q of ledger table %q: %w", ledgerDirty, m.table, err)
	}
	return v, dirty, nil
}

// readLedger reads the ledger row through sess, with the dirty flag as the
// driver returned it (see toBool). found is false when the table holds no row.
func (m *Migrator) readLedger(ctx context.Context, sess liteorm.Session) (version uint64, dirty any, found bool, err error) {
	rows, err := sess.Query(ctx, "SELECT "+ledgerVersion+", "+ledgerDirty+" FROM "+m.qi(m.table))
	if err != nil {
		return 0, nil, false, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var v int64
		if err := rows.Scan(&v, &dirty); err != nil {
			return 0, nil, false, err
		}
		return uint64(v), dirty, true, rows.Err()
	}
	return 0, nil, false, rows.Err()
}

// ledgerTries is how often the ledger row is looked for in a table that should have one. On
// SQL Server a statement that waited for another runner can pass over the row when that
// runner has moved it to a lower version, in a ledger table whose primary key is the
// version, as golang-migrate makes it. Each try waits for one step of the other at most.
const ledgerTries = 100

// findLedger is readLedger for a table that should have a row: it looks again when it finds
// none.
func (m *Migrator) findLedger(ctx context.Context, sess liteorm.Session) (version uint64, dirty any, found bool, err error) {
	for range ledgerTries {
		if version, dirty, found, err = m.readLedger(ctx, sess); found || err != nil {
			break
		}
	}
	return version, dirty, found, err
}

// lockLedger marks the ledger row dirty in the transaction of a step, which locks it, and
// returns its version. A ledger that was dirty before is a [DirtyError].
func (m *Migrator) lockLedger(ctx context.Context, tx *liteorm.Tx) (uint64, error) {
	for range ledgerTries {
		marked, err := m.markDirty(ctx, tx)
		if err != nil {
			return 0, err
		}
		v, flag, found, err := m.findLedger(ctx, tx)
		if err != nil {
			return 0, err
		}
		if !found {
			return 0, fmt.Errorf("ledger table %q has no row", m.table)
		}
		if marked {
			return v, nil
		}
		if dirty, err := toBool(flag); dirty || err != nil { // a flag that is no boolean isn't clean
			return 0, &DirtyError{Version: v}
		}
		// It is clean: the update passed over the row.
	}
	return 0, fmt.Errorf("the row of ledger table %q can't be marked", m.table)
}

// Up applies every pending migration in version order: each one numbered
// above the ledger version. A migration numbered below it is never run (see
// "Versions below the ledger" in the package documentation).
//
// A ledger at a version above every migration in migs is [ErrDatabaseAhead], also when migs is
// empty: a newer version of the program has migrated the database, or migrations are
// missing from the list. [WithNewerVersionAllowed] allows it. A ledger that is dirty as
// well gives its [DirtyError].
func (m *Migrator) Up(ctx context.Context, migs []Migration) (int, error) {
	return m.UpTo(ctx, migs, ^uint64(0))
}

// UpTo applies pending migrations up to and including target. It returns how
// many steps this call applied; a step another runner applied concurrently is
// skipped and not counted. The error of a step that failed names the step, by
// its file or its version and name, and wraps the database's error, so
// [errors.Is] and [errors.As] reach it. As with [Migrator.Up], a ledger above every
// migration in migs is an error; one that is only above target is not.
func (m *Migrator) UpTo(ctx context.Context, migs []Migration, target uint64) (int, error) {
	sortMigs(migs)
	cur, dirty, err := m.Version(ctx)
	if err != nil {
		return 0, err
	}
	if dirty {
		return 0, &DirtyError{Version: cur}
	}
	if err := m.refuseNewer(cur, migs); err != nil {
		return 0, err
	}
	// Refuse a step that can't run as asked before any step runs.
	for _, mig := range migs {
		if mig.Version > cur && mig.Version <= target {
			if err := m.checkStep(ctx, mig, dirUp); err != nil {
				return 0, err
			}
		}
	}
	applied := 0
	for _, mig := range migs {
		if mig.Version <= cur || mig.Version > target {
			continue
		}
		seen, ran, err := m.runStep(ctx, cur, mig.Version, mig.Up, mig.UpNoTx)
		if err != nil {
			return applied, stepError(mig, dirUp, err)
		}
		switch {
		case ran:
			cur = mig.Version
			applied++
		case seen >= mig.Version: // another runner already applied it
			cur = seen
			if err := m.refuseNewer(cur, migs); err != nil {
				return applied, err
			}
		default:
			return applied, fmt.Errorf("migrate: ledger moved from version %d to %d during the run", cur, seen)
		}
	}
	return applied, nil
}

// refuseNewer returns an error for a ledger at a version above every migration in migs,
// which are sorted, unless that is allowed.
func (m *Migrator) refuseNewer(version uint64, migs []Migration) error {
	if m.allowNewer || version == 0 {
		return nil
	}
	list := "the list of migrations is empty"
	if len(migs) > 0 {
		newest := migs[len(migs)-1].Version
		if version <= newest {
			return nil
		}
		list = fmt.Sprintf("the list of migrations ends at %d", newest)
	}
	return aheadError(fmt.Sprintf("migrate: the ledger in table %q is at version %d, but %s; add the newer migrations to the list, or allow this with WithNewerVersionAllowed", m.table, version, list))
}

// Rollback rolls back the most recently applied migration, one step, by running
// its Down script, and returns how many steps it rolled back: 1, or 0 when no
// migration is applied or another runner rolled the step back concurrently.
// An irreversible step (a Down with no statements) is an error, and the ledger
// stays at it. So is a ledger version that migs lacks, whatever the options: only the
// program that has the migration knows how to undo it. To roll back several steps, use
// DownTo.
//
// When the connection breaks or ctx ends as the step is completed, it can be done although
// the call returns an error. Calling Rollback again would undo one step more then; DownTo
// can be repeated.
func (m *Migrator) Rollback(ctx context.Context, migs []Migration) (int, error) {
	sortMigs(migs)
	cur, dirty, err := m.Version(ctx)
	if err != nil {
		return 0, err
	}
	if dirty {
		return 0, &DirtyError{Version: cur}
	}
	for cur != 0 {
		seen, ran, err := m.stepDown(ctx, migs, cur, 0)
		switch {
		case err != nil:
			return 0, err
		case ran:
			return 1, nil
		case seen < cur: // another runner already rolled this step back
			return 0, nil
		}
		cur = seen // a newer step was applied concurrently: roll back the newest
	}
	return 0, nil
}

// stepDown rolls back the migration at version cur, where this runner has seen the ledger,
// and returns the version the ledger is at then. ran is false when another runner had moved
// it, and nothing was rolled back. migs are sorted. floor is the version to record when
// migs has none below cur.
func (m *Migrator) stepDown(ctx context.Context, migs []Migration, cur, floor uint64) (now uint64, ran bool, err error) {
	idx := slices.IndexFunc(migs, func(x Migration) bool { return x.Version == cur })
	if idx < 0 {
		return cur, false, fmt.Errorf("migrate: no migration found for current version %d", cur)
	}
	mig := migs[idx]
	if m.irreversible(mig) {
		return cur, false, fmt.Errorf("migrate: migration %d (%s) is irreversible (no down)", mig.Version, mig.Name)
	}
	if err := m.checkStep(ctx, mig, dirDown); err != nil {
		return cur, false, err
	}
	prev := floor
	if idx > 0 {
		prev = migs[idx-1].Version
	}
	seen, ran, err := m.runStep(ctx, cur, prev, mig.Down, mig.DownNoTx)
	switch {
	case err != nil:
		return cur, false, stepError(mig, dirDown, err)
	case ran:
		return prev, true, nil
	}
	return seen, false, nil
}

// irreversible reports whether mig has no statement to undo it with.
func (m *Migrator) irreversible(mig Migration) bool {
	stmts, err := parseStatements(mig.Down, m.syntax())
	return err == nil && len(stmts) == 0
}

// checkDown refuses a step that can't run as asked among those from version cur down to
// target, as far as the first irreversible one, where the run ends.
func (m *Migrator) checkDown(ctx context.Context, migs []Migration, cur, target uint64) error {
	idx := slices.IndexFunc(migs, func(x Migration) bool { return x.Version == cur })
	for _, mig := range slices.Backward(migs[:idx+1]) {
		if mig.Version <= target || m.irreversible(mig) {
			break
		}
		if err := m.checkStep(ctx, mig, dirDown); err != nil {
			return err
		}
	}
	return nil
}

// DownTo rolls back every migration with version greater than target, newest
// first, and returns how many steps this call rolled back; a step another runner
// rolled back concurrently is skipped and not counted. It stops with an
// error at an irreversible step, leaving the ledger at that step. A step that can't run
// as asked, as a no-transaction step in the caller's transaction, is refused before any
// step runs. A dirty ledger is a [DirtyError], whatever its version.
//
// When it rolls back the first migration of migs, the ledger is at target then. So with early
// migrations taken off the list, name the last of those as the target: a program that still
// has them doesn't run them again. Rollback can't know that version and records 0.
// From there, as from any version that migs lacks, a DownTo with a lower target is an error.
func (m *Migrator) DownTo(ctx context.Context, migs []Migration, target uint64) (int, error) {
	sortMigs(migs)
	cur, dirty, err := m.Version(ctx)
	if err != nil {
		return 0, err
	}
	if dirty {
		return 0, &DirtyError{Version: cur}
	}
	if err := m.checkDown(ctx, migs, cur, target); err != nil {
		return 0, err
	}
	rolled := 0
	for cur > target {
		// Each step goes on from the version the one before it left or found. Reading the
		// ledger again in between would take a step at or below target for one to undo,
		// when another runner has come as far meanwhile.
		now, ran, err := m.stepDown(ctx, migs, cur, target)
		if err != nil {
			return rolled, err
		}
		if ran {
			rolled++
		}
		cur = now
	}
	return rolled, nil
}

// Status reports each migration and whether the ledger has reached its version
// (see [Status]). It lists only migs: compare the newest with [Migrator.Version] to see
// whether the database is ahead of them.
func (m *Migrator) Status(ctx context.Context, migs []Migration) ([]Status, error) {
	sortMigs(migs)
	cur, _, err := m.Version(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Status, len(migs))
	for i, mig := range migs {
		out[i] = Status{Version: mig.Version, Name: mig.Name, Applied: mig.Version <= cur}
	}
	return out, nil
}

// Force sets the ledger to version and clears the dirty flag (recovery).
func (m *Migrator) Force(ctx context.Context, version uint64) error {
	if err := m.ensureLedger(ctx); err != nil {
		return err
	}
	return m.setVersion(ctx, m.sess, version)
}

// runStep moves the ledger from version from to version to by running body: an
// up step when to > from, a down step when to < from. It reports the ledger
// version it observed and whether it ran the step; a step is not run (ran is
// false, err nil) when the ledger no longer reads from as the step begins, because
// another runner moved it. The caller names the step in the error (see stepError).
func (m *Migrator) runStep(ctx context.Context, from, to uint64, body string, noTx bool) (seen uint64, ran bool, err error) {
	db, ok := m.stepDB(noTx)
	if !ok {
		return m.runDirect(ctx, from, to, body)
	}
	// Retrying the whole step is safe: each attempt re-reads the ledger below
	// and skips a step another runner applied meanwhile.
	err = liteorm.TransactionRetry(ctx, db, m.retry, func(tx *liteorm.Tx) error {
		// ORDERING INVARIANT: the first statement of the step transaction is the
		// ledger write, and the version is read only after it. The write takes the
		// database's (SQLite) or the ledger row's (Postgres, SQL Server) write lock
		// before any read, so concurrent runners queue on it and each one then reads
		// the version its predecessor committed. Reading first instead makes SQLite
		// try to upgrade a read snapshot to a write lock while another runner holds
		// it, which fails at once with SQLITE_BUSY rather than waiting.
		v, err := m.lockLedger(ctx, tx)
		if err != nil {
			return err
		}
		seen = v
		if v != from {
			return errSkipStep
		}
		for _, stmt := range splitStatements(body, m.syntax()) {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		return m.setVersion(ctx, tx, to)
	})
	if errors.Is(err, errSkipStep) {
		return seen, false, nil
	}
	return seen, err == nil, err
}

// stepDB returns the database to open a step transaction on, and false when the
// step runs without one of its own: it opted out, the dialect's DDL is not
// transactional, or the session is not a *liteorm.DB (a caller-owned
// transaction runs it inline).
func (m *Migrator) stepDB(noTx bool) (*liteorm.DB, bool) {
	db, ok := m.sess.(*liteorm.DB)
	if noTx || !ok || !m.sess.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
		return nil, false
	}
	return db, true
}

// checkStep refuses a step that cannot run the way it would be run: a
// no-transaction step inside a caller-owned transaction, a connection-scoped
// statement in a step that runs directly on a pool that cannot pin one
// connection (see refuseConnScoped), one the session itself refuses there, as a remote
// SQLite session does (see refuseUnsendable), or a statement that cannot work inside the
// transaction the step would run in (see refuseTxUnsafe).
func (m *Migrator) checkStep(ctx context.Context, mig Migration, dir direction) error {
	checks, err := stepChecks(mig.body(dir), m.syntax())
	if err != nil {
		return fmt.Errorf("migrate: %s: %w", stepLabel(mig, dir), err)
	}
	noTx := mig.noTx(dir)
	_, callerTx := m.sess.(*liteorm.Tx)
	if callerTx && noTx {
		return fmt.Errorf("migrate: %s is marked no-transaction, which a Migrator inside a caller-owned transaction cannot honor; run it with a Migrator on the *liteorm.DB", stepLabel(mig, dir))
	}
	if _, ownTx := m.stepDB(noTx); !ownTx && !callerTx {
		if err := m.refuseConnScoped(mig, dir, checks); err != nil {
			return err
		}
		return m.refuseUnsendable(ctx, mig, dir)
	}
	return refuseTxUnsafe(mig, dir, checks, callerTx)
}

// stepCheck is one statement the refusal checks look at. words is the
// statement as the checks read it (see words). inBody marks a statement that
// may be part of a trigger, procedure or function body, which gets only the
// checks no body can match.
type stepCheck struct {
	sql    string
	words  []string
	inBody bool
}

// words returns the lowercased whitespace-separated words of stmt: the form
// every refusal check reads a statement in.
func words(stmt string) []string { return strings.Fields(strings.ToLower(stmt)) }

// stepChecks returns the statements of a step body the refusal checks look at.
// A StatementBegin … StatementEnd block runs as one statement, but the
// statements inside it are checked; those from its first CREATE TRIGGER,
// PROCEDURE or FUNCTION with a body the splitter may misread on may be that
// object's body (see statement). Every statement of a split that ignores
// BEGIN … END is checked too, as in a body, so a body whose end is misread (a
// column named begin, say) cannot hide a PRAGMA foreign_keys after it.
func stepChecks(body string, syn syntax) ([]stepCheck, error) {
	stmts, err := parseStatements(body, syn)
	if err != nil {
		return nil, err
	}
	var checks []stepCheck
	for _, s := range stmts {
		for i, c := range s.checks {
			checks = append(checks, stepCheck{c, words(c), i >= s.body})
		}
	}
	for _, f := range splitFlat(body, syn) {
		checks = append(checks, stepCheck{f.bare, words(f.bare), true})
	}
	return checks, nil
}

// refuseConnScoped checks a step that runs directly, outside any transaction.
// On a pooled handle that cannot pin one connection, a connection-scoped
// statement could land on a different connection from the statements it is
// meant to affect, so such a step is refused.
func (m *Migrator) refuseConnScoped(mig Migration, dir direction, checks []stepCheck) error {
	if db, isDB := m.sess.(*liteorm.DB); isDB && canPin(db) {
		return nil
	}
	for _, c := range checks {
		if connScoped(c.words, c.inBody) {
			return unsupported.Mark(fmt.Errorf("migrate: %s: %q is connection-scoped, and a no-transaction step must run all its statements on a single connection, which this backend cannot pin (it does not implement liteorm.ConnPinner); run the Migrator on a session bound to one connection", stepLabel(mig, dir), firstLine(c.sql)))
		}
	}
	return nil
}

// refuseUnsendable checks a step that runs directly, outside any transaction, for a
// statement that the session refuses to send, so that the step fails before the ledger is
// marked dirty and before any statement has run. It asks about each statement as it is sent:
// a StatementBegin … StatementEnd block is one.
func (m *Migrator) refuseUnsendable(ctx context.Context, mig Migration, dir direction) error {
	db, ok := m.sess.(*liteorm.DB)
	if !ok {
		return nil
	}
	q, ok := db.Querier().(interface {
		Refused(ctx context.Context, query string) error
	})
	if !ok {
		return nil
	}
	for _, stmt := range splitStatements(mig.body(dir), m.syntax()) {
		if err := q.Refused(ctx, stmt); err != nil {
			return fmt.Errorf("migrate: %s: %q can't run: %w", stepLabel(mig, dir), firstLine(stmt), err)
		}
	}
	return nil
}

// refuseTxUnsafe checks a step that runs inside a transaction: its own, or the
// caller's when callerTx is set. A statement that cannot work there (see
// txUnsafe) is refused, pointing at the no-transaction directive.
func refuseTxUnsafe(mig Migration, dir direction, checks []stepCheck, callerTx bool) error {
	for _, c := range checks {
		reason := txUnsafe(c.words, c.inBody)
		if reason == "" {
			continue
		}
		if callerTx {
			return fmt.Errorf("migrate: %s: %s, so it cannot run inside the caller-owned transaction; run it with a Migrator on the *liteorm.DB and mark it with the \"-- liteorm:no-transaction\" directive (Migration.%s)", stepLabel(mig, dir), reason, dir.noTxField())
		}
		return fmt.Errorf("migrate: %s: %s; mark the step with the \"-- liteorm:no-transaction\" directive (Migration.%s) to run it outside a transaction, on a single connection", stepLabel(mig, dir), reason, dir.noTxField())
	}
	return nil
}

// firstLine returns stmt up to its first line break, for error messages.
func firstLine(stmt string) string {
	line, _, _ := strings.Cut(stmt, "\n")
	return strings.TrimSpace(line)
}

// stepLabel names a step for an error: its source file when it came from Load,
// otherwise its version and name.
func stepLabel(mig Migration, dir direction) string {
	file := mig.file(dir)
	switch {
	case strings.HasSuffix(file, ".up.sql"), strings.HasSuffix(file, ".down.sql"):
		return file
	case file != "":
		return file + " (" + dir.String() + ")"
	}
	return fmt.Sprintf("migration %d %q (%s)", mig.Version, mig.Name, dir)
}

// stepError names the step in the error it failed with and wraps that error. A
// [DirtyError] is about the ledger, not the step, and is returned as it is.
func stepError(mig Migration, dir direction, err error) error {
	if _, dirty := errors.AsType[*DirtyError](err); dirty {
		return err
	}
	return fmt.Errorf("migrate: %s: %w", stepLabel(mig, dir), err)
}

// beginWords are the words that, following BEGIN, make it a transaction start
// rather than a T-SQL BEGIN … END block or BEGIN TRY.
var beginWords = map[string]bool{
	"transaction": true, "tran": true, "work": true, "deferred": true, "immediate": true,
	"exclusive": true, "isolation": true, "read": true, "not": true, "deferrable": true, "distributed": true,
}

// txUnsafe reports why the statement of words f (see words) cannot work inside
// a transaction the runner owns, or "" when it can: setting PRAGMA foreign_keys
// is a silent no-op inside a transaction (so a table rebuild that relies on it
// cascades deletes or fails foreign-key checks), and transaction control would
// end or nest the step's transaction. Savepoints (SAVEPOINT, RELEASE, ROLLBACK
// TO) nest and are allowed.
// For a statement that may be part of a trigger, procedure or function body
// (inBody), only the PRAGMA check applies: transaction control there runs when
// the object fires or is called, and no body can hold a PRAGMA.
func txUnsafe(f []string, inBody bool) string {
	if foreignKeysPragmaSet(f) {
		return "setting PRAGMA foreign_keys has no effect inside a transaction"
	}
	if inBody {
		return ""
	}
	if kw := txControl(f); kw != "" {
		return "the step issues its own " + kw
	}
	return ""
}

// foreignKeysPragmaSet reports whether the statement of words f (see words)
// sets PRAGMA [schema.]foreign_keys (the "= value" or "(value)" form,
// whitespace allowed anywhere); reading it with a bare PRAGMA foreign_keys is
// harmless.
func foreignKeysPragmaSet(f []string) bool {
	if len(f) < 2 || f[0] != "pragma" {
		return false
	}
	rest := strings.Join(f[1:], "")
	i := strings.IndexAny(rest, "=(")
	if i < 0 {
		return false
	}
	name := rest[:i]
	if j := strings.LastIndexByte(name, '.'); j >= 0 {
		name = name[j+1:]
	}
	return strings.Trim(name, "\"`[]'") == "foreign_keys"
}

// txControl returns the transaction-control keyword the statement of words f
// (see words) starts with (BEGIN, START TRANSACTION, COMMIT, ABORT, END,
// ROLLBACK), or "" when it starts none.
// BEGIN counts only when it opens a transaction, not a T-SQL BEGIN … END block or
// BEGIN TRY; ROLLBACK TO a savepoint does not count.
func txControl(f []string) string {
	if len(f) == 0 {
		return ""
	}
	next := func(i int) string {
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	switch f[0] {
	case "begin":
		if len(f) == 1 || beginWords[f[1]] {
			return "BEGIN"
		}
	case "start":
		if next(1) == "transaction" {
			return "START TRANSACTION"
		}
	case "commit", "abort":
		return strings.ToUpper(f[0])
	case "end":
		if len(f) == 1 || f[1] == "transaction" || f[1] == "work" {
			return "END"
		}
	case "rollback":
		if next(1) != "to" && next(2) != "to" {
			return "ROLLBACK"
		}
	}
	return ""
}

// connScoped reports whether the statement of words f (see words) sets or
// depends on per-connection state, so
// running it on one pooled connection and the step's next statement on another
// would change what that statement does: PRAGMA, ATTACH/DETACH, SET, USE, and
// transaction control. For a statement that may be part of a trigger,
// procedure or function body (inBody), only PRAGMA, ATTACH and DETACH count,
// as SQLite allows none of them in a trigger body.
func connScoped(f []string, inBody bool) bool {
	if len(f) == 0 {
		return false
	}
	switch f[0] {
	case "pragma", "attach", "detach":
		return true
	case "set", "use":
		return !inBody
	}
	return !inBody && txControl(f) != ""
}

// errSkipStep aborts a step transaction whose ledger another runner moved.
var errSkipStep = errors.New("migrate: step already handled by another runner")

// runDirect runs a step without a transaction of its own, under the dirty-flag
// protocol: mark the ledger dirty, run the statements, record the new version
// clean. A failure leaves the ledger dirty at the higher of the two versions.
// It returns what runStep does. The mark is set only on a ledger that is clean and at
// version from, in one statement, so of several runners that read the same version one runs
// the step, and a step that another is running or has run meanwhile isn't run again.
//
// Every statement of the step runs on one connection, so connection-scoped
// state such as a SQLite PRAGMA foreign_keys=OFF before a table rebuild
// reaches the statements after it: on a *liteorm.DB the step is pinned to one
// connection of the pool (checkStep has already refused a connection-scoped
// step on a backend that cannot pin), and any other session is used as is.
func (m *Migrator) runDirect(ctx context.Context, from, to uint64, body string) (seen uint64, ran bool, err error) {
	run := func(sess liteorm.Session) error {
		marked, err := m.markStep(ctx, sess, from, max(from, to))
		if err != nil {
			return err
		}
		if !marked {
			seen, err = m.movedTo(ctx, sess, from)
			return err
		}
		seen, ran = from, true
		for _, stmt := range splitStatements(body, m.syntax()) {
			if _, err := sess.Exec(ctx, stmt); err != nil {
				return err // leaves the ledger dirty
			}
		}
		return m.setVersion(ctx, sess, to)
	}
	if db, ok := m.sess.(*liteorm.DB); ok && canPin(db) {
		err = db.RunPinned(ctx, func(conn *liteorm.DB) error {
			err := run(conn)
			if err != nil && ran {
				return pinned.Discard(err) // with whatever the statements before it set
			}
			return err
		})
	} else {
		err = run(m.sess)
	}
	return seen, ran && err == nil, err
}

// movedTo returns the version of a ledger that was not clean and at version from a moment
// ago, for a step that another runner has moved it past. A ledger that is dirty is a
// [DirtyError].
func (m *Migrator) movedTo(ctx context.Context, sess liteorm.Session, from uint64) (uint64, error) {
	v, flag, found, err := m.findLedger(ctx, sess)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, fmt.Errorf("ledger table %q has no row", m.table)
	}
	dirty, err := toBool(flag)
	switch {
	case err != nil:
		return 0, fmt.Errorf("column %q of ledger table %q: %w", ledgerDirty, m.table, err)
	case dirty:
		return 0, &DirtyError{Version: v}
	case v == from:
		return 0, fmt.Errorf("another runner is changing ledger table %q", m.table)
	}
	return v, nil
}

// canPin reports whether db's backend can run work on one connection.
func canPin(db *liteorm.DB) bool {
	_, ok := db.Querier().(liteorm.ConnPinner)
	return ok
}

// markDirty sets the dirty flag on a clean ledger row and reports whether it
// did: false means the row was already dirty, missing, or passed over (see ledgerTries).
func (m *Migrator) markDirty(ctx context.Context, sess liteorm.Session) (bool, error) {
	n, err := m.updateLedger(ctx, sess, []sqlgen.SetClause{{Column: ledgerDirty, Arg: true}}, m.ledgerIs(ledgerDirty, false))
	return n > 0, err
}

// markStep marks a clean ledger at version from as dirty at version to and reports whether
// it did: false means the row was dirty, at another version, or missing.
func (m *Migrator) markStep(ctx context.Context, sess liteorm.Session, from, to uint64) (bool, error) {
	set := []sqlgen.SetClause{{Column: ledgerVersion, Arg: int64(to)}, {Column: ledgerDirty, Arg: true}}
	n, err := m.updateLedger(ctx, sess, set, m.ledgerIs(ledgerVersion, int64(from)), m.ledgerIs(ledgerDirty, false))
	return n > 0, err
}

// setVersion sets the ledger to version, clean.
func (m *Migrator) setVersion(ctx context.Context, sess liteorm.Session, version uint64) error {
	_, err := m.updateLedger(ctx, sess, []sqlgen.SetClause{{Column: ledgerVersion, Arg: int64(version)}, {Column: ledgerDirty, Arg: false}})
	return err
}

// ledgerIs is the condition that a column of the ledger holds v.
func (m *Migrator) ledgerIs(column string, v any) sqlgen.Expr {
	return sqlgen.Expr{SQL: m.qi(column) + " = ?", Args: []any{v}}
}

// updateLedger writes the ledger row if it meets every condition of where, and returns how
// many rows it changed.
func (m *Migrator) updateLedger(ctx context.Context, sess liteorm.Session, set []sqlgen.SetClause, where ...sqlgen.Expr) (int64, error) {
	up := sqlgen.Update{Table: m.table, Set: set, Where: where}
	q, args, err := up.Build(sess.Dialect())
	if err != nil {
		return 0, err
	}
	res, err := sess.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// ensureLedger creates the ledger table if it does not exist and seeds its row
// if it has none (including a table left empty by a crash between creating and
// seeding it). It is safe against concurrent runners on a fresh database:
// creation is idempotent (CREATE TABLE IF NOT EXISTS, or a tolerated "already
// exists" where the dialect lacks that form), the row is seeded only into an
// empty table, and on a transactional-DDL dialect creation and seeding commit
// together so no runner ever observes an empty ledger.
func (m *Migrator) ensureLedger(ctx context.Context) error {
	exists, err := tableExists(ctx, m.sess, m.table)
	if err != nil {
		return err
	}
	if exists {
		if _, _, found, err := m.readLedger(ctx, m.sess); err != nil || found {
			return err
		}
	}
	db, ok := m.sess.(*liteorm.DB)
	if ok && !exists && !m.sess.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
		// The table can't be rolled back, so it comes first, and the row is in a
		// transaction that is run again after a deadlock with another runner's.
		err = m.createLedgerTable(ctx, m.sess)
		exists = true
	}
	switch {
	case err != nil:
	case ok:
		err = liteorm.TransactionRetry(ctx, db, m.retry, func(tx *liteorm.Tx) error { return m.createLedger(ctx, tx, !exists) })
	default:
		err = m.createLedger(ctx, m.sess, !exists)
	}
	if err == nil {
		return nil
	}
	// A concurrent runner may have created and seeded the ledger first.
	if _, _, found, rerr := m.readLedger(ctx, m.sess); rerr == nil && found {
		return nil
	}
	return err
}

// createLedgerTable runs the ledger DDL.
func (m *Migrator) createLedgerTable(ctx context.Context, sess liteorm.Session) error {
	d := sess.Dialect()
	versionType := d.ColumnType(&dialect.Field{GoType: "int64"})
	boolType := d.ColumnType(&dialect.Field{GoType: "bool"})
	ddl := "CREATE TABLE "
	if sqlgen.SchemaRules(d).CreateTableIfNotExists {
		ddl += "IF NOT EXISTS "
	}
	ddl += m.qi(m.table) + " (" + ledgerVersion + " " + versionType + " NOT NULL, " + ledgerDirty + " " + boolType + " NOT NULL)"
	_, err := sess.Exec(ctx, ddl)
	return err
}

// createLedger runs the ledger DDL when create is set, then seeds the single
// (0, clean) row if the table is empty, through sess.
func (m *Migrator) createLedger(ctx context.Context, sess liteorm.Session, create bool) error {
	d := sess.Dialect()
	if _, inTx := sess.(*liteorm.Tx); !create && inTx {
		// The table exists but has no row. Row locks can't guard an insert into
		// an empty table, so where the dialect needs it take a table lock first:
		// concurrent runners then queue here and the seed below sees the row a
		// predecessor committed.
		if l, ok := d.(dialect.TableLocker); ok {
			if _, err := sess.Exec(ctx, l.LockTableSQL(m.table, dialect.LockBlockWriters)); err != nil {
				return err
			}
		}
	}
	if create {
		if err := m.createLedgerTable(ctx, sess); err != nil {
			return err
		}
	}
	// INSERT … SELECT from a one-row derived table guarded by NOT EXISTS: portable
	// across the four dialects (MySQL rejects a FROM-less SELECT with WHERE).
	seed := []byte("INSERT INTO " + m.qi(m.table) + " (" + ledgerVersion + ", " + ledgerDirty + ") SELECT ")
	seed = d.AppendPlaceholder(seed, 1)
	seed = append(seed, ", "...)
	seed = d.AppendPlaceholder(seed, 2)
	seed = append(seed, " FROM (SELECT 1 AS one) seed WHERE NOT EXISTS (SELECT 1 FROM "+m.qi(m.table)+")"...)
	_, err := sess.Exec(ctx, string(seed), int64(0), false)
	return err
}

// toBool reads the dirty flag as a driver returns it: a boolean, an integer, a
// raw bit, or the text of either. Any other value is an error, because taking
// it for "clean" would run migrations on a database that may need repair.
func toBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case []byte:
		if len(x) == 1 && x[0] <= 1 { // a BIT(1) column
			return x[0] == 1, nil
		}
		return parseFlag(string(x))
	case string:
		return parseFlag(x)
	}
	switch rv := reflect.ValueOf(v); {
	case rv.CanInt():
		return rv.Int() != 0, nil
	case rv.CanUint():
		return rv.Uint() != 0, nil
	}
	return false, fmt.Errorf("cannot read %v (%T) as a boolean", v, v)
}

func parseFlag(s string) (bool, error) {
	b, err := strconv.ParseBool(s)
	if err != nil {
		return false, fmt.Errorf("cannot read %q as a boolean", s)
	}
	return b, nil
}
