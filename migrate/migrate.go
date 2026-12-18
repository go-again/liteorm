// Package migrate is liteorm's thin, driver-free migration runner. It applies
// ordered migrations against any liteorm.Session, tracking state in a single-row
// (version, dirty) ledger table (the golang-migrate model) created dialect-aware
// so it works on SQLite/Postgres/MySQL/MSSQL. It does NOT generate DDL — that is
// orm.AutoMigrate / orm.GenerateMigration; this runs the SQL you (or the
// generator) wrote. [Load] reads three on-disk formats.
//
// # Transactional steps
//
// On a dialect whose DDL is transactional (SQLite, Postgres, SQL Server) and a
// [Migrator] built on a *liteorm.DB, each step runs in its own transaction: the
// step's statements and its ledger update commit together, and a failure rolls
// both back, leaving the ledger clean at the previous version with none of the
// step's statements applied. The same transaction serialises concurrent runners
// (several processes booting against one database): each takes the ledger's
// write lock first, re-reads the version, and skips a step another runner has
// already applied, so every version is applied exactly once.
//
// A step marked no-transaction ([Migration.UpNoTx] / [Migration.DownNoTx], or the
// -- liteorm:no-transaction file directive; see [Load]) runs its statements
// directly instead, for SQL that cannot run inside a transaction such as
// Postgres CREATE INDEX CONCURRENTLY or SQLite PRAGMA foreign_keys (a silent
// no-op inside one). Such a step, and every step on MySQL (which commits
// implicitly on DDL), keeps the dirty-flag protocol: the ledger is marked dirty
// before the statements run and cleared after, so a failure leaves it dirty and
// later runs refuse with [DirtyError] until the schema is repaired and [Migrator.Force]
// is called.
//
// # Caller-owned transaction
//
// A [Migrator] built on a *liteorm.BoundTx runs every step inline in that
// transaction and never commits or rolls back itself: the caller owns the
// outcome. Committing applies the run; rolling back (for example after Up
// returned an error) leaves the schema and the ledger as they were, including a
// ledger created by that run. Serialising concurrent runners is then the
// caller's concern.
package migrate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// Migration is one versioned step. Down may be empty (irreversible).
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
}

// Status is a migration plus whether it has been applied.
type Status struct {
	Version uint64
	Name    string
	Applied bool
}

// DirtyError is returned when the ledger is dirty (a previous migration failed
// part-way). Resolve the database manually, then Force to the correct version.
type DirtyError struct{ Version uint64 }

func (e *DirtyError) Error() string {
	return fmt.Sprintf("migrate: database is dirty at version %d; resolve it and call Force", e.Version)
}

// Migrator applies migrations against a session.
type Migrator struct {
	sess  liteorm.Session
	table string
}

// Option configures a Migrator.
type Option func(*Migrator)

// WithTable overrides the ledger table name (default "schema_migrations").
func WithTable(name string) Option { return func(m *Migrator) { m.table = name } }

// New constructs a Migrator bound to sess.
func New(sess liteorm.Session, opts ...Option) *Migrator {
	m := &Migrator{sess: sess, table: "schema_migrations"}
	for _, o := range opts {
		o(m)
	}
	return m
}

func sortMigs(migs []Migration) {
	slices.SortFunc(migs, func(a, b Migration) int { return cmp.Compare(a.Version, b.Version) })
}

func (m *Migrator) qi(name string) string {
	return string(m.sess.Dialect().QuoteIdent(nil, name))
}

// Version returns the current applied version and whether the ledger is dirty.
// It creates the ledger table if it does not exist yet.
func (m *Migrator) Version(ctx context.Context) (uint64, bool, error) {
	if err := m.ensureLedger(ctx); err != nil {
		return 0, false, err
	}
	v, dirty, _, err := m.readLedger(ctx, m.sess)
	return v, dirty, err
}

// readLedger reads the ledger row through sess. found is false when the table
// holds no row.
func (m *Migrator) readLedger(ctx context.Context, sess liteorm.Session) (version uint64, dirty, found bool, err error) {
	rows, err := sess.QueryContext(ctx, "SELECT version, dirty FROM "+m.qi(m.table))
	if err != nil {
		return 0, false, false, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var v int64
		var dirtyRaw any
		if err := rows.Scan(&v, &dirtyRaw); err != nil {
			return 0, false, false, err
		}
		return uint64(v), toBool(dirtyRaw), true, rows.Err()
	}
	return 0, false, false, rows.Err()
}

