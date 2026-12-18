package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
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
// Postgres, SQL Server): the transaction first locks the tables involved, then
// re-checks the state under the lock, so concurrent processes adopting the same
// table serialise and the later one finds nothing left to do, and a failure part
// way rolls every change back. MySQL commits each DDL statement implicitly, so
// there the drop and rename run unprotected: run AutoMigrate from one process at
// a time, and expect a failure part way to leave the earlier statements applied
// (re-running then finishes the adoption). A rename also commits any transaction
// the caller has open on MySQL.
//
// The names merge with those returned by the model's PreviousTableNames method
// (when it has one). A name equal to the current table, or repeated, is skipped —
// compared ignoring case on SQLite and SQL Server, whose table names are case
// insensitive. Adoption refuses, before touching anything, a model with orm.LOB
// fields (their content stores are named after the table and would be orphaned
// by the rename), a model whose search sidecars exist under the previous or the
// current table's name, and a model with a polymorphic relation whose type value
// defaults to the table name while child rows still carry the previous name (pin
// it with `polymorphicValue:<previous name>` on the relation). Once the rename has
// happened the previous table no longer exists, so later runs are a no-op and the
// option can stay in place.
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

// adopt plans the adoptions for targets and applies them. On a dialect with
// transactional DDL and a session that can open a transaction (or a savepoint),
// the apply runs in one: lock the tables of the plan, plan again under the lock
// (another process may have adopted meanwhile), drop the empty current tables
// children-first, then rename — so the work is all-or-nothing and concurrent
// adopters serialise. Otherwise the statements run directly.
func adopt(ctx context.Context, sess liteorm.Session, targets []adoptTarget) error {
	plans, err := planAdoptions(ctx, sess, targets)
	if err != nil || len(plans) == 0 {
		return err
	}
	d := sess.Dialect()
	locker, canLock := d.(dialect.TableLocker)
	b, canBegin := sess.(interface {
		Begin(context.Context) (*liteorm.BoundTx, error)
	})
	if !canLock || !canBegin || !d.Features().Has(dialect.FeatTransactionalDDL) {
		return execAdoptions(ctx, sess, plans)
	}
	tx, err := b.Begin(ctx)
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback(ctx)
		}
	}()
	// ORDERING INVARIANT: the locks are the first statements of the transaction and
	// the state is read only after them, so a concurrent adopter waits here and then
	// sees what its predecessor committed. Reading first instead would let two
	// adopters act on the same stale plan (the later one dropping the table the
	// earlier one just adopted), and on SQLite would turn the later write into an
	// immediate SQLITE_BUSY.
	for _, t := range lockOrder(plans) {
		if _, lockErr := tx.ExecContext(ctx, locker.LockTableSQL(t)); lockErr != nil {
			// A planned table vanished — typically another process adopted it while
			// this one waited. Plan again outside the failed transaction: nothing left
			// to do means the work was done elsewhere.
			done = true
			_ = tx.Rollback(ctx)
			again, err := planAdoptions(ctx, sess, targets)
			if err != nil {
				return err
			}
			if len(again) == 0 {
				return nil
			}
			return fmt.Errorf("orm: adopt previous tables: lock %q: %w", t, lockErr)
		}
	}
	plans, err = planAdoptions(ctx, tx, targets)
	if err != nil {
		return err
	}
	if err := execAdoptions(ctx, tx, plans); err != nil {
		return err
	}
	done = true
	return tx.Commit(ctx)
}

// lockOrder lists the tables an apply phase locks — every previous table and every
// current table it drops — in a fixed order, so concurrent adopters can't deadlock.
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
		return nil, fmt.Errorf("orm: previous table names are declared, but dialect %q cannot list tables to adopt one", d.Name())
	}
	names, err := IntrospectTables(ctx, sess)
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
			return nil, fmt.Errorf("orm: %q is declared as a previous table of both %q and %q; only one model can adopt it", a.from, other, a.to)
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
	if pn, ok := reflect.New(s.Type).Interface().(PreviousTableNamer); ok {
		names = append(names, pn.PreviousTableNames()...)
	}
	names = append(names, extra...)
	seen := tableSet{names: []string{s.Table}, fold: fold}
	var out []string
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			return nil, fmt.Errorf("orm: %s: empty previous table name", s.Table)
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
		return nil, fmt.Errorf("orm: cannot adopt %q as %q: dialect %q cannot rename tables", a.from, a.to, d.Name())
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
	if len(s.LOBFields) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: the model has orm.LOB fields, whose content stores are named after the table (e.g. %q) and would be orphaned by the rename; rename the table and its stores with a reviewable migration", a.from, a.to, LOBStoreName(a.from, s.LOBFields[0].Column))
	}
	if sidecars := existingSidecars(s, a, tables); len(sidecars) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: search sidecar tables bound to the table name exist (%s); drop them with their triggers, then AutoMigrate adopts the table and provisions the sidecars again (they start empty: re-index the existing rows)", a.from, a.to, strings.Join(sidecars, ", "))
	}
	names := make([]string, 0, len(s.Relations))
	for n := range s.Relations {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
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
	drops, err := dropOrder(ctx, sess, plans)
	if err != nil {
		return err
	}
	for _, t := range drops {
		if _, err := sess.ExecContext(ctx, "DROP TABLE "+string(d.QuoteIdent(nil, t))); err != nil {
			return fmt.Errorf("orm: adopt previous table: drop empty %q: %w", t, err)
		}
	}
	for _, a := range plans {
		if _, err := sess.ExecContext(ctx, d.(dialect.TableRenamer).RenameTableSQL(a.from, a.to)); err != nil {
			return fmt.Errorf("orm: adopt %q as %q: %w", a.from, a.to, err)
		}
	}
	return nil
}

// dropOrder orders the empty current tables to drop so that a table referencing
// another one in the set by foreign key is dropped first. It starts from the
// reverse of the plan order (AutoMigrateAll lists referenced tables first) and
// moves referencing tables ahead using the live foreign keys, when the dialect can
// list them; a cycle keeps the remaining tables in that starting order.
func dropOrder(ctx context.Context, sess liteorm.Session, plans []*adoption) ([]string, error) {
	var pending []string
	for _, a := range slices.Backward(plans) {
		if a.dropCurrent {
			pending = append(pending, a.to)
		}
	}
	if len(pending) < 2 {
		return pending, nil
	}
	fks, err := IntrospectForeignKeys(ctx, sess)
	if err != nil {
		return nil, err
	}
	// referencedBy reports whether some other pending table references t.
	referencedBy := func(t string, among []string) bool {
		for _, child := range among {
			if strings.EqualFold(child, t) {
				continue
			}
			for tbl, list := range fks {
				if !strings.EqualFold(tbl, child) {
					continue
				}
				for _, fk := range list {
					if strings.EqualFold(fk.RefTable, t) {
						return true
					}
				}
			}
		}
		return false
	}
	var out []string
	for len(pending) > 0 {
		i := slices.IndexFunc(pending, func(t string) bool { return !referencedBy(t, pending) })
		if i < 0 {
			i = 0 // a cycle: no order avoids it
		}
		out = append(out, pending[i])
		pending = slices.Delete(pending, i, i+1)
	}
	return out, nil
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
// (SQLite always; SQL Server under its default collation). Postgres quoted names
// and MySQL on a case-sensitive file system are exact.
func foldsTableNames(d dialect.Dialect) bool {
	switch d.Name() {
	case "sqlite", "mssql":
		return true
	}
	return false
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
