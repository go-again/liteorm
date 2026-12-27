package query

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// OrderTerm is one ORDER BY element. Build a typed, column-validated term with
// Asc/Desc (the column is quoted by the dialect), or a raw fragment with
// RawOrderTerm (the escape hatch). Pass terms to SelectBuilder.OrderBy.
//
// A typed term orders NULLs alike on every backend: before every value ascending
// and after every value descending, unless NullsFirst or NullsLast says
// otherwise. A raw term orders them as the database does.
//
// Where the database's own order differs (Postgres), the term names the order of NULLs only
// for a column that can hold one, so that an ordinary index serves any other. A column with
// notnull in the model holds none: if the live one, such as a column that AutoMigrate added
// to a table with rows, has NULLs all the same, say where they go with NullsFirst or
// NullsLast.
type OrderTerm struct {
	col   colRef     // the typed column; unused when raw is set
	dir   orderDir   // the direction of a typed term
	nulls nullsOrder // where a typed term puts NULLs
	raw   string     // a raw ORDER BY fragment, emitted verbatim
}

// nullsOrder is where an ORDER BY term puts NULLs.
type nullsOrder uint8

const (
	nullsLowest nullsOrder = iota // first ascending, last descending
	nullsFirst
	nullsLast
)

// orderDir is the direction of a typed ORDER BY term.
type orderDir uint8

const (
	ascending orderDir = iota + 1
	descending
)

// keyword returns the SQL keyword for dir.
func (dir orderDir) keyword() string {
	if dir == descending {
		return "DESC"
	}
	return "ASC"
}

// Asc orders by a typed column ascending, NULLs first; the column is validated
// against the model (unless it is Unvalidated) and quoted by the dialect
// (qualified when the column carries Of).
func Asc[V any](c Column[V]) OrderTerm { return OrderTerm{col: c.ref, dir: ascending} }

// Desc orders by a typed column descending, NULLs last.
func Desc[V any](c Column[V]) OrderTerm { return OrderTerm{col: c.ref, dir: descending} }

// RawOrderTerm is the raw escape hatch for an ORDER BY term the typed helpers can't
// express (a function, a collation). It is emitted as written (see RawExpr).
func RawOrderTerm(raw string) OrderTerm { return OrderTerm{raw: raw} }

// NullsFirst puts the rows whose column is NULL before the others, whatever the
// direction. It applies to a typed Asc or Desc term; on a RawOrderTerm it is a
// build error.
//
// MySQL and SQL Server have no NULLS FIRST or NULLS LAST, so where the placement
// is not the direction's default it renders there as a sort key of its own. SQL
// Server lets a DISTINCT or compound query order only by its select list, so
// there that key is an error from the database.
func (t OrderTerm) NullsFirst() OrderTerm { t.nulls = nullsFirst; return t }

// NullsLast puts the rows whose column is NULL after the others, whatever the
// direction (see NullsFirst).
func (t OrderTerm) NullsLast() OrderTerm { t.nulls = nullsLast; return t }

// check returns the error that makes t unusable.
func (t OrderTerm) check() error {
	if t.raw != "" && t.nulls != nullsLowest {
		return fmt.Errorf("query: NullsFirst and NullsLast apply to Asc and Desc; write the order of NULLs into RawOrderTerm(%q) itself", t.raw)
	}
	return nil
}

// renderInto renders t. mayBeNull is false when the column is known to hold no
// NULL, which leaves nothing to say about their order: a NULLS clause would only
// keep Postgres from reading the order from an ordinary index. item is the expression that
// the select list gives the name of the column, if any: an expression in ORDER BY has to
// repeat it, since the name alone means a column there.
func (t OrderTerm) renderInto(d dialect.Dialect, mayBeNull bool, item string) string {
	if t.raw != "" {
		return t.raw
	}
	col := t.col.sql(d)
	s := col + " " + t.dir.keyword()
	first := t.nullsFirst()
	switch {
	case !mayBeNull || !t.placesNulls(d):
		return s
	case !d.Features().Has(dialect.FeatNullsOrder):
		null, other := "1", "0"
		if first {
			null, other = "0", "1"
		}
		if item != "" {
			col = "(" + item + ")"
		}
		return "CASE WHEN " + col + " IS NULL THEN " + null + " ELSE " + other + " END, " + s
	case first:
		return s + " NULLS FIRST"
	}
	return s + " NULLS LAST"
}