// Up applies every pending migration in version order.
func (m *Migrator) Up(ctx context.Context, migs []Migration) (int, error) {
	return m.UpTo(ctx, migs, ^uint64(0))
}

// UpTo applies pending migrations up to and including target. It returns how
// many steps this call applied; a step another runner applied concurrently is
// skipped and not counted.
func (m *Migrator) UpTo(ctx context.Context, migs []Migration, target uint64) (int, error) {
	sortMigs(migs)
	cur, dirty, err := m.Version(ctx)
	if err != nil {
		return 0, err
	}
	if dirty {
		return 0, &DirtyError{Version: cur}
	}
	applied := 0
	for _, mig := range migs {
		if mig.Version <= cur || mig.Version > target {
			continue
		}
		seen, ran, err := m.runStep(ctx, cur, mig.Version, mig.Up, mig.UpNoTx)
		if err != nil {
			return applied, err
		}
		switch {
		case ran:
			cur = mig.Version
			applied++
		case seen >= mig.Version: // another runner already applied it
			cur = seen
		default:
			return applied, fmt.Errorf("migrate: ledger moved from version %d to %d during the run", cur, seen)
		}
	}
	return applied, nil
}

// Down rolls back the most recently applied migration (one step).
func (m *Migrator) Down(ctx context.Context, migs []Migration) error {
	sortMigs(migs)
	cur, dirty, err := m.Version(ctx)
	if err != nil {
		return err
	}
	if dirty {
		return &DirtyError{Version: cur}
	}
	for cur != 0 {
		idx := slices.IndexFunc(migs, func(x Migration) bool { return x.Version == cur })
		if idx < 0 {
			return fmt.Errorf("migrate: no migration found for current version %d", cur)
		}
		mig := migs[idx]
		if mig.Down == "" {
			return fmt.Errorf("migrate: migration %d (%s) is irreversible (no down)", mig.Version, mig.Name)
		}
		prev := uint64(0)
		if idx > 0 {
			prev = migs[idx-1].Version
		}
		seen, ran, err := m.runStep(ctx, cur, prev, mig.Down, mig.DownNoTx)
		if err != nil || ran || seen < cur {
			// Done, failed, or another runner already rolled this step back.
			return err
		}
		cur = seen // a newer step was applied concurrently: roll back the newest
	}
	return nil
}

// DownTo rolls back every migration with version greater than target.
func (m *Migrator) DownTo(ctx context.Context, migs []Migration, target uint64) error {
	for {
		cur, _, err := m.Version(ctx)
		if err != nil {
			return err
		}
		if cur <= target {
			return nil
		}
		if err := m.Down(ctx, migs); err != nil {
			return err
		}
	}
}

// Status reports each migration and whether it has been applied.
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
	return m.setVersion(ctx, m.sess, version, false)
}

// runStep moves the ledger from version from to version to by running body: an
// up step when to > from, a down step when to < from. It reports the ledger
// version it observed and whether it ran the step; a step is not run (ran is
// false, err nil) when, inside the step's transaction, the ledger no longer
// reads from because another runner moved it.
func (m *Migrator) runStep(ctx context.Context, from, to uint64, body string, noTx bool) (seen uint64, ran bool, err error) {
	db, ok := m.sess.(*liteorm.DB)
	if noTx || !ok || !m.sess.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
		return from, true, m.runDirect(ctx, from, to, body)
	}
	err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		// ORDERING INVARIANT: the first statement of the step transaction is the
		// ledger write, and the version is read only after it. The write takes the
		// database's (SQLite) or the ledger row's (Postgres, SQL Server) write lock
		// before any read, so concurrent runners queue on it and each one then reads
		// the version its predecessor committed. Reading first instead makes SQLite
		// try to upgrade a read snapshot to a write lock while another runner holds
		// it, which fails at once with SQLITE_BUSY rather than waiting.
		marked, err := m.markDirty(ctx, tx)
		if err != nil {
			return err
		}
		v, _, found, err := m.readLedger(ctx, tx)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("migrate: ledger table %q has no row", m.table)
		}
		seen = v
		if !marked { // the committed ledger was already dirty
			return &DirtyError{Version: v}
		}
		if v != from {
			return errSkipStep
		}
		for _, stmt := range splitStatements(body) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return m.setVersion(ctx, tx, to, false)
	})
	if errors.Is(err, errSkipStep) {
		return seen, false, nil
	}
	return seen, err == nil, err
}

// errSkipStep aborts a step transaction whose ledger another runner moved.
var errSkipStep = errors.New("migrate: step already handled by another runner")

