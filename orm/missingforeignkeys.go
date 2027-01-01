package orm

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/unsupported"
)

// WithMissingForeignKeys makes AutoMigrate add the foreign key constraints that a table
// which exists lacks: those that the relations' tags declare, and with [WithForeignKeys]
// also those of the other belongs-to relations. Without it such a table is left as it is,
// and a missing constraint that a tag declares is only logged.
//
// They are added last, table by table, when every table of the call exists, so with
// AutoMigrateAll the models can come in any order and refer to one another in a circle. A
// constraint between the same columns counts under any name. One with other actions is left
// in place and logged; to change it, drop it first. A constraint over several columns, which
// no model declares, stands for one over any of them.
//
// The server checks every row while it adds a constraint. When rows break it, AutoMigrate
// returns the error, which names the table and the columns and matches
// liteorm.ErrForeignKey, and the constraints of the tables before it stay. The check keeps
// other sessions from writing to the table for as long as it takes, on Postgres and SQL
// Server to the referenced table too, and on SQL Server from reading them.
//
// SQLite can't add a constraint to a table that exists. When one is missing there,
// AutoMigrate returns an error that names the table and the columns and matches
// errors.ErrUnsupported, before it changes anything. The same goes for any other dialect
// that can't, or that can't list the constraints of a table.
func WithMissingForeignKeys() MigrateOption {
	return func(c *migrateConfig) { c.missingForeignKeys = true }
}

// constraintAdder is implemented by a dialect that can add a constraint to a table that
// exists.
type constraintAdder interface {
	// AddConstraintSQL returns the statement that adds constraint, a table constraint as
	// CREATE TABLE has it, to table and checks the rows against it.
	AddConstraintSQL(table, constraint string) string
}

func addsConstraints(d dialect.Dialect) bool {
	_, ok := d.(constraintAdder)
	return ok
}

// addableLater reports whether fk, of a table to be created, waits until all tables of the
// call exist, because the one it refers to doesn't yet.
func (c migrateConfig) addableLater(d dialect.Dialect, fk foreignKey) bool {
	return c.missingForeignKeys && fk.noTable && c.migrates(fk.RefTable) && addsConstraints(d)
}

// checkMissingForeignKeys returns an error when a constraint that the tables of the models
// lack can't be added on this dialect, before anything is changed. Tables that the call will
// rename are looked up under the name they have.
func checkMissingForeignKeys(ctx context.Context, sess liteorm.Session, targets []adoptTarget, cfg migrateConfig) error {
	if !cfg.missingForeignKeys {
		return nil
	}
	renames, err := planUnlocked(ctx, sess, targets)
	if err != nil {
		return err
	}
	schemas := make([]*Schema, len(targets))
	for i, t := range targets {
		schemas[i] = t.s
	}
	_, err = unlocked(ctx, sess, func() ([]foreignKeyDrift, error) { return missingForeignKeys(ctx, sess, schemas, cfg, renames) })
	return err
}

// addMissingForeignKeys adds the constraints that the tables of the models lack, one table
// at a time, each under the schema-change lock after reading the catalog again.
func addMissingForeignKeys(ctx context.Context, sess liteorm.Session, schemas []*Schema, cfg migrateConfig) error {
	if !cfg.missingForeignKeys {
		return nil
	}
	missing, err := unlocked(ctx, sess, func() ([]foreignKeyDrift, error) { return missingForeignKeys(ctx, sess, schemas, cfg, nil) })
	if err != nil {
		return err
	}
	var done []string
	for _, m := range missing {
		if slices.Contains(done, m.table) {
			continue
		}
		done = append(done, m.table)
		var added []foreignKeyDrift
		if _, err := applyPlan(ctx, sess, func(sess liteorm.Session) (schemaPlan, error) {
			now, err := missingForeignKeys(ctx, sess, schemas, cfg, nil)
			added = slices.DeleteFunc(now, func(f foreignKeyDrift) bool { return f.table != m.table })
			var plan schemaPlan
			for _, f := range added {
				plan.addForeignKey(sess.Dialect(), f)
			}
			return plan, err
		}); err != nil {
			return err
		}
		for _, f := range added {
			sess.Logger().LogAttrs(ctx, slog.LevelInfo, "orm: added a foreign key that a table lacked", f.logAttrs()...)
		}
	}
	return nil
}

// addForeignKey plans the statement that adds the constraint f to its table.
func (p *schemaPlan) addForeignKey(d dialect.Dialect, f foreignKeyDrift) {
	stmt := d.(constraintAdder).AddConstraintSQL(f.table, f.want.sql(d))
	if p.added == nil {
		p.added = map[string]foreignKeyDrift{}
	}
	p.added[stmt] = f
	p.stmts = append(p.stmts, stmt)
}