// nullsFirst reports whether the NULLs come first in the order of t.
func (t OrderTerm) nullsFirst() bool {
	return t.nulls == nullsFirst || t.nulls == nullsLowest && t.dir == ascending
}

// placesNulls reports whether the NULLs of t go elsewhere than d puts them by itself.
func (t OrderTerm) placesNulls(d dialect.Dialect) bool {
	first := t.dir == ascending
	if d.Features().Has(dialect.FeatNullsSortHigh) {
		first = !first
	}
	return t.nullsFirst() != first
}

// OrderBy adds ORDER BY terms in call order: a typed column with Asc or Desc
// (validated against the model and quoted by the dialect) or a raw fragment
// with RawOrderTerm (emitted verbatim). A typed term puts NULLs first ascending and
// last descending on every backend (see OrderTerm).
//
// In a query with a join, a typed column without Of is the one of T's own table, also when a
// column of another table with that name is selected. Only a name that the select list gives
// with AS goes before it: with SumAs(amount, "total"), Asc(total) orders by the sum.
func (b *SelectBuilder[T]) OrderBy(terms ...OrderTerm) *SelectBuilder[T] {
	appendAll(&b.core.orderTerms, terms)
	return b
}

// Expr is a value-type-erased reference to something selectable or groupable —
// a column whose Go type is irrelevant in this position (a typed projection,
// GROUP BY, DISTINCT ON, PARTITION BY), an aggregate, a window function or a
// subquery. Build one from a typed column with Column.Expr, by name with Name,
// from raw SQL with RawExpr, or as an aggregate with SumAs/AvgAs/MinAs/MaxAs/
// CountAs/CountDistinctAs. The referenced columns are validated against the model.
// As names it in a select list.
type Expr struct {
	cols  []string
	err   error  // a construction error (e.g. an invalid scalar subquery), surfaced by the query
	alias string // its name in a select list; a clause has none
	// sql renders the expression without its alias. mayBeNull reports whether a column can be
	// NULL in the query it is part of, which the SQL of a window depends on.
	sql func(mayBeNull func(OrderTerm) bool, d dialect.Dialect) (string, []any)
	// parts are the subqueries and raw texts the expression renders, each built for the
	// query's dialect before it renders (see Predicate.parts).
	parts []fragmenter
}

// plainExpr makes an Expr that renders s with no binds.
func plainExpr(cols []string, render func(d dialect.Dialect) string) Expr {
	return Expr{cols: cols, sql: func(_ func(OrderTerm) bool, d dialect.Dialect) (string, []any) { return render(d), nil }}
}

// As returns e with the name alias in a select list, in place of the one it may have:
// <e> AS alias, with the alias quoted by the dialect. It is how a column or a RawExpr of a
// subquery gets the name that the query around it reads:
//
//	query.RawExpr("lower(?)", key).As("key")
//
// GroupBy, DistinctOn and PartitionBy take the same Expr and leave its name out.
func (e Expr) As(alias string) Expr {
	e.alias = alias
	if alias == "" && e.err == nil {
		e.err = errors.New("query: the alias of an expression is empty")
	}
	return e
}

// item renders e for a select list.
func (e Expr) item(mayBeNull func(OrderTerm) bool, d dialect.Dialect) (string, []any) {
	s, args := e.sql(mayBeNull, d)
	if e.alias != "" {
		s += " AS " + quoteCol(d, e.alias)
	}
	return s, args
}