// runDirect runs a step without a transaction of its own, under the dirty-flag
// protocol: mark the ledger dirty, run the statements, record the new version
// clean. A failure leaves the ledger dirty at the higher of the two versions.
func (m *Migrator) runDirect(ctx context.Context, from, to uint64, body string) error {
	if err := m.setVersion(ctx, m.sess, max(from, to), true); err != nil {
		return err
	}
	for _, stmt := range splitStatements(body) {
		if _, err := m.sess.ExecContext(ctx, stmt); err != nil {
			return err // leaves the ledger dirty
		}
	}
	return m.setVersion(ctx, m.sess, to, false)
}

// markDirty sets the dirty flag on a clean ledger row and reports whether it
// did: false means the row was already dirty (or missing).
func (m *Migrator) markDirty(ctx context.Context, sess liteorm.Session) (bool, error) {
	up := sqlgen.Update{
		Table: m.table,
		Set:   []sqlgen.SetClause{{Column: "dirty", Arg: true}},
		Where: []sqlgen.Expr{{SQL: m.qi("dirty") + " = ?", Args: []any{false}}},
	}
	q, args, err := up.Build(sess.Dialect())
	if err != nil {
		return false, err
	}
	res, err := sess.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	return res.RowsAffected() > 0, nil
}

func (m *Migrator) setVersion(ctx context.Context, sess liteorm.Session, version uint64, dirty bool) error {
	up := sqlgen.Update{
		Table: m.table,
		Set: []sqlgen.SetClause{
			{Column: "version", Arg: int64(version)},
			{Column: "dirty", Arg: dirty},
		},
	}
	q, args, err := up.Build(sess.Dialect())
	if err != nil {
		return err
	}
	_, err = sess.ExecContext(ctx, q, args...)
	return err
}

// ensureLedger creates and seeds the ledger table if it does not exist. It is
// safe against concurrent runners on a fresh database: creation is idempotent
// (CREATE TABLE IF NOT EXISTS, or a tolerated "already exists" where the dialect
// lacks that form), the row is seeded only into an empty table, and on a
// transactional-DDL dialect creation and seeding commit together so no runner
// ever observes an empty ledger.
func (m *Migrator) ensureLedger(ctx context.Context) error {
	exists, err := m.ledgerExists(ctx)
	if err != nil || exists {
		return err
	}
	db, ok := m.sess.(*liteorm.DB)
	if ok && m.sess.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
		err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return m.createLedger(ctx, tx) })
	} else {
		err = m.createLedger(ctx, m.sess)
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

// createLedger runs the ledger DDL and seeds its single (0, clean) row when the
// table is empty, through sess.
func (m *Migrator) createLedger(ctx context.Context, sess liteorm.Session) error {
	d := sess.Dialect()
	versionType := d.ColumnType(&dialect.Field{GoType: "int64"})
	boolType := d.ColumnType(&dialect.Field{GoType: "bool"})
	create := "CREATE TABLE "
	if d.Name() != "mssql" { // T-SQL has no CREATE TABLE IF NOT EXISTS
		create += "IF NOT EXISTS "
	}
	create += m.qi(m.table) + " (version " + versionType + " NOT NULL, dirty " + boolType + " NOT NULL)"
	if _, err := sess.ExecContext(ctx, create); err != nil {
		return err
	}
	// INSERT … SELECT from a one-row derived table guarded by NOT EXISTS: portable
	// across the four dialects (MySQL rejects a FROM-less SELECT with WHERE).
	seed := []byte("INSERT INTO " + m.qi(m.table) + " (version, dirty) SELECT ")
	seed = d.AppendPlaceholder(seed, 1)
	seed = append(seed, ", "...)
	seed = d.AppendPlaceholder(seed, 2)
	seed = append(seed, " FROM (SELECT 1 AS one) seed WHERE NOT EXISTS (SELECT 1 FROM "+m.qi(m.table)+")"...)
	_, err := sess.ExecContext(ctx, string(seed), int64(0), false)
	return err
}

func (m *Migrator) ledgerExists(ctx context.Context) (bool, error) {
	intro, ok := m.sess.Dialect().(dialect.Introspector)
	if !ok {
		return false, nil
	}
	rows, err := m.sess.QueryContext(ctx, intro.ColumnsQuery(m.table))
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	return rows.Next(), rows.Err()
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	case []byte:
		return len(x) == 1 && x[0] == '1' || string(x) == "true"
	case string:
		return x == "1" || x == "true"
	}
	return false
}
