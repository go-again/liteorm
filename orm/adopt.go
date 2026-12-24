package orm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// PreviousTableNamer is implemented by a model whose table was known under other
// names before (a TableName edit, or a switch of naming strategy). AutoMigrate and
// AutoMigrateAll adopt the one previous table that still exists by renaming it to
// the model's current table, so its rows, keys, autoincrement sequence and the
// foreign keys other tables hold against it carry over. See WithPreviousTableNames
// for the exact rules.
//
//	func (Snippet) PreviousTableNames() []string { return []string{"alb_snippets"} }
type PreviousTableNamer interface {
	PreviousTableNames() []string
}

// WithPreviousTableNames names tables that held T's rows before its table was
// renamed. Before creating or syncing T's table, AutoMigrate looks for them among
// the base tables of the connected schema and adopts the one that exists by
// renaming it to T's current table:
//
//   - no previous table exists: nothing happens;
//   - a previous table exists and the current one doesn't: the previous table is
//     renamed to the current name (rows, ids, the autoincrement sequence and
//     foreign keys in other tables follow it);
//   - both exist and the current one is empty: the empty current table is dropped
//     and the previous one is renamed in its place;
//   - both exist and the current one has rows: an error saying which tables hold
//     rows — tables are never merged, even when the previous one is empty;
//   - more than one previous table exists: an error naming them.
//
// Errors in these checks are raised before anything changes. The changes
// themselves run in one transaction on a dialect with transactional DDL (SQLite,
// Postgres, SQL Server): the transaction first takes a write lock (SQLite's
// database lock, with a statement that touches no table; on Postgres and SQL
// Server a lock that blocks all access to each table involved, ACCESS EXCLUSIVE
// and TABLOCKX respectively; SQL Server readers that use row versioning still
// read the last committed rows until the rename), then checks the state again
// under it, so concurrent processes adopting the same table serialise and the
// later one finds nothing left to do, and a failure part way rolls every change
// back. When the check under table locks needs a table that wasn't locked, the
// attempt is rolled back and planned again, at most three times before an error
// matching ErrAdoptionContended.
// MySQL commits each DDL statement implicitly, so a failure part way leaves the
// earlier statements applied there (re-running then finishes the adoption), and a
// rename commits any transaction the caller has open. The lock AutoMigrate takes
// for its other changes makes concurrent AutoMigrate calls serialise, but doesn't
// keep out a session that writes to the empty current table meanwhile.
//
// Dropping an empty current table fails on Postgres, MySQL and SQL Server while a
// table that isn't being dropped holds a foreign key to it, or when empty current
// tables reference each other in a cycle; the error names the referencing tables.
//
// The names merge with those returned by the model's PreviousTableNames method
// (when it has one). A name equal to the current table, or repeated, is skipped —
// compared ignoring case on SQLite and SQL Server, whose table names are case
// insensitive. Adoption refuses, before touching anything, while orm.LOB content
// stores or search sidecars exist under the previous or the current table's name
// (both are named after the table, so the rename would orphan them; drop sidecars
// with DropSearchIndexes), and for a model with a polymorphic relation whose type
// value defaults to the table name while child rows still carry the previous name
// (pin it with `polymorphicValue:<previous name>` on the relation). It also refuses
// a table MySQL would not rename because of a foreign key (see AutoMigrate). Once the
// rename has happened the previous table no longer exists, so later runs are a
// no-op and the option can stay in place.
func WithPreviousTableNames(names ...string) MigrateOption {
	return func(c *migrateConfig) {
		for _, n := range names {
			if strings.TrimSpace(n) == "" {
				c.recordOptErr(fmt.Errorf("orm: WithPreviousTableNames: empty table name"))
				return
			}
		}
		c.previousTables = append(c.previousTables, names...)
	}
}

// adoptTarget is one model to consider for adoption, with any per-call previous
// names on top of its PreviousTableNames method.
type adoptTarget struct {
	s     *Schema
	extra []string
}

// adoption is one planned rename of a previous table onto a model's table.
type adoption struct {
	from, to    string
	dropCurrent bool // the current table exists and is empty: drop it first
}