// render is item where any column may be NULL.
func (e Expr) render(d dialect.Dialect) (string, []any) {
	return e.item(func(OrderTerm) bool { return true }, d)
}

// Expr erases a typed column's value type for a clause position; it is quoted by the dialect
// (qualified when the column carries Of) and validated against the model unless
// the column is Unvalidated.
func (c Column[V]) Expr() Expr {
	return c.ref.expr()
}

func (r colRef) expr() Expr { return plainExpr(r.validated(), r.sql) }

// Name references a column by name (quoted by the dialect, validated against the
// model) for a clause position. It takes the bare name: qualify a column with
// Column.Of, as in Col[int64]("id").Of("users").Expr(). A joined table's column that
// the model has no field for is Unvalidated as well, or written with RawExpr.
func Name(col string) Expr {
	return colRef{name: col}.expr()
}

// RawExpr is the raw escape hatch for a selectable/groupable expression; it is
// emitted as written, but for a ? operator, which may be spelled ??, and is not
// column-validated.
//
// With args it has a "?" marker for each, as a condition of Where has. A column among them
// is written into the text as its name: validated against the model, quoted, and qualified
// with the query's own table when there is a join. Anything else is bound:
//
//	query.RawExpr("coalesce(?, ?)", query.Col[string]("nickname"), "anonymous").As("name")
//
// GroupBy and DistinctOn take the columns, and refuse a bound value. A database may need to
// be told the type of a value that nothing around it gives one, as in "CAST(? AS BIGINT)".
func RawExpr(raw string, args ...any) Expr {
	if len(args) == 0 {
		return plainExpr(nil, func(dialect.Dialect) string { return raw })
	}
	c := &rawText{from: "RawExpr", what: "expression", sql: raw, args: slices.Clone(args)}
	return Expr{
		cols: columnsIn(c.args),
		sql: func(_ func(OrderTerm) bool, d dialect.Dialect) (string, []any) {
			s, a, _ := c.fragment(d) // an error fails the query first, via parts
			return s, a
		},
		parts: []fragmenter{c},
	}
}

// aggFunc is an SQL aggregate function name.
type aggFunc string

const (
	aggSum   aggFunc = "SUM"
	aggAvg   aggFunc = "AVG"
	aggMin   aggFunc = "MIN"
	aggMax   aggFunc = "MAX"
	aggCount aggFunc = "COUNT"
)

// aggregate is an aggregate function over a column whose Go type is of class
// class.
type aggregate struct {
	fn       aggFunc
	col      colRef
	class    goclass.Class
	distinct bool // of a COUNT: count each value once
}

func aggOf[V any](fn aggFunc, c Column[V]) aggregate {
	return aggregate{fn: fn, col: c.ref, class: goclass.Of(scan.GoTypeName(reflect.TypeFor[V]()))}
}

// sql renders the call. On a dialect whose AVG and SUM compute in the column's
// own integer type, the column is cast first: to a float for the AVG of a
// number, and to a 64-bit integer for the SUM of an integer. On one whose AVG of
// an integer is a rounded decimal, adding the floating-point zero 0E0 makes the
// column a double, on every server version. The Go type of the column token
// decides, so the AVG of a decimal column read as text keeps the database's
// decimal arithmetic. COUNT is the dialect's 64-bit count.
func (a aggregate) sql(d dialect.Dialect) string {
	arg, goType, feats := a.col.sql(d), "", d.Features()
	if a.distinct {
		arg = "DISTINCT " + arg
	}
	switch {
	case a.fn == aggCount && feats.Has(dialect.FeatCountBig):
		return "COUNT_BIG(" + arg + ")"
	case a.fn == aggAvg && a.class.Integer() && feats.Has(dialect.FeatIntegerAvgIsDecimal):
		return "AVG(" + arg + " + 0E0)"
	}
	if feats.Has(dialect.FeatAggregateInColumnType) {
		switch {
		case a.fn == aggAvg && (a.class.Integer() || a.class == goclass.Float):
			goType = "float64"
		case a.fn == aggSum && a.class.Integer():
			goType = "int64"
		}
	}
	if goType != "" {
		arg = "CAST(" + arg + " AS " + d.ColumnType(&dialect.Field{GoType: goType}) + ")"
	}
	return string(a.fn) + "(" + arg + ")"
}