// missingForeignKeys returns the constraints that the call asks for and that the tables of
// the models lack, of those that exist, in the order of the models. renames are the tables
// that are still to be renamed. It is an error when the dialect can't add one of them.
func missingForeignKeys(ctx context.Context, sess liteorm.Session, schemas []*Schema, cfg migrateConfig, renames []*adoption) ([]foreignKeyDrift, error) {
	d := sess.Dialect()
	var tables []tableForeignKeys
	for _, s := range schemas {
		own, err := foreignKeysFor(s, cfg)
		if err != nil {
			return nil, err
		}
		joins, err := existingJoinTables(s, cfg)
		if err != nil {
			return nil, err
		}
		tables = append(append(append(tables, tableForeignKeys{table: s.Table, keys: own, notNull: s.notNullColumn}), childForeignKeys(s, cfg)...), joins...)
	}
	tables = slices.DeleteFunc(tables, func(t tableForeignKeys) bool { return len(t.keys) == 0 })
	was := func(table string) string {
		for _, a := range renames {
			if a.to == table {
				return a.from
			}
		}
		return table
	}
	tables, err := existingTables(ctx, sess, tables, was)
	if err != nil || len(tables) == 0 {
		return nil, err
	}
	if _, ok := d.(dialect.ForeignKeyIntrospector); !ok {
		return nil, unsupported.Mark(fmt.Errorf("orm: WithMissingForeignKeys: dialect %q cannot list foreign keys", d.Name()))
	}
	live, err := liveForeignKeys(ctx, sess)
	if err != nil {
		return nil, err
	}
	for _, a := range renames {
		live[strings.ToLower(a.to)] = live[strings.ToLower(a.from)]
	}
	for _, fks := range live {
		for i := range fks {
			for _, a := range renames {
				if strings.EqualFold(fks[i].RefTable, a.from) {
					fks[i].RefTable = a.to
				}
			}
		}
	}
	migrates := func(table string) bool {
		return slices.ContainsFunc(schemas, func(s *Schema) bool { return s.Table == table })
	}
	var missing []foreignKeyDrift
	for _, t := range tables {
		for _, f := range compareForeignKeys([]tableForeignKeys{t}, live, true) {
			if f.live != nil || slices.ContainsFunc(missing, func(m foreignKeyDrift) bool { return m.table == f.table && m.want.sameKey(f.want) }) {
				continue
			}
			if err := checkForeignKeys(d, t.table, []foreignKey{f.want}, t.notNull); err != nil {
				return nil, err
			}
			if err := checkReferencedKeys(ctx, sess, t.table, []foreignKey{f.want}, migrates); err != nil {
				return nil, err
			}
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 && !addsConstraints(d) {
		list := make([]string, len(missing))
		for i, m := range missing {
			list[i] = fmt.Sprintf("%s.%s to %s.%s (%s)", m.table, m.want.Column, m.want.RefTable, m.want.RefColumn, m.want.source)
		}
		return nil, unsupported.Mark(fmt.Errorf("orm: %s can't add a foreign key to a table that exists, and these are missing: %s; rebuild the table with the constraint, or migrate without WithMissingForeignKeys", d.Name(), strings.Join(list, ", ")))
	}
	return missing, nil
}

// existingTables returns those of tables that exist, under the name that was gives.
func existingTables(ctx context.Context, sess liteorm.Session, tables []tableForeignKeys, was func(string) string) ([]tableForeignKeys, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	d := sess.Dialect()
	listed := tableSet{fold: foldsTableNames(d)}
	if _, ok := d.(dialect.TableLister); ok {
		var err error
		if listed.names, err = IntrospectTables(ctx, sess); err != nil {
			return nil, err
		}
	}
	var out []tableForeignKeys
	for _, t := range tables {
		if listed.has(was(t.table)) {
			out = append(out, t)
			continue
		}
		cols, err := tryIntrospect(ctx, sess, was(t.table))
		if err != nil {
			return nil, err
		}
		if len(cols) > 0 { // in another schema, where its name alone finds it
			out = append(out, t)
		}
	}
	return out, nil
}

// existingJoinTables returns the constraints declared on the join tables of s that no other
// model of the call describes.
func existingJoinTables(s *Schema, cfg migrateConfig) ([]tableForeignKeys, error) {
	var out []tableForeignKeys
	for _, rel := range relationsByName(s) {
		if rel.Kind != RelManyToMany || cfg.migrates(rel.JoinTable) {
			continue
		}
		fks, err := joinTableForeignKeys(s, rel, cfg)
		if err != nil {
			return nil, err
		}
		out = append(out, tableForeignKeys{table: rel.JoinTable, keys: fks, notNull: func(string) bool { return true }})
	}
	return out, nil
}