// adoptPreviousTable adopts the previous table of one model (AutoMigrate[T]).
func adoptPreviousTable(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) error {
	return adopt(ctx, sess, []adoptTarget{{s: s, extra: cfg.previousTables}})
}

// adoptPreviousTables adopts the previous tables of a set of models
// (AutoMigrateAll), as one unit and before any table is created.
func adoptPreviousTables(ctx context.Context, sess liteorm.Session, schemas []*Schema) error {
	targets := make([]adoptTarget, len(schemas))
	for i, s := range schemas {
		targets[i] = adoptTarget{s: s}
	}
	return adopt(ctx, sess, targets)
}

// adoptAttempts bounds how often adopt plans again when the tables it has to
// lock change between planning and locking.
const adoptAttempts = 3

// ErrAdoptionContended is returned by AutoMigrate and AutoMigrateAll when they
// give up adopting previous tables because other sessions kept creating or
// dropping the tables the adoption has to lock, so every plan went stale before
// it could be applied. Every attempt was rolled back, so nothing changed: run
// AutoMigrate again once the concurrent schema changes have finished.
var ErrAdoptionContended = errors.New("orm: adopt previous tables: the tables to lock kept changing as other sessions created or dropped them")

// adopt plans the adoptions for targets and applies them. On a dialect with
// transactional DDL and a lock statement, and a session that can open a
// transaction (or a savepoint), the apply runs in one: take the write lock, plan
// again under it (another process may have adopted meanwhile), drop the empty
// current tables children-first, then rename — so the work is all-or-nothing and
// concurrent adopters serialise. Otherwise the plan is made again and applied
// under the schema-change lock, which only other AutoMigrate calls respect.
func adopt(ctx context.Context, sess liteorm.Session, targets []adoptTarget) error {
	d := sess.Dialect()
	b, canBegin := sess.(interface {
		Begin(context.Context) (*liteorm.BoundTx, error)
	})
	_, lockDB := d.(dialect.DatabaseLocker)
	_, lockTables := d.(dialect.TableLocker)
	locked := canBegin && d.Features().Has(dialect.FeatTransactionalDDL) && (lockDB || lockTables)
	var stale error
	for attempt := 0; ; attempt++ {
		// After the last attempt this plans once more, without locking, to tell a
		// failed lock from a table that changed.
		plans, err := planUnlocked(ctx, sess, targets)
		if err != nil || len(plans) == 0 {
			return err
		}
		if !locked {
			return withSchemaLock(ctx, sess, func(sess liteorm.Session) error {
				plans, err := planAdoptions(ctx, sess, targets)
				if err != nil {
					return err
				}
				return execAdoptions(ctx, sess, plans)
			})
		}
		var le *adoptLockError
		if errors.As(stale, &le) && slices.Contains(lockOrder(plans), le.table) {
			// The table is still needed, so it didn't vanish: the lock failed for a
			// reason of its own (a timeout, a deadlock, a permission).
			return fmt.Errorf("orm: adopt previous tables: %w", le)
		}
		if attempt == adoptAttempts {
			return fmt.Errorf("%w (%d attempts, the last: %w); run AutoMigrate again once concurrent schema changes have finished", ErrAdoptionContended, adoptAttempts, stale)
		}
		if stale, err = adoptLocked(ctx, b, targets, plans); err != nil || stale == nil {
			return err
		}
	}
}

// planUnlocked is planAdoptions without a lock on the tables it reads: another
// session may rename or drop one between its being listed and being read, so a
// failure is planned again once, from what the catalog says then. In a caller's
// transaction, which the failure may have ended, it is returned as it is.
func planUnlocked(ctx context.Context, sess liteorm.Session, targets []adoptTarget) ([]*adoption, error) {
	plans, err := planAdoptions(ctx, sess, targets)
	if _, onDB := sess.(*liteorm.DB); err != nil && onDB {
		return planAdoptions(ctx, sess, targets)
	}
	return plans, err
}