// expr is the projection item a AS alias.
func (a aggregate) expr(alias string) Expr {
	return plainExpr(a.col.validated(), a.sql).As(alias)
}

func aggExpr[V any](fn aggFunc, c Column[V], alias string) Expr {
	return aggOf(fn, c).expr(alias)
}

// SumAs is the projection item SUM(c) AS alias, for Into over a grouped query
// alongside the grouped columns. c is validated against the model unless it is
// Unvalidated; AvgAs, MinAs, MaxAs and CountAs work the same way.
func SumAs[V any](c Column[V], alias string) Expr { return aggExpr(aggSum, c, alias) }

// AvgAs is the projection item AVG(c) AS alias (see SumAs). The average of an
// integer column has a fraction on every backend, so scan it into a float64.
func AvgAs[V any](c Column[V], alias string) Expr { return aggExpr(aggAvg, c, alias) }

// MinAs is the projection item MIN(c) AS alias (see SumAs).
func MinAs[V any](c Column[V], alias string) Expr { return aggExpr(aggMin, c, alias) }

// MaxAs is the projection item MAX(c) AS alias (see SumAs).
func MaxAs[V any](c Column[V], alias string) Expr { return aggExpr(aggMax, c, alias) }

// CountAs is the projection item COUNT(c) AS alias, counting the non-NULL
// values of c in 64 bits, as COUNT_BIG on SQL Server (see SumAs).
func CountAs[V any](c Column[V], alias string) Expr { return aggExpr(aggCount, c, alias) }

// CountDistinctAs is the projection item COUNT(DISTINCT c) AS alias: the number of
// different values of c, NULL not among them (see CountAs).
func CountDistinctAs[V any](c Column[V], alias string) Expr {
	a := aggOf(aggCount, c)
	a.distinct = true
	return a.expr(alias)
}

// GroupBy adds GROUP BY terms in call order: a typed column through
// Column.Expr or Name (validated against the model and quoted by the dialect)
// or a raw fragment with RawExpr (emitted verbatim). In a query with a join a typed column
// without Of is the one of T's own table, unless the select list gives the name with AS.
func (b *SelectBuilder[T]) GroupBy(exprs ...Expr) *SelectBuilder[T] {
	appendAll(&b.core.groupExprs, exprs)
	return b
}

// unknownCol returns an error naming the first of cols that fields, those of the model t,
// does not have.
func unknownCol(t reflect.Type, fields scan.Fields, cols ...string) error {
	for _, c := range cols {
		if !fields.Has(c) {
			return unknownColErr(t, c)
		}
	}
	return nil
}

func unknownColErr(t reflect.Type, col string) error { return unknownColumn(col, scan.TableNameOf(t)) }

func unknownColumn(col, table string) error {
	if of, name, ok := strings.Cut(col, "."); ok {
		return fmt.Errorf("query: unknown column %q on table %q (a column is named without its table: Col[V](%q).Of(%q), and Unvalidated too when the model has no such field, or RawExpr)", col, table, name, of)
	}
	return fmt.Errorf("query: unknown column %q on table %q", col, table)
}

// clauseExpr renders an Expr used in a GROUP BY / DISTINCT ON position (a
// []string clause that can't carry binds): it surfaces the expression's
// construction error and rejects a parameterized expression (e.g. a scalar
// subquery) rather than silently emitting a placeholder with no argument.
func clauseExpr(t reflect.Type, f Expr, what string, fields scan.Fields, d dialect.Dialect) (string, error) {
	if err := f.check(t, fields); err != nil {
		return "", err
	}
	if err := buildParts(f.parts, d); err != nil {
		return "", err
	}
	s, args := f.sql(func(OrderTerm) bool { return true }, d)
	if len(args) > 0 {
		return "", fmt.Errorf("query: a parameterized expression is not supported in %s", what)
	}
	return s, nil
}

