package orm

import (
	"context"
	"fmt"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
)

// referencingKey is a foreign key that references a table, and the indexes of
// that table that serve it.
type referencingKey struct {
	name    string // its name, or its columns in parentheses where the database keeps no names
	table   string // the table it is on
	indexes []string
}

// referencedIndexes are the foreign keys that reference one table. It is empty on
// a dialect that can't tell (see dialect.ReferencedIndexIntrospector).
type referencedIndexes []referencingKey

// readReferencedIndexes reads the foreign keys that reference table and the
// indexes that serve each.
func readReferencedIndexes(ctx context.Context, sess liteorm.Session, table string) (referencedIndexes, error) {
	ri, ok := sess.Dialect().(dialect.ReferencedIndexIntrospector)
	if !ok {
		return nil, nil
	}
	rows, err := sess.QueryContext(ctx, ri.ReferencedIndexesQuery(table))
	if err != nil {
		return nil, fmt.Errorf("orm: reading the foreign keys that reference %q: %w", table, err)
	}
	defer func() { _ = rows.Close() }()
	var refs referencedIndexes
	for rows.Next() {
		var index, name, tbl string
		if err := rows.Scan(&index, &name, &tbl); err != nil {
			return nil, fmt.Errorf("orm: reading the foreign keys that reference %q: %w", table, err)
		}
		i := slices.IndexFunc(refs, func(k referencingKey) bool { return k.name == name && k.table == tbl })
		if i < 0 {
			i = len(refs)
			refs = append(refs, referencingKey{name: name, table: tbl})
		}
		// Two foreign keys on the same columns have one name where the name is the columns.
		if !slices.Contains(refs[i].indexes, index) {
			refs[i].indexes = append(refs[i].indexes, index)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("orm: reading the foreign keys that reference %q: %w", table, err)
	}
	return refs, nil
}

// drop takes index away from the foreign keys it serves, unless one of them has
// no other: then it changes nothing and returns every foreign key that needs index.
func (refs referencedIndexes) drop(index string) []referencingKey {
	var stuck []referencingKey
	for _, k := range refs {
		if len(k.indexes) == 1 && k.indexes[0] == index {
			stuck = append(stuck, k)
		}
	}
	if len(stuck) > 0 {
		return stuck
	}
	for i, k := range refs {
		refs[i].indexes = slices.DeleteFunc(k.indexes, func(ix string) bool { return ix == index })
	}
	return nil
}

// replaceRefusal says why the live index of c can't make way for the model's: the
// foreign keys fks need it.
func replaceRefusal(c plannedIndex, fks []referencingKey) string {
	what := "index"
	if c.live.Constraint {
		what = "UNIQUE constraint"
	}
	names := make([]string, len(fks))
	for i, k := range fks {
		names[i] = fmt.Sprintf("foreign key %s of table %s", k.name, k.table)
	}
	return fmt.Sprintf("cannot replace %s %s with the model's index %s: referenced by %s", what, c.live.Name, c.spec.Name, strings.Join(names, " and "))
}