// adoptLocked runs one locked apply attempt in a transaction from b. A non-nil
// stale means the attempt was rolled back because the tables to lock changed
// since plans was made (a planned table vanished, or the plan under the lock
// needs a table that isn't locked); the caller plans again.
func adoptLocked(ctx context.Context, b interface {
	Begin(context.Context) (*liteorm.BoundTx, error)
}, targets []adoptTarget, plans []*adoption) (stale, err error) {
	tx, err := b.Begin(ctx)
	if err != nil {
		return nil, err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback(ctx)
		}
	}()
	d := tx.Dialect()
	// ORDERING INVARIANT: the lock is taken by the first statements of the
	// transaction and the state is read only after them, so a concurrent adopter
	// or writer waits here and this plan then sees what it committed. Reading
	// first instead would let two adopters act on the same stale plan (the later
	// one dropping the table the earlier one just adopted, or a row just written to
	// the empty current table), and on SQLite would turn the later write into an
	// immediate SQLITE_BUSY.
	var lockedTables *tableSet // nil: the whole database is locked
	if l, ok := d.(dialect.DatabaseLocker); ok {
		if _, err := tx.ExecContext(ctx, l.LockDatabaseSQL()); err != nil {
			return nil, fmt.Errorf("orm: adopt previous tables: take the write lock: %w", err)
		}
	} else {
		l := d.(dialect.TableLocker)
		lockedTables = &tableSet{names: lockOrder(plans), fold: foldsTableNames(d)}
		for _, t := range lockedTables.names {
			if _, err := tx.ExecContext(ctx, l.LockTableSQL(t, dialect.LockBlockAll)); err != nil {
				// Typically the table vanished: another process adopted it while this
				// one waited. Planning again tells.
				return &adoptLockError{table: t, err: err}, nil
			}
		}
	}
	plans, err = planAdoptions(ctx, tx, targets)
	if err != nil {
		return nil, err
	}
	if lockedTables != nil {
		for _, t := range lockOrder(plans) {
			if !lockedTables.has(t) {
				return fmt.Errorf("%q appeared and must be locked too", t), nil
			}
		}
	}
	if err := execAdoptions(ctx, tx, plans); err != nil {
		return nil, err
	}
	done = true
	return nil, tx.Commit(ctx)
}

// adoptLockError is a failed table lock. adopt plans again after one: when the
// table is no longer needed (another process adopted it meanwhile) the attempt is
// retried, otherwise the error is returned.
type adoptLockError struct {
	table string
	err   error
}

func (e *adoptLockError) Error() string { return fmt.Sprintf("lock %q: %v", e.table, e.err) }
func (e *adoptLockError) Unwrap() error { return e.err }

// lockOrder lists the tables an apply phase locks on a dialect with table locks —
// every previous table and every current table it drops — in a fixed order, so
// concurrent adopters can't deadlock.
func lockOrder(plans []*adoption) []string {
	var out []string
	for _, a := range plans {
		out = append(out, a.from)
		if a.dropCurrent {
			out = append(out, a.to)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// planAdoptions decides, without changing anything, which previous tables the
// targets adopt. It returns an error for every state that has no single safe
// answer, including plans that conflict with each other.
func planAdoptions(ctx context.Context, sess liteorm.Session, targets []adoptTarget) ([]*adoption, error) {
	d := sess.Dialect()
	fold := foldsTableNames(d)
	cands := make([][]string, len(targets))
	declared := false
	for i, t := range targets {
		c, err := previousTableCandidates(t.s, t.extra, fold)
		if err != nil {
			return nil, err
		}
		cands[i], declared = c, declared || len(c) > 0
	}
	if !declared {
		return nil, nil
	}
	if _, ok := d.(dialect.TableLister); !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: cannot adopt previous tables: dialect %q cannot list tables", d.Name()))
	}
	names, err := schemaTables(ctx, sess)
	if err != nil {
		return nil, err
	}
	tables := tableSet{names: names, fold: fold}
	current := tableSet{fold: fold}
	for _, t := range targets {
		current.names = append(current.names, t.s.Table)
	}
	var plans []*adoption
	claimed := map[string]string{} // previous table (folded) -> adopting table
	for i, t := range targets {
		a, err := planAdoption(ctx, sess, t.s, cands[i], tables)
		if err != nil {
			return nil, err
		}
		if a == nil {
			continue
		}
		key := tables.key(a.from)
		if other, dup := claimed[key]; dup {
			return nil, fmt.Errorf("orm: cannot adopt %q: it is declared as a previous table of both %q and %q; only one model can adopt it", a.from, other, a.to)
		}
		if current.has(a.from) {
			return nil, fmt.Errorf("orm: cannot adopt %q as %q: %q is also the current table of another model in this call", a.from, a.to, a.from)
		}
		claimed[key] = a.to
		plans = append(plans, a)
	}
	return plans, nil
}

// previousTableCandidates merges the model's PreviousTableNames with the per-call
// names (method first), without repeats and without the current table.
func previousTableCandidates(s *Schema, extra []string, fold bool) ([]string, error) {
	var names []string
	if pn, ok := reflect.TypeAssert[PreviousTableNamer](reflect.New(s.Type)); ok {
		names = append(names, pn.PreviousTableNames()...)
	}
	names = append(names, extra...)
	seen := tableSet{names: []string{s.Table}, fold: fold}
	var out []string
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			return nil, fmt.Errorf("orm: cannot adopt a previous table for %q: empty previous table name", s.Table)
		}
		if seen.has(n) {
			continue
		}
		seen.names = append(seen.names, n)
		out = append(out, n)
	}
	return out, nil
}