// renderClauses validates and renders the typed DISTINCT ON / GROUP BY / ORDER BY
// terms into sel, against T's columns. It is called from resolved after
// predicates.
//
// Next to a join a column without a table is one of b's own source, unless the select list
// gives something else that name with AS, or b is a set operation, whose ORDER BY goes by
// the names of its result.
func (b *selectCore) renderClauses(sel *sqlgen.Select, fields scan.Fields, d dialect.Dialect) error {
	own := d
	if s, ok := d.(scopeDialect); ok && len(b.sel.Joins) > 0 {
		s.clause = true
		own = s
	}
	in := func(names ...string) dialect.Dialect {
		if slices.ContainsFunc(names, func(name string) bool { return b.renamed(name, true) }) {
			return d
		}
		return own
	}
	for _, f := range b.distinctOn {
		s, err := clauseExpr(b.model, f, "DISTINCT ON", fields, in(f.cols...))
		if err != nil {
			return err
		}
		sel.DistinctOn = append(sel.DistinctOn, s)
	}
	for _, f := range b.groupExprs {
		s, err := clauseExpr(b.model, f, "GROUP BY", fields, in(f.cols...))
		if err != nil {
			return err
		}
		sel.GroupBy = append(sel.GroupBy, s)
	}
	if len(b.sel.Union) > 0 {
		own = d
		if len(sel.Joins) > 0 && len(b.orderTerms) > 0 && len(sel.Projection)+len(sel.ProjectionExprs) == 0 {
			// SQLite finds a name of the ORDER BY of a compound among the names that AS gives,
			// and else among the columns of an arm's tables, where a join can have it twice.
			for _, c := range sel.Columns {
				sel.Projection = append(sel.Projection, quoteCol(d, c.Table)+"."+quoteCol(d, c.Name)+" AS "+quoteCol(d, c.Name))
			}
		}
	}
	for _, t := range b.orderTerms {
		if err := t.check(); err != nil {
			return err
		}
		if t.raw == "" {
			if err := unknownCol(b.model, fields, t.col.validated()...); err != nil {
				return err
			}
		}
		item, withArgs := b.item(t.col, d.Features())
		if withArgs && t.placesNulls(d) && !d.Features().Has(dialect.FeatNullsOrder) && (len(b.sel.Joins) > 0 || unknownCol(b.model, fields, t.col.name) == nil) {
			// The name in an expression would mean the column, whose NULLs are others.
			return fmt.Errorf("query: the NULLs of %q can't be placed here, since the item of that name in the select list has arguments: give the item a name that no column has, or write the order as a RawOrderTerm", t.col.name)
		}
		sel.OrderBy = append(sel.OrderBy, t.renderInto(in(t.col.name), b.mayBeNull(t), item))
	}
	return nil
}

// mayBeNull reports whether the column of t can be NULL in b's rows. One of another source, a
// left join's say, may always be, and so may every column where a right or full join adds
// rows without one of b's own, and an item that the select list gives the name of the column.
// A column of T's own table is as its field and its NOT NULL say; rows of another table, a
// derived one or several queries have the fields but not the constraint. A term that places
// NULLs itself knows of some, so only the primary key is held against it.
func (b *selectCore) mayBeNull(t OrderTerm) bool {
	col := t.col
	if col.tbl != "" {
		col = col.followed(b.scoped())
	}
	switch {
	case b.outerJoined || col.tbl != "" && col.tbl != b.source() || col.tbl == "" && b.renamed(col.name, false):
		return true
	case t.nulls != nullsLowest:
		return !slices.Contains(scan.PrimaryKeysOf(b.model), col.name)
	case b.sel.FromSubquery != nil || b.sel.Table != scan.TableNameOf(b.model) || len(b.sel.Union) > 0:
		return scan.ReadsNullOf(b.model, col.name)
	}
	return scan.HoldsNullOf(b.model, col.name)
}

