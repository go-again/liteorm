package sqlgen

import (
	"slices"
	"strconv"

	"liteorm.org/dialect"
)

// changesTable is the table variable an UPDATE on an OUTPUT dialect collects its
// old and new rows in. Its columns are named by position, b0, b1, … for the old
// row and a0, a1, … for the new one, so they are distinct and short whatever the
// table's columns are called; the SELECT that ends the batch gives them the
// table's names back.
const changesTable = "@changes"

// oldRow and newRow name the two versions of an updated row in a RETURNING
// list. The default names, old and new, silently mean the table itself when the
// statement has a table of that name.
const (
	oldRow = "liteorm_old"
	newRow = "liteorm_new"
)

// appendChangesTable declares changesTable, each returned column twice.
func appendChangesTable(b []byte, d dialect.Dialect, table string, cols, types []string) ([]byte, error) {
	names := append(changeColumns("b", len(cols)), changeColumns("a", len(cols))...)
	return appendOutputTable(b, d, "UPDATE", table, changesTable, names, append(slices.Clip(types), types...))
}

// appendChangesInto renders OUTPUT DELETED.<cols>, INSERTED.<cols> INTO
// changesTable.
func appendChangesInto(b []byte, d dialect.Dialect, cols []string) []byte {
	b = appendOutput(b, d, cols, "DELETED.")
	b = append(b, ", "...)
	b = appendPrefixedCols(b, d, cols, "INSERTED.")
	b = append(b, " INTO "...)
	return append(b, changesTable...)
}

// appendChangesTail ends an UPDATE that returns its old and new rows: the SELECT
// of changesTable with output, else RETURNING.
func appendChangesTail(b []byte, d dialect.Dialect, cols []string, output bool) []byte {
	if output {
		b = append(b, "; SELECT "...)
		b = appendRenamedCols(b, d, changeColumns("b", len(cols)), cols)
		b = append(b, ", "...)
		b = appendRenamedCols(b, d, changeColumns("a", len(cols)), cols)
		b = append(b, " FROM "...)
		return append(b, changesTable...)
	}
	b = append(b, " RETURNING WITH (OLD AS "+oldRow+", NEW AS "+newRow+") "...)
	b = appendPrefixedCols(b, d, cols, oldRow+".")
	b = append(b, ", "...)
	return appendPrefixedCols(b, d, cols, newRow+".")
}

// changeColumns returns the names of n columns of changesTable: prefix followed
// by the column's position.
func changeColumns(prefix string, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = prefix + strconv.Itoa(i)
	}
	return names
}

// appendRenamedCols renders `"col" AS "as"` for each column.
func appendRenamedCols(b []byte, d dialect.Dialect, cols, as []string) []byte {
	for i, col := range cols {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, col)
		b = append(b, " AS "...)
		b = d.QuoteIdent(b, as[i])
	}
	return b
}