// planAdoption plans the adoption for one model given its candidates and the
// base tables of the connected schema; nil means nothing to adopt.
func planAdoption(ctx context.Context, sess liteorm.Session, s *Schema, candidates []string, tables tableSet) (*adoption, error) {
	var present []string
	for _, n := range candidates {
		if tables.has(n) {
			present = append(present, n)
		}
	}
	switch {
	case len(present) == 0:
		return nil, nil
	case len(present) > 1:
		return nil, fmt.Errorf("orm: cannot adopt a previous table for %q: several exist (%s); keep the one holding the data and drop or rename the others", s.Table, strings.Join(present, ", "))
	}
	a := &adoption{from: present[0], to: s.Table}
	d := sess.Dialect()
	if _, ok := d.(dialect.TableRenamer); !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: cannot adopt %q as %q: dialect %q cannot rename tables", a.from, a.to, d.Name()))
	}
	if tables.has(a.to) {
		curRows, err := hasRows(ctx, sess, a.to, nil)
		if err != nil {
			return nil, err
		}
		if curRows {
			prevRows, err := hasRows(ctx, sess, a.from, nil)
			if err != nil {
				return nil, err
			}
			if !prevRows {
				return nil, fmt.Errorf("orm: cannot adopt %q as %q: %q already has rows and the previous table %q is empty; drop the empty %q, or remove it from the model's previous table names", a.from, a.to, a.to, a.from, a.from)
			}
			return nil, fmt.Errorf("orm: cannot adopt %q as %q: both tables have rows and are never merged; move the rows you want into one of them and drop the other", a.from, a.to)
		}
		a.dropCurrent = true
	}
	if err := adoptionBlockers(ctx, sess, s, a, tables); err != nil {
		return nil, err
	}
	return a, nil
}

