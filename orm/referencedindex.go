package orm

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// referencingKey is a foreign key that needs an index of a table, and the indexes
// of that table that serve it.
type referencingKey struct {
	name    string // its name, or its columns in parentheses where the database keeps no names
	table   string // the table it is on; empty for a foreign key of the table itself that needs an index on its own columns
	indexes []string
	cols    []string // its columns in the table; nil when it is bound to the index it has
	blocks  bool     // the server refuses to change the table until a unique index over exactly cols exists
}

// servedBy reports whether an index created as spec serves k. One with a predicate
// does not: it covers some rows, or its key parts are expressions. Nor does one
// that holds only a prefix of one of k's columns.
func (k referencingKey) servedBy(spec indexSpec) bool {
	switch {
	case len(k.cols) == 0 || spec.Where != "" || !spec.wholeColumns(len(k.cols)):
		return false
	case k.table == "":
		return len(spec.Columns) >= len(k.cols) && sameColumns(spec.Columns[:len(k.cols)], k.cols)
	}
	return spec.Unique && sameColumns(spec.Columns, k.cols)
}

// referencedIndexes are the foreign keys that need an index of one table. It is
// empty on a dialect that can't tell (see dialect.ReferencedIndexIntrospector).
type referencedIndexes []referencingKey

// readReferencedIndexes reads the foreign keys that need an index of table and the
// indexes that serve each.
func readReferencedIndexes(ctx context.Context, sess liteorm.Session, table string) (referencedIndexes, error) {
	ri, ok := sess.Dialect().(dialect.ReferencedIndexIntrospector)
	if !ok {
		return nil, nil
	}
	rows, err := sess.QueryContext(ctx, ri.ReferencedIndexesQuery(table))
	if err != nil {
		return nil, fmt.Errorf("orm: reading the foreign keys that need an index of %q: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	var refs referencedIndexes
	for rows.Next() {
		var index, name string
		var tbl, col sql.NullString
		var blocks int64
		if err := rows.Scan(&index, &name, &tbl, &col, &blocks); err != nil {
			return nil, fmt.Errorf("orm: reading the foreign keys that need an index of %q: %w", table, err)
		}
		i := slices.IndexFunc(refs, func(k referencingKey) bool { return k.name == name && k.table == tbl.String })
		if i < 0 {
			i = len(refs)
			refs = append(refs, referencingKey{name: name, table: tbl.String, blocks: blocks != 0})
		}
		// Every index repeats the columns, and two foreign keys on the same columns
		// have one name where the name is the columns.
		if !slices.Contains(refs[i].indexes, index) {
			refs[i].indexes = append(refs[i].indexes, index)
		}
		if col.Valid && index == refs[i].indexes[0] && !slices.Contains(refs[i].cols, col.String) {
			refs[i].cols = append(refs[i].cols, col.String)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orm: reading the foreign keys that need an index of %q: %w", table, err)
	}
	return refs, nil
}

// replace puts the index created as spec in the place of the index live for the
// foreign keys, unless that leaves one of them without an index: then it changes
// nothing and returns every such foreign key.
func (refs referencedIndexes) replace(live string, spec indexSpec) []referencingKey {
	var stuck []referencingKey
	for _, k := range refs {
		if len(k.indexes) == 1 && k.indexes[0] == live && !k.servedBy(spec) {
			stuck = append(stuck, k)
		}
	}
	if len(stuck) > 0 {
		return stuck
	}
	for i, k := range refs {
		refs[i].indexes = slices.DeleteFunc(k.indexes, func(ix string) bool { return ix == live })
		if k.servedBy(spec) {
			refs[i].indexes = append(refs[i].indexes, spec.Name)
		}
	}
	return nil
}

// blocking returns the foreign keys because of which the server refuses one of a
// table's changes, made in order: built is the index each creates, nil for a change
// that creates none. A unique index over exactly a foreign key's columns ends its
// effect, and the change that adds the last one missing is not refused.
func (refs referencedIndexes) blocking(built []*indexSpec) []referencingKey {
	open := slices.DeleteFunc(slices.Clone(refs), func(k referencingKey) bool { return !k.blocks })
	for _, spec := range built {
		if spec != nil {
			open = slices.DeleteFunc(open, func(k referencingKey) bool { return k.servedBy(*spec) })
		}
		if len(open) > 0 {
			return open
		}
	}
	return nil
}

// blockedBy says why a table can't be changed while the foreign keys fks reference
// it, and what to do about it. The caller names the table.
func blockedBy(fks []referencingKey) string {
	names := make([]string, len(fks))
	for i, k := range fks {
		names[i] = fmt.Sprintf("foreign key %s of table %s references (%s)", k.name, k.table, strings.Join(k.cols, ", "))
	}
	return "the server refuses to change it, because " + strings.Join(names, " and ") + ", and no unique index covers exactly those columns; create that unique index or drop the foreign key first, or turn the server's restriction off (restrict_fk_on_non_standard_key)"
}

// refusal is why AutoMigrate does not replace a live index, and what the user can do
// about it: before replacing it by hand (yourself), and with the statements a
// generated migration comments out (script). The zero value is no refusal.
type refusal struct {
	why, yourself, script string
}

// refuseReplacement decides whether the live index of c can make way for the
// model's. It can't when it is kept in any case (see keptBecause), when no statement
// can restore it (see unrestorable), or when a foreign key in refs needs it. refs counts a replacement that can go ahead as
// made.
func refuseReplacement(d dialect.Dialect, c plannedIndex, refs referencedIndexes) refusal {
	what := "index"
	if c.live.Constraint {
		what = "UNIQUE constraint"
	}
	why := fmt.Sprintf("cannot replace %s %s with the model's index %s: ", what, c.live.Name, c.spec.Name)
	if kept := keptBecause(d, c.live, c.spec); kept != "" {
		return refusal{why + kept, "replace it yourself", "to replace it all the same, run:"}
	}
	if lost := unrestorable(d, c.live); lost != "" {
		return refusal{why + lost, "replace it yourself", "to replace it without a way back, run:"}
	}
	fks := refs.replace(c.live.Name, c.spec)
	if len(fks) == 0 {
		return refusal{}
	}
	names := make([]string, len(fks))
	for i, k := range fks {
		if k.table == "" {
			names[i] = "needed by its table's own foreign key " + k.name
		} else {
			names[i] = fmt.Sprintf("referenced by foreign key %s of table %s", k.name, k.table)
		}
	}
	return refusal{why + strings.Join(names, " and "), "drop the foreign key first", "to replace it, drop the foreign key first, then run:"}
}