// renamed reports whether b's select list gives an item the name, as in COUNT(*) AS name.
// ORDER BY then means the item, and GROUP BY can. A raw item can hold several, and leave out
// the AS; one that ends in a name after a comma, as "id, name" does, may give nothing a new
// name, which orListed counts in.
func (b *selectCore) renamed(name string, orListed bool) bool {
	is := func(sql string) bool {
		words := strings.FieldsFunc(sql, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
		for i := 1; i < len(words); i++ {
			if !strings.EqualFold(strings.Trim(words[i], "\"`[]"), name) {
				continue
			}
			if strings.EqualFold(words[i-1], "AS") {
				return true
			}
			if i == len(words)-1 {
				before := strings.TrimSpace(sql[:strings.LastIndex(sql, words[i])])
				return orListed || !strings.HasSuffix(before, ",")
			}
		}
		return false
	}
	return slices.ContainsFunc(b.sel.Projection, is) ||
		slices.ContainsFunc(b.sel.ProjectionExprs, func(e sqlgen.Expr) bool { return is(e.SQL) })
}

// aliasedItem matches an item of a select list with a name: its expression and the name.
var aliasedItem = regexp.MustCompile(`(?is)^\s*(.*\S)\s+AS\s+(` + identRef + `)\s*$`)

// item returns the expression that b's select list gives the name of c with AS. It is empty
// without one, for one with arguments, which withArgs reports and which can't be repeated in
// place, and for the rows of several queries, whose ORDER BY sees nothing but the names.
func (b *selectCore) item(c colRef, feats dialect.Feature) (expr string, withArgs bool) {
	if c.tbl != "" || c.name == "" || len(b.sel.Union) > 0 {
		return "", false
	}
	list := slices.Clone(b.sel.ProjectionExprs)
	for _, p := range b.sel.Projection {
		list = append(list, sqlgen.Expr{SQL: p})
	}
	for _, e := range list {
		depth, start := 0, 0
		for i := 0; i <= len(e.SQL); {
			if i == len(e.SQL) || e.SQL[i] == ',' && depth == 0 {
				m := aliasedItem.FindStringSubmatch(e.SQL[start:i])
				if m != nil && strings.EqualFold(strings.Trim(m[2], "\"`[]"), c.name) {
					if len(e.Args) > 0 {
						return "", true
					}
					return m[1], false
				}
				start = i + 1
			}
			if i == len(e.SQL) {
				break
			}
			switch e.SQL[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			i += max(1, sqlgen.OpaqueLen(e.SQL, i, feats))
		}
	}
	return "", false
}

// Into runs b projected onto the given expressions and scans each row into R (a
// result struct whose columns match the projection's names/aliases). It is the
// typed projection terminal — column-validated, dialect-quoted — and pairs with
// GroupBy and the aggregate helpers (SumAs …) for grouped aggregates. For a
// fully custom shape, Raw[R] remains the escape hatch. Under strict scanning
// (liteorm.WithStrictScan) the projection has to fill every readable field of R.
//
// On a set operation (Union and its siblings) the expressions are over the rows of the whole
// of it, and Distinct and DistinctOn choose among their values. Only where an arm has a
// select list of its own, from Project, do they replace the receiver's list alone, and must
// match the arm's. Pluck and PluckRaw do the same.
func Into[T any, R any](ctx context.Context, b *SelectBuilder[T], proj ...Expr) ([]R, error) {
	rows, err := b.core.projected(ctx, proj)
	if err != nil {
		return nil, err
	}
	return scan.All[R](rows, scan.ModeFor(b.core.sess, scan.CheckExact))
}

// projected runs b with proj as its select list.
func (b *selectCore) projected(ctx context.Context, proj []Expr) (liteorm.Rows, error) {
	if len(proj) == 0 {
		return nil, fmt.Errorf("query: Into requires at least one projection expression")
	}
	exprs, err := b.items(proj, b.scoped(proj...))
	if err != nil {
		return nil, err
	}
	return b.queryProjected(ctx, exprs)
}

// items validates exprs against T's columns and renders them for d as a select list of b.
func (b *selectCore) items(exprs []Expr, d dialect.Dialect) ([]sqlgen.Expr, error) {
	if len(b.sel.Joins) > 0 {
		d = beside(d, b.source())
	}
	fields := scan.FieldsOfType(b.model)
	out := make([]sqlgen.Expr, len(exprs))
	for i, e := range exprs {
		if err := e.check(b.model, fields); err != nil {
			return nil, err
		}
		if err := buildParts(e.parts, d); err != nil {
			return nil, err
		}
		out[i].SQL, out[i].Args = e.item(b.mayBeNull, d)
	}
	return out, nil
}

// check returns the error e was made with, or that of a column that fields, those of the
// model t, doesn't have.
func (e Expr) check(t reflect.Type, fields scan.Fields) error {
	if e.err != nil {
		return e.err
	}
	return unknownCol(t, fields, e.cols...)
}

// Pluck projects a single typed column and returns its values as []V —
// column-validated and dialect-quoted — for the common "give me all the emails /
// ids" read without allocating full rows. The slice is empty, not nil, when no row matches.
// It honors the builder's filters/order/limit.
//
// A column whose field has a codec is decoded for a V that can hold the field's value, the
// field's own type, a pointer to it or a sql.Null of it included. Any other V, such as a
// string for a netip.Addr, reads the stored form, and so does an Unvalidated column.
func Pluck[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) ([]V, error) {
	rows, err := b.core.pluck(ctx, col.ref, reflect.TypeFor[V]())
	if err != nil {
		return nil, err
	}
	return scan.Scalars[V](rows)
}

// pluck runs b with the column col as its select list, and returns the rows to be read as
// values of the type v.
func (b *selectCore) pluck(ctx context.Context, col colRef, v reflect.Type) (scan.Rows, error) {
	col = col.followed(b.scoped())
	f := col.expr()
	if err := f.check(b.model, scan.FieldsOfType(b.model)); err != nil {
		return nil, err
	}
	s, a := f.render(b.sess.Dialect())
	rows, err := b.queryProjected(ctx, []sqlgen.Expr{{SQL: s, Args: a}})
	if err != nil {
		return nil, err
	}
	return b.inColumn(rows, col, v), nil
}

// inColumn returns rows, a result of the values of col as the type v, read as col's field
// is, with its codec or its tz option, if col is a column of the model, read from b's source.
func (b *selectCore) inColumn(rows scan.Rows, col colRef, v reflect.Type) scan.Rows {
	if !col.of(b.source()) {
		return rows
	}
	return scan.InColumn(rows, b.model, v, col.name)
}

// PluckRaw projects a single raw scalar expression — not a typed column — and
// returns the values as []V. It is the escape-hatch sibling of Pluck for
// aggregates, functions, or implicit columns (MAX(x), COALESCE(a, b), LENGTH(t),
// rowid, a window expression). The expression is emitted verbatim (not
// column-validated) and may carry "?" markers bound by args; it honors the
// builder's filters/order/limit.
func PluckRaw[T any, V any](ctx context.Context, b *SelectBuilder[T], expr string, args ...any) ([]V, error) {
	rows, err := b.core.queryProjected(ctx, []sqlgen.Expr{{SQL: expr, Args: args, Raw: true}})
	if err != nil {
		return nil, err
	}
	return scan.Scalars[V](rows)
}

// PluckRawFirst is PluckRaw for the first row alone, as SelectBuilder.First is for All: it
// reads one row, and returns liteorm.ErrNoRows when there is none. An aggregate without
// GroupBy always has a row:
//
//	top, err := query.PluckRawFirst[ItemModel, int64](ctx, b, "COALESCE(MAX(updated_count), 0)")
func PluckRawFirst[T any, V any](ctx context.Context, b *SelectBuilder[T], expr string, args ...any) (V, error) {
	var zero V
	rows, err := b.core.limitedTo(1).queryProjected(ctx, []sqlgen.Expr{{SQL: expr, Args: args, Raw: true}})
	if err != nil {
		return zero, err
	}
	vs, err := scan.Scalars[V](rows)
	if err != nil {
		return zero, err
	}
	if len(vs) == 0 {
		return zero, liteorm.ErrNoRows
	}
	return vs[0], nil
}

// Sum is a whole-set aggregate terminal: it runs SELECT SUM(col) over b's
// filters and joins (ignoring its order, limit and offset) and returns the
// scalar. NULL (an aggregate over no rows) returns the zero value. Integers are
// summed in 64 bits, whatever the column's width. The column is validated against
// T unless it is Unvalidated, and qualified when it carries Of. A grouped,
// DISTINCT ON or compound b is an error, for which use Into with SumAs and its
// siblings, and so is a b with a row lock, as it is for SelectBuilder.Count. Avg,
// Min, Max and CountCol work the same way.
//
// Of a field with a codec Sum and Avg add up the stored values, and return them as they are.
func Sum[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[V](ctx, &b.core, aggOf(aggSum, col))
}

// Avg returns AVG(col) over b's rows as a float64, with its fraction for an
// integer column too (see Sum).
func Avg[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (float64, error) {
	return scalarAgg[float64](ctx, &b.core, aggOf(aggAvg, col))
}

// Min returns MIN(col) over b's rows (see Sum). It is the least by the order of the
// database, which for a field with a codec is that of the stored form, and is decoded as
// Pluck decodes it.
func Min[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[V](ctx, &b.core, aggOf(aggMin, col))
}

// Max returns MAX(col) over b's rows (see Sum), the greatest by the order Min goes by.
func Max[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (V, error) {
	return scalarAgg[V](ctx, &b.core, aggOf(aggMax, col))
}

// CountCol returns COUNT(col) over b's rows (COUNT_BIG on SQL Server): the
// number of rows whose col is not NULL (see Sum). Count counts every row.
func CountCol[T any, V any](ctx context.Context, b *SelectBuilder[T], col Column[V]) (int64, error) {
	return scalarAgg[int64](ctx, &b.core, aggOf(aggCount, col))
}

func scalarAgg[R any](ctx context.Context, b *selectCore, agg aggregate) (R, error) {
	rows, err := b.aggregate(ctx, agg, reflect.TypeFor[R]())
	if err != nil {
		var zero R
		return zero, err
	}
	return scanScalar[R](rows)
}

// aggregate runs agg over the rows of b and returns its row, to be read as a value of the
// type v.
func (b *selectCore) aggregate(ctx context.Context, agg aggregate, v reflect.Type) (scan.Rows, error) {
	if err := unknownCol(b.model, scan.FieldsOfType(b.model), agg.col.validated()...); err != nil {
		return nil, err
	}
	agg.col = agg.col.followed(b.scoped())
	sel, err := b.wholeSet(string(agg.fn))
	if err != nil {
		return nil, err
	}
	// A whole-set aggregate can't combine with grouping, DISTINCT ON, or a set
	// operation — use Into for grouped aggregates rather than emit wrong SQL.
	if len(sel.GroupBy) > 0 || len(sel.DistinctOn) > 0 || len(b.sel.Union) > 0 {
		return nil, fmt.Errorf("query: %s is a whole-set aggregate and cannot combine with GroupBy/DistinctOn/set operations — use Into for grouped aggregates", agg.fn)
	}
	selectOnly(&sel, agg.sql(b.sess.Dialect()))
	rows, err := b.run(ctx, sel)
	if err != nil {
		return nil, err
	}
	if agg.fn != aggMin && agg.fn != aggMax { // which return no value of the column
		return rows, nil
	}
	return b.inColumn(rows, agg.col, v), nil
}
