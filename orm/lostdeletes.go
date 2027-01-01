package orm

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	liteorm "liteorm.org"
)

// deleteActionLoser is implemented by a dialect with servers that can leave out the ON DELETE
// action of a table with two foreign keys to one other table.
type deleteActionLoser interface {
	// LostDeleteActions returns a query that has a row when the server is one of them, and
	// the server setting that prevents it.
	LostDeleteActions() (query, setting string)
}

// lostDelete is a table whose rows such a server can leave referring to nothing.
type lostDelete struct {
	table      string
	refTable   string   // the one it has two foreign keys to
	referredBy []string // the tables that refer to it with an action
}

// warnLostDeletes logs the tables of the models whose foreign keys the server can fail to act
// on, without an error, when a row is deleted. It reads the catalog, because the constraints
// can come from several calls, and only when the models name such an action.
func warnLostDeletes(ctx context.Context, sess liteorm.Session, schemas []*Schema, cfg migrateConfig) error {
	loser, ok := sess.Dialect().(deleteActionLoser)
	if !ok {
		return nil
	}
	named := map[string]bool{}
	for _, s := range schemas {
		own, err := foreignKeysFor(s, cfg)
		if err != nil {
			return err
		}
		tables := append(childForeignKeys(s, cfg), tableForeignKeys{table: s.Table, keys: own})
		for _, rel := range relationsByName(s) {
			if rel.Kind != RelManyToMany {
				continue
			}
			fks, err := joinTableForeignKeys(s, rel, cfg)
			if err != nil {
				return err
			}
			tables = append(tables, tableForeignKeys{table: rel.JoinTable, keys: fks})
		}
		for _, t := range tables {
			if slices.ContainsFunc(t.keys, func(fk foreignKey) bool { return changesRows(fk.OnDelete) }) {
				named[strings.ToLower(t.table)] = true
			}
		}
	}
	if len(named) == 0 {
		return nil
	}
	live, err := foreignKeysOf(ctx, sess)
	if err != nil {
		return err
	}
	lost := slices.DeleteFunc(lostDeletes(live), func(l lostDelete) bool {
		return !slices.ContainsFunc(append(l.referredBy, l.table), func(t string) bool { return named[strings.ToLower(t)] })
	})
	if len(lost) == 0 {
		return nil
	}
	query, setting := loser.LostDeleteActions()
	rows, err := sess.Query(ctx, query)
	if err != nil {
		return err
	}
	loses := rows.Next()
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || !loses {
		return err
	}
	for _, l := range lost {
		sess.Logger().LogAttrs(ctx, slog.LevelWarn, "orm: this server can leave rows that refer to nothing when it deletes a row, without an error; start it with the setting",
			slog.String("table", l.table), slog.String("references", l.refTable),
			slog.String("referred_by", strings.Join(l.referredBy, ", ")), slog.String("setting", setting))
	}
	return nil
}

// changesRows reports whether an ON DELETE action deletes or changes the referring rows.
func changesRows(a ForeignKeyAction) bool {
	return a == ForeignKeyCascade || a == ForeignKeySetNull
}

// lostDeletes returns the tables with two foreign keys with an action to one other table, one
// of them a cascade, that a third table refers to with an action. It takes the cascade to be
// the first of the two, but the catalog doesn't tell their order, and a dump that is restored
// can change it, so any order counts.
func lostDeletes(live map[string][]ForeignKey) []lostDelete {
	var out []lostDelete
	for _, table := range slices.Sorted(maps.Keys(live)) {
		type pair struct {
			keys     map[string]bool // the names of the constraints
			cascades bool
		}
		to := map[string]*pair{}
		for _, fk := range live[table] {
			if !changesRows(fk.OnDelete) || strings.EqualFold(fk.RefTable, table) {
				continue
			}
			p := to[fk.RefTable]
			if p == nil {
				p = &pair{keys: map[string]bool{}}
				to[fk.RefTable] = p
			}
			p.keys[fk.Name] = true
			p.cascades = p.cascades || fk.OnDelete == ForeignKeyCascade
		}
		for _, ref := range slices.Sorted(maps.Keys(to)) {
			if len(to[ref].keys) < 2 || !to[ref].cascades {
				continue
			}
			l := lostDelete{table: table, refTable: ref}
			for _, third := range slices.Sorted(maps.Keys(live)) {
				if !strings.EqualFold(third, table) && !strings.EqualFold(third, ref) && slices.ContainsFunc(live[third], func(fk ForeignKey) bool {
					return changesRows(fk.OnDelete) && strings.EqualFold(fk.RefTable, table)
				}) {
					l.referredBy = append(l.referredBy, third)
				}
			}
			if len(l.referredBy) > 0 {
				out = append(out, l)
			}
		}
	}
	return out
}
