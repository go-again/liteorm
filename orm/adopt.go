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
// renamed. Before creating or syncing T's table, AutoMigrate looks for them and
// adopts the one that exists by renaming it to T's current table:
//
//   - no previous table exists: nothing happens;
//   - a previous table exists and the current one doesn't: the previous table is
//     renamed to the current name (rows, ids, the autoincrement sequence and
//     foreign keys in other tables follow it);
//   - both exist and the current one is empty: the empty current table is dropped
//     and the previous one is renamed in its place;
//   - both exist and the current one has rows: an error naming both tables, with
//     nothing touched — tables are never merged;
//   - more than one previous table exists: an error naming them, with nothing
//     touched.
//
// The names merge with those returned by the model's PreviousTableNames method
// (when it has one); a name equal to the current table, ignoring case, is skipped.
// Adoption refuses — before touching anything — a model with orm.LOB fields or
// search sidecars (their stores are keyed by the table name and would be orphaned
// by the rename), and a model with a polymorphic relation whose type value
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

// adoption is one planned rename of a previous table onto a model's table.
type adoption struct {
	from, to    string
	dropCurrent bool // the current table exists and is empty: drop it first
}

// previousTableCandidates merges the model's PreviousTableNames with the per-call
// names (method first), de-duplicated, minus any equal to the current table.
func previousTableCandidates(s *Schema, extra []string) ([]string, error) {
	var names []string
	if pn, ok := reflect.New(s.Type).Interface().(PreviousTableNamer); ok {
		names = append(names, pn.PreviousTableNames()...)
	}
	names = append(names, extra...)
	var out []string
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			return nil, fmt.Errorf("orm: %s: empty previous table name", s.Table)
		}
		if strings.EqualFold(n, s.Table) || slices.Contains(out, n) {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

// planAdoption decides, without changing anything, whether s adopts a previous
// table. It returns nil when there is nothing to adopt and an error for every
// state that has no single safe answer.
func planAdoption(ctx context.Context, sess liteorm.Session, s *Schema, extra []string) (*adoption, error) {
	candidates, err := previousTableCandidates(s, extra)
	if err != nil || len(candidates) == 0 {
		return nil, err
	}
	d := sess.Dialect()
	if _, ok := d.(dialect.Introspector); !ok {
		return nil, fmt.Errorf("orm: %s declares previous table names, but dialect %q cannot introspect tables to adopt one", s.Table, d.Name())
	}
	var present []string
	for _, n := range candidates {
		ok, err := tableExists(ctx, sess, n)
		if err != nil {
			return nil, err
		}
		if ok {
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
	if err := adoptionBlockers(ctx, sess, s, a.from); err != nil {
		return nil, err
	}
	if _, ok := d.(dialect.TableRenamer); !ok {
		return nil, fmt.Errorf("orm: cannot adopt %q as %q: dialect %q cannot rename tables", a.from, a.to, d.Name())
	}
	curExists, err := tableExists(ctx, sess, a.to)
	if err != nil {
		return nil, err
	}
	if curExists {
		full, err := hasRows(ctx, sess, a.to, nil)
		if err != nil {
			return nil, err
		}
		if full {
			return nil, fmt.Errorf("orm: cannot adopt %q as %q: both tables exist and both may hold rows; tables are never merged — move the rows you want into one of them and drop the other", a.from, a.to)
		}
		a.dropCurrent = true
	}
	return a, nil
}

// adoptionBlockers reports why renaming prev to s.Table would lose track of data
// keyed by the table name, or nil when the rename is safe.
func adoptionBlockers(ctx context.Context, sess liteorm.Session, s *Schema, prev string) error {
	if len(s.LOBFields) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: the model has orm.LOB fields, whose content stores are named after the table (e.g. %q) and would be orphaned by the rename; rename the table and its stores with a reviewable migration", prev, s.Table, LOBStoreName(prev, s.LOBFields[0].Column))
	}
	if len(s.SearchIndexes) > 0 {
		return fmt.Errorf("orm: cannot adopt %q as %q: the model has search sidecars, which are bound to the table name; drop them (DropSearchIndexes on the previous model), adopt, then let AutoMigrate provision them again", prev, s.Table)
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
		ok, err := tableExists(ctx, sess, target)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		where := []sqlgen.Expr{{SQL: string(sess.Dialect().QuoteIdent(nil, rel.PolymorphicType)) + " = ?", Args: []any{prev}}}
		stale, err := hasRows(ctx, sess, target, where)
		if err != nil {
			return err
		}
		if stale {
			return fmt.Errorf("orm: cannot adopt %q as %q: rows in %q still have %s = %q, which relation %s would no longer match; add polymorphicValue:%s to its tag", prev, s.Table, target, rel.PolymorphicType, prev, n, prev)
		}
	}
	return nil
}

// applyAdoption performs a planned adoption. The drop of an empty current table
// and the rename are separate statements; if the rename fails after the drop, the
// previous table is still the only one present and the next run adopts it.
func applyAdoption(ctx context.Context, sess liteorm.Session, a *adoption) error {
	d := sess.Dialect()
	if a.dropCurrent {
		if _, err := sess.ExecContext(ctx, "DROP TABLE "+string(d.QuoteIdent(nil, a.to))); err != nil {
			return fmt.Errorf("orm: adopt %q as %q: drop empty %q: %w", a.from, a.to, a.to, err)
		}
	}
	if _, err := sess.ExecContext(ctx, d.(dialect.TableRenamer).RenameTableSQL(a.from, a.to)); err != nil {
		return fmt.Errorf("orm: adopt %q as %q: %w", a.from, a.to, err)
	}
	return nil
}

// adoptPreviousTable plans and applies the adoption for one model.
func adoptPreviousTable(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) error {
	a, err := planAdoption(ctx, sess, s, cfg.previousTables)
	if err != nil || a == nil {
		return err
	}
	return applyAdoption(ctx, sess, a)
}

// adoptPreviousTables plans the adoptions for a set of models, rejecting plans
// that conflict with each other, and applies them only when every plan is valid —
// so a failure leaves every table untouched, and every rename happens before any
// CREATE TABLE (a foreign key from one adopted table to another then resolves).
func adoptPreviousTables(ctx context.Context, sess liteorm.Session, schemas []*Schema) error {
	current := make(map[string]bool, len(schemas))
	for _, s := range schemas {
		current[strings.ToLower(s.Table)] = true
	}
	var plans []*adoption
	claimed := map[string]string{} // previous table -> adopting table
	for _, s := range schemas {
		a, err := planAdoption(ctx, sess, s, nil)
		if err != nil {
			return err
		}
		if a == nil {
			continue
		}
		if other, dup := claimed[strings.ToLower(a.from)]; dup {
			return fmt.Errorf("orm: %q is declared as a previous table of both %q and %q; only one model can adopt it", a.from, other, a.to)
		}
		if current[strings.ToLower(a.from)] {
			return fmt.Errorf("orm: cannot adopt %q as %q: %q is also the current table of another model in this call", a.from, a.to, a.from)
		}
		claimed[strings.ToLower(a.from)] = a.to
		plans = append(plans, a)
	}
	for _, a := range plans {
		if err := applyAdoption(ctx, sess, a); err != nil {
			return err
		}
	}
	return nil
}

// tableExists reports whether table has any columns in the connected schema.
func tableExists(ctx context.Context, sess liteorm.Session, table string) (bool, error) {
	cols, err := IntrospectColumns(ctx, sess, table)
	if err != nil {
		return false, err
	}
	return len(cols) > 0, nil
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