// adoptionBlockers reports why renaming a.from to a.to would lose track of data
// keyed by the table name, or nil when the rename is safe.
func adoptionBlockers(ctx context.Context, sess liteorm.Session, s *Schema, a *adoption, tables tableSet) error {
	if stores := existingLOBStores(s, a, tables); len(stores) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: orm.LOB content stores named after the table exist (%s); a rename would orphan them, so rename the table and its stores with a reviewable migration", a.from, a.to, strings.Join(stores, ", "))
	}
	if sidecars := existingSidecars(s, a, tables); len(sidecars) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: search sidecar tables bound to the table name exist (%s); drop them with orm.DropSearchIndexes (called with the model as declared under the table name they belong to), then AutoMigrate adopts the table and provisions the sidecars again (they start empty: re-index the existing rows)", a.from, a.to, strings.Join(sidecars, ", "))
	}
	// The table must also be one AutoMigrate can sync once adopted: a column
	// the model names under the other naming strategy would fail that sync with
	// the table already renamed.
	var cols []ColumnInfo
	if _, ok := sess.Dialect().(dialect.Introspector); ok {
		var err error
		if cols, err = IntrospectColumns(ctx, sess, a.from); err != nil {
			return err
		}
	}
	have := make(map[string]bool, len(cols))
	for _, c := range cols {
		have[strings.ToLower(c.Name)] = true
	}
	claimed := modelColumns(s)
	for _, f := range s.Fields {
		if live, ok := namingVariant(f, have, claimed); ok {
			return fmt.Errorf("orm: cannot adopt %q as %q: %w", a.from, a.to, namingCollisionError(a.from, f, live))
		}
	}
	// A server that refuses to change the table refuses to rename it too, after an
	// empty current table was dropped where DDL is not transactional.
	refs, err := readReferencedIndexes(ctx, sess, a.from)
	if err != nil {
		return err
	}
	if fks := refs.blocking([]*indexSpec{nil}); len(fks) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: %s", a.from, a.to, blockedBy(fks))
	}
	for _, n := range slices.Sorted(maps.Keys(s.Relations)) {
		rel := s.Relations[n]
		if rel.PolymorphicType == "" || rel.PolymorphicValue != s.Table {
			continue
		}
		target := scan.TableNameOf(rel.Target)
		if !tables.has(target) {
			continue
		}
		where := []sqlgen.Expr{{SQL: string(sess.Dialect().QuoteIdent(nil, rel.PolymorphicType)) + " = ?", Args: []any{a.from}}}
		stale, err := hasRows(ctx, sess, target, where)
		if err != nil {
			return err
		}
		if stale {
			return fmt.Errorf("orm: cannot adopt %q as %q: rows in %q still have %s = %q, which relation %s would no longer match; add polymorphicValue:%s to its tag", a.from, a.to, target, rel.PolymorphicType, a.from, n, a.from)
		}
	}
	return nil
}

// lobStoreTables names the tables the object store behind a LOB field keeps its
// data in, for a store named store (see LOBStoreName); dialect/sqlite/lob
// provisions exactly these.
func lobStoreTables(store string) []string {
	return []string{store + "_objects", store + "_blocks", store + "_chunks", store + "_versions"}
}

