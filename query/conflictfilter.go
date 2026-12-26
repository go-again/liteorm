package query

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Filter adds conditions under which the upsert updates the existing row, joined by AND
// with those it has. A row that doesn't meet them is left as it is, and Upsert returns
// liteorm.ErrNoRows:
//
//	at := query.Col[time.Time]("created_at")
//	err := repo.Upsert(ctx, &key, query.OnConflict("key").
//		DoUpdate("request_hash", "created_at").
//		Filter(at.Lt(now.Add(-24*time.Hour))))
//
// The database checks the conditions and updates the row in one step, so of several
// callers that would each update it, the next one meets the row that the first has
// written. The conditions must be about something the update changes for that to keep the
// others out, as created_at above.
//
// A column in a condition is that of the existing row, as it was before the upsert. In a
// RawPredicate, pass columns as arguments, which are written into the text as names: the
// column itself for the existing row, and Column.Proposed for the one of the insert. A name
// in the text is sent as it is, and one without its table is ambiguous on Postgres and SQL
// Server.
//
//	query.RawPredicate("? < ?", version, version.Proposed())
//
// In a subquery, Of with the name of the upsert's table is the existing row, as in an
// EqCol.
//
// These are errors before anything runs: Filter with DoNothing, which updates no row; a
// Filter without a condition, or whose conditions every row meets, which matches
// ErrUnfilteredWrite; Filter in an upsert of several rows, UpsertMany or orm's
// UpsertInBatches, which couldn't say which of them it left out; and Filter on MySQL and
// MariaDB, whose ON DUPLICATE KEY UPDATE has no conditions, which matches
// liteorm.ErrUnsupported. There, and in code for every backend, use InsertIfAbsent, and
// an Update with the conditions when it returns false.
func (o OnConflictSpec) Filter(preds ...Predicate) OnConflictSpec {
	o.filter = slices.Concat(o.filter, preds)
	o.filtered = true
	return o
}

// where resolves the conditions of o, for an upsert of the model t into table on d.
func (o OnConflictSpec) where(t reflect.Type, table string, d dialect.Dialect) ([]sqlgen.Expr, error) {
	if !o.filtered {
		return nil, nil
	}
	if o.Action != UpsertDoUpdate {
		return nil, fmt.Errorf("query: upsert into %q: Filter chooses the rows to update, and DoNothing updates none", table)
	}
	if err := sqlgen.CheckConflictWhere(d, table); err != nil {
		return nil, err
	}
	fields := scan.FieldsOfType(t)
	row := existingRow{Dialect: d, table: table, name: sqlgen.ExistingRow(d, table)}
	where, err := renderPreds(t, nil, o.filter, table, fields, row)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(o.filter, func(p Predicate) bool { return p.truthOn(d) != truthAlways }) {
		return nil, unfilteredWriteError{fmt.Errorf("query: refusing an upsert into %q whose Filter every row meets — add a condition, or leave Filter out to update whatever row is there", table)}
	}
	for i := range where {
		if where[i].Args, err = exprArgs(where[i].Args, table, fields); err != nil {
			return nil, err
		}
	}
	return where, nil
}

func init() {
	capture.SetConflictWhere(func(oc any, t reflect.Type, table string, d dialect.Dialect) ([]sqlgen.Expr, error) {
		return oc.(OnConflictSpec).where(t, table, d)
	})
}

// existingRow is the dialect that the conditions of an upsert render for. Two rows are in
// their scope, so a column of the existing one is qualified by the name the statement has
// for it (see colRef.sql).
type existingRow struct {
	dialect.Dialect
	table string // the table of the upsert
	name  string // the name of the existing row, quoted
	inner bool   // rendering a subquery, where a column without a table is the subquery's own
}

// names reports whether r is a column of the existing row.
func (e existingRow) names(r colRef) bool {
	return r.tbl == e.table || r.tbl == "" && !e.inner
}

// within returns the dialect that b, a subquery in a condition, renders for. Where b reads
// the table of the upsert itself, that name is its own row.
func (e existingRow) within(b *selectCore) dialect.Dialect {
	reads := func(sql string) bool { return strings.Contains(strings.ToLower(sql), strings.ToLower(e.table)) }
	if b.source() == e.table || slices.ContainsFunc(b.sel.Joins, func(j sqlgen.Expr) bool { return reads(j.SQL) }) {
		return e.Dialect
	}
	e.inner = true
	return e
}

// plainDialect returns d without what the conditions of an upsert add to it.
func plainDialect(d dialect.Dialect) dialect.Dialect {
	if e, ok := d.(existingRow); ok {
		return e.Dialect
	}
	return d
}