// existingLOBStores lists the tables of the model's LOB content stores that exist
// under the previous table's name or the current one's. A store of the previous
// table stays bound to that name through a rename; one of an empty current table
// would survive its drop. With no store on either side the rename orphans nothing.
func existingLOBStores(s *Schema, a *adoption, tables tableSet) []string {
	var out []string
	for _, f := range s.LOBFields {
		for _, store := range []string{LOBStoreName(a.from, f.Column), LOBStoreName(a.to, f.Column)} {
			for _, n := range lobStoreTables(store) {
				if tables.has(n) && !slices.Contains(out, n) {
					out = append(out, n)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// existingSidecars lists the model's search sidecar tables that exist under the
// previous table's name or the current one's. A sidecar of the previous table
// stays bound to that name through a rename; one of an empty current table would
// survive its drop and then miss every adopted row.
func existingSidecars(s *Schema, a *adoption, tables tableSet) []string {
	var out []string
	for _, ix := range s.SearchIndexes {
		names := []string{ix.Name}
		for _, suffix := range []string{"_fts", "_vec"} {
			if ix.Name == s.Table+suffix { // a defaulted name follows the table
				names = append(names, a.from+suffix)
			}
		}
		for _, n := range names {
			if tables.has(n) && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// execAdoptions drops the empty current tables (referencing tables before the
// tables they reference, so foreign keys between them never block a drop), then
// renames every previous table. It is the apply phase, run in the caller's
// transaction when there is one.
func execAdoptions(ctx context.Context, sess liteorm.Session, plans []*adoption) error {
	d := sess.Dialect()
	fold := foldsTableNames(d)
	var pending []string
	for _, a := range slices.Backward(plans) { // AutoMigrateAll lists referenced tables first
		if a.dropCurrent {
			pending = append(pending, a.to)
		}
	}
	refs := func(string) []string { return nil }
	if len(pending) > 0 {
		fks, err := IntrospectForeignKeys(ctx, sess)
		if err != nil {
			return err
		}
		refs = referencingTables(fks, fold)
	}
	dropped := tableSet{fold: fold}
	for _, t := range dropOrder(pending, refs, fold) {
		if _, err := sess.ExecContext(ctx, "DROP TABLE "+string(d.QuoteIdent(nil, t))); err != nil {
			var still []string
			for _, r := range refs(t) {
				if !dropped.has(r) {
					still = append(still, r)
				}
			}
			if len(still) > 0 {
				return fmt.Errorf("orm: adopt previous tables: drop empty %q: %w; foreign keys in %s still reference it (a table that is not being adopted, or empty current tables that reference each other in a cycle): drop those constraints or tables, then run AutoMigrate again", t, err, strings.Join(still, ", "))
			}
			return fmt.Errorf("orm: adopt previous tables: drop empty %q: %w", t, err)
		}
		dropped.names = append(dropped.names, t)
	}
	for _, a := range plans {
		if _, err := sess.ExecContext(ctx, d.(dialect.TableRenamer).RenameTableSQL(a.from, a.to)); err != nil {
			return fmt.Errorf("orm: adopt previous tables: rename %q to %q: %w", a.from, a.to, err)
		}
	}
	return nil
}

// referencingTables returns a lookup of the tables, other than t itself, that
// hold a foreign key to t, in sorted order, matching names under the dialect's
// case rules.
func referencingTables(fks map[string][]ForeignKey, fold bool) func(t string) []string {
	return func(t string) []string {
		target := tableSet{names: []string{t}, fold: fold}
		var out []string
		for tbl, list := range fks {
			if target.has(tbl) {
				continue
			}
			if slices.ContainsFunc(list, func(fk ForeignKey) bool { return target.has(fk.RefTable) }) {
				out = append(out, tbl)
			}
		}
		slices.Sort(out)
		return out
	}
}

// dropOrder orders the empty current tables to drop so that a table referencing
// another one in the set is dropped first, keeping the given order otherwise. A
// cycle keeps the remaining tables in that order; the first drop then fails on
// a dialect that enforces the reference.
func dropOrder(pending []string, refs func(string) []string, fold bool) []string {
	pending = slices.Clone(pending)
	var out []string
	for len(pending) > 0 {
		among := tableSet{names: pending, fold: fold}
		// The first table nothing pending references; on a cycle, which no
		// order avoids, the first table.
		i := max(0, slices.IndexFunc(pending, func(t string) bool {
			return !slices.ContainsFunc(refs(t), among.has)
		}))
		out = append(out, pending[i])
		pending = slices.Delete(pending, i, i+1)
	}
	return out
}

// schemaTables lists the base tables an unqualified name can adopt: those of the
// connected schema. TablesQuery already lists only those, except where the dialect
// offers a narrower dialect.SchemaTableLister (SQL Server).
func schemaTables(ctx context.Context, sess liteorm.Session) ([]string, error) {
	sl, ok := sess.Dialect().(dialect.SchemaTableLister)
	if !ok {
		return IntrospectTables(ctx, sess)
	}
	rows, err := sess.QueryContext(ctx, sl.SchemaTablesQuery())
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

// tableSet is a list of table names matched exactly, or ignoring case when the
// dialect's table names are case insensitive.
type tableSet struct {
	names []string
	fold  bool
}

func (t tableSet) key(n string) string {
	if t.fold {
		return strings.ToLower(n)
	}
	return n
}

func (t tableSet) has(n string) bool {
	return slices.ContainsFunc(t.names, func(m string) bool { return t.key(m) == t.key(n) })
}

// foldsTableNames reports whether the dialect resolves table names ignoring case
// ([dialect.FeatCaseInsensitiveTableNames]).
func foldsTableNames(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatCaseInsensitiveTableNames)
}

// hasRows reports whether table has at least one row matching where (all rows
// when where is empty), reading at most one.
func hasRows(ctx context.Context, sess liteorm.Session, table string, where []sqlgen.Expr) (bool, error) {
	q, args, err := sqlgen.Select{Table: table, Projection: []string{"1"}, Where: where, Limit: 1, HasLimit: true}.Build(sess.Dialect())
	if err != nil {
		return false, err
	}
	rows, err := sess.QueryContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	found := rows.Next()
	return found, rows.Err()
}
