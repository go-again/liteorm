// Package query is liteorm's explicit, generics-first front-end: a typed query
// builder plus a Repo[T] for CRUD, operating against a liteorm.Session (a *DB or
// a transaction) so the same code runs on a connection or inside a tx. It builds
// SQL via internal/sqlgen and maps rows via internal/scan, and imports no
// backend — the driver is wired in at the Session.
//
// Queries are built with typed, column-validated predicates (Filter + Col[V]
// operators, And/Or/Not) for value safety and runtime column checking, with a raw
// Where("frag", args...) escape hatch. Terminals: All, Iter (iter.Seq2),
// First, Count, Exists. Repo[T] has Get/Find/Insert/InsertMany/Update/Delete/
// Upsert; InsertMany uses the backend's BulkInserter (pgx CopyFrom) when present,
// else chunked multi-row VALUES.
package query

import (
	"context"
	"database/sql"
	"fmt"
	"iter"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// readColCache holds the columns reads of a model fill, read-only. It is stamped
// with the naming generation, so switching the naming strategy never serves stale
// column names, and keyed by the model type alone: a FROM name or alias may be
// different on every call.
var readColCache scan.GenCache[reflect.Type, []string]

// columnsOf returns the SELECT list of the model t qualified by table: the columns reads fill,
// without the fields that are not readable (which filters may still name).
func columnsOf(t reflect.Type, table string) []sqlgen.Column {
	names, ok := readColCache.Lookup(t)
	if !ok {
		names = readColCache.Get(t, func() []string { return scan.ReadColumnsOf(t) })
	}
	out := make([]sqlgen.Column, len(names))
	for i, c := range names {
		out[i] = sqlgen.Column{Table: table, Name: c}
	}
	return out
}

// SelectBuilder is a typed SELECT builder. T fixes the result type at compile time.
type SelectBuilder[T any] struct{ core selectCore }

// selectCore is a SelectBuilder without its row type, which it knows at runtime only.
//
// The compiler makes a copy of every method of a generic type for each T that a program
// names, whether it calls the method or not. So the types that a program makes for each of
// its models hold a core like this one, compiled once, which does all the work, and their
// methods stay a line or two that convert to and from T. The few functions marked noinline,
// here and in the orm package, are called by many of these methods, and inlined they would
// be most of what a copy takes.
type selectCore struct {
	model        reflect.Type
	sess         liteorm.Session
	sel          sqlgen.Select
	proj         []Expr // the select list of ProjectExprs, in call order
	preds        []Predicate
	orderTerms   []OrderTerm     // typed + raw ORDER BY terms, in call order
	groupExprs   []Expr          // typed + raw GROUP BY terms, in call order
	distinctOn   []Expr          // DISTINCT ON (cols) — Postgres
	requiredFeat dialect.Feature // dialect features the requested clauses need (gated at build)
	buildErr     error           // a deferred construction error (e.g. an invalid UNION arm)
	outerJoined  bool            // a right or full join adds rows without one of the source
}

// Select starts a typed SELECT over T against sess.
func Select[T any](sess liteorm.Session) *SelectBuilder[T] {
	b := new(SelectBuilder[T])
	b.core.start(sess, reflect.TypeFor[T]())
	return b
}

// start makes b the SELECT of the rows of the model t.
func (b *selectCore) start(sess liteorm.Session, t reflect.Type) {
	b.sess, b.model = sess, t
	b.sel.Table = scan.TableNameOf(t)
	b.sel.Columns = columnsOf(t, b.sel.Table)
	b.buildErr = scan.ModelErrorOf(t, sess.Dialect())
}

// base returns b without its row type, for what takes a builder of any.
func (b *SelectBuilder[T]) base() *selectCore { return &b.core }

// appendRaw appends frag with its args to the clause that to points to, as appendAll does.
//
//go:noinline
func appendRaw(to *[]sqlgen.Expr, frag string, args []any) {
	*to = append(slices.Clip(*to), sqlgen.Expr{SQL: frag, Args: args, Raw: true})
}

// appendAll appends vs to the clause that to points to. It leaves the array of the clause
// alone, which a copy of the builder may share.
//
//go:noinline
func appendAll[E any](to *[]E, vs []E) { *to = append(slices.Clip(*to), vs...) }

// fail records err as the error of building b, unless there is one.
func (b *selectCore) fail(err error) {
	if b.buildErr == nil {
		b.buildErr = err
	}
}

// Where adds a raw AND-joined predicate; frag carries positional "?" markers.
// It is the escape hatch; prefer Filter with typed Column predicates. frag is one
// condition also when it holds an OR: next to another condition it is in parentheses.
//
// In every raw fragment that takes args, a slice or array bound to the whole
// right side of an IN, as in Where("id IN ?", ids), "id IN (?)" or either with
// NOT IN, becomes one parameter per element. An empty one is the empty set, as in
// In and NotIn of no values. Anywhere else, as in "id = ANY(?)", a slice is bound
// as one value, and so is a []byte or a driver.Valuer everywhere.
//
// A column among args is written into the condition as its name instead of being bound, as
// in Where("? < now() - ?::interval", createdAt, "24 hours"): checked against the model,
// quoted, and qualified with the query's own table when there is a join. Another table's
// column says so with Of, and is Unvalidated when the model has none of that name.
// Having and the joins take columns in the same way.
func (b *SelectBuilder[T]) Where(frag string, args ...any) *SelectBuilder[T] {
	appendRaw(&b.core.sel.Where, frag, args)
	return b
}

// Filter adds typed, column-validated predicates (AND-joined with any Where).
func (b *SelectBuilder[T]) Filter(preds ...Predicate) *SelectBuilder[T] {
	appendAll(&b.core.preds, preds)
	return b
}

// Distinct adds SELECT DISTINCT. On a set operation (Union and its siblings) it applies to the
// whole of it, as OrderBy and Limit do, whether it is called before or after: a.UnionAll(b)
// with it returns each row once. An arm that is passed to one can have a Distinct of its own;
// for the receiver's own rows alone, put it in a FromSubquery.
func (b *SelectBuilder[T]) Distinct() *SelectBuilder[T] {
	b.core.sel.Distinct = true
	return b
}

// Having adds a raw HAVING predicate (AND-joined); frag carries "?" markers.
func (b *SelectBuilder[T]) Having(frag string, args ...any) *SelectBuilder[T] {
	appendRaw(&b.core.sel.Having, frag, args)
	return b
}

// Join adds a raw join clause, e.g. "JOIN orders ON orders.user_id = users.id".
// The clause may carry "?" markers bound by args (rare in ON, but supported).
func (b *SelectBuilder[T]) Join(clause string, args ...any) *SelectBuilder[T] {
	b.core.join(clause, args)
	return b
}

func (b *selectCore) join(clause string, args []any) {
	b.outerJoined = b.outerJoined || outerJoins.MatchString(clause)
	appendRaw(&b.sel.Joins, clause, args)
}

// outerJoins matches a raw join that keeps the rows of its right side.
var outerJoins = regexp.MustCompile(`(?i)\b(RIGHT|FULL)\s+(OUTER\s+)?JOIN\b`)

// JoinKind is the kind of a join that JoinAs, JoinSubquery and JoinLateral render. A value
// other than the constants below is a build error.
type JoinKind string

// The join kinds.
const (
	// InnerJoin keeps the rows that match on both sides.
	InnerJoin JoinKind = "INNER JOIN"
	// LeftJoin keeps every row of the left side, matched or not.
	LeftJoin JoinKind = "LEFT JOIN"
	// RightJoin keeps every row of the right side, matched or not.
	RightJoin JoinKind = "RIGHT JOIN"
	// FullJoin keeps every row of both sides, matched or not. It is gated by
	// FeatFullJoin: a build error on MySQL.
	FullJoin JoinKind = "FULL JOIN"
	// CrossJoin pairs every row of the left side with every row of the right
	// side. It takes no ON condition.
	CrossJoin JoinKind = "CROSS JOIN"
)

// check validates a join of kind k with the ON condition on and nargs bound
// args, and returns the dialect feature the join needs.
func (k JoinKind) check(on string, nargs int) (dialect.Feature, error) {
	switch k {
	case InnerJoin, LeftJoin, RightJoin, FullJoin:
		if on == "" {
			return 0, fmt.Errorf("query: %s needs an ON condition", string(k))
		}
		if k == FullJoin {
			return dialect.FeatFullJoin, nil
		}
		return 0, nil
	case CrossJoin:
		if on != "" || nargs > 0 {
			return 0, fmt.Errorf("query: CROSS JOIN takes no ON condition")
		}
		return 0, nil
	}
	return 0, fmt.Errorf("query: unknown join kind %q", string(k))
}

// addsRows reports whether a join of kind k has rows without one of the left side.
func (k JoinKind) addsRows() bool { return k == RightJoin || k == FullJoin }

// InnerJoin adds an INNER JOIN of table: the table identifier is quoted by the
// dialect, so it holds no alias (see JoinAs), the ON condition is raw SQL (it
// spans tables) and may carry "?" markers bound by args. An empty ON condition
// is a build error. LeftJoin, RightJoin and FullJoin take the same arguments.
func (b *SelectBuilder[T]) InnerJoin(table, on string, args ...any) *SelectBuilder[T] {
	b.core.joinTable(InnerJoin, table, on, args)
	return b
}

// LeftJoin adds a LEFT JOIN of table, keeping every row of the left side; its
// arguments are those of InnerJoin.
func (b *SelectBuilder[T]) LeftJoin(table, on string, args ...any) *SelectBuilder[T] {
	b.core.joinTable(LeftJoin, table, on, args)
	return b
}

// RightJoin adds a RIGHT JOIN of table, keeping every row of the right side;
// its arguments are those of InnerJoin.
func (b *SelectBuilder[T]) RightJoin(table, on string, args ...any) *SelectBuilder[T] {
	b.core.joinTable(RightJoin, table, on, args)
	return b
}

// FullJoin adds a FULL JOIN of table, keeping every row of both sides; its
// arguments are those of InnerJoin. It is a build error on a dialect without
// [dialect.FeatFullJoin].
func (b *SelectBuilder[T]) FullJoin(table, on string, args ...any) *SelectBuilder[T] {
	b.core.joinTable(FullJoin, table, on, args)
	return b
}

// JoinAs joins table under a name of its own in the query, `<kind> table AS alias ON <on>`,
// for a short name or to join a table twice, or with itself:
//
//	query.Select[User](db).JoinAs(query.LeftJoin, "g", "grants", "g.user_id = users.id")
//
// Its columns are those Of(alias). Table and alias are quoted by the dialect; on is raw SQL and
// may carry "?" markers bound by args, as in InnerJoin. A CrossJoin takes no on.
func (b *SelectBuilder[T]) JoinAs(kind JoinKind, alias, table, on string, args ...any) *SelectBuilder[T] {
	b.core.joinAs(kind, alias, table, on, args)
	return b
}

// CrossJoin adds a CROSS JOIN of the (quoted) table.
func (b *SelectBuilder[T]) CrossJoin(table string) *SelectBuilder[T] {
	b.core.crossJoin(table)
	return b
}

func (b *selectCore) crossJoin(table string) {
	appendRaw(&b.sel.Joins, string(CrossJoin)+" "+string(b.sess.Dialect().QuoteIdent(nil, table)), nil)
}

func (b *selectCore) joinTable(kind JoinKind, table, on string, args []any) {
	if name, alias := b.aliasIn(table, on); alias != "" {
		b.fail(fmt.Errorf("query: %s of %q: a table is joined by its name alone, and the ON condition uses %s as an alias; write JoinAs with the alias %q and the table %q", string(kind), table, alias, alias, name))
		return
	}
	b.joinNamed(kind, string(b.sess.Dialect().QuoteIdent(nil, table)), on, args)
}

func (b *selectCore) joinAs(kind JoinKind, alias, table, on string, args []any) {
	if table == "" || alias == "" {
		b.fail(fmt.Errorf("query: JoinAs needs a table and an alias, got %q and %q", table, alias))
		return
	}
	d := b.sess.Dialect()
	b.joinNamed(kind, string(d.QuoteIdent(append(d.QuoteIdent(nil, table), " AS "...), alias)), on, args)
}

// aliasIn splits table into a name and an alias when it was meant as both, as in "grants g" or
// "grants AS g". A table's name can have a space, so only an on that qualifies a column with
// the last word, which nothing else in the query is called, tells.
func (b *selectCore) aliasIn(table, on string) (name, alias string) {
	m := aliasedTable.FindStringSubmatch(table)
	if m == nil || hasWord(on, table) || !regexp.MustCompile("(?i)(^|[^\\w$.])[\"`\\[]?"+regexp.QuoteMeta(m[2])+"[\"`\\]]?\\s*\\.").MatchString(on) {
		return "", ""
	}
	if s := b.scope(); s.reads(m[2], b.sess.Dialect().Features()) || strings.EqualFold(s.source, m[2]) {
		return "", ""
	}
	return m[1], m[2]
}

// aliasedTable matches a table with an alias, in its two spellings.
var aliasedTable = regexp.MustCompile(`(?i)^\s*(\S.*?)(?:\s+AS)?\s+(\w+)\s*$`)

// joinNamed joins source, a quoted table with an alias or without.
func (b *selectCore) joinNamed(kind JoinKind, source, on string, args []any) {
	feat, err := kind.check(on, len(args))
	if err != nil {
		b.fail(err)
		return
	}
	b.requiredFeat |= feat
	b.outerJoined = b.outerJoined || kind.addsRows()
	clause := string(kind) + " " + source
	if on != "" {
		clause += " ON " + on
	}
	appendRaw(&b.sel.Joins, clause, args)
}

// Project overrides the SELECT list with raw expressions, sent as written — used to select
// a single column for an IN subquery, or specific columns/aggregates. With no
// Project the model's readable columns are selected (a field that is not
// readable, orm writeonly or gorm ->:false, is left out).
func (b *SelectBuilder[T]) Project(exprs ...string) *SelectBuilder[T] {
	b.core.project(exprs)
	return b
}

// ProjectExprs overrides the SELECT list with typed expressions, as Into takes them: columns,
// aggregates, window functions, scalar subqueries, and raw ones with arguments. The columns
// are validated against the model and quoted by the dialect. It is for a query that is read by
// another one: a subquery, a derived table, a common table expression or an arm of a set
// operation. To read the rows into a struct of their own, use Into, which has a select list
// itself and leaves this one out.
//
//	ranked := query.Select[Score](db).ProjectExprs(
//		user.Expr(),
//		query.RowNumber().Over(query.NewWindow().PartitionBy(game.Expr()).OrderBy(query.Desc(points)), "place"),
//	)
//	best, err := query.FromSubquery[Placed](db, "ranked", ranked).Filter(place.Le(3)).All(ctx)
//
// The name an expression has in the result is that of its column, or the one that As gives it.
// Calls of ProjectExprs and Project add up.
func (b *SelectBuilder[T]) ProjectExprs(exprs ...Expr) *SelectBuilder[T] {
	b.core.projectExprs(exprs)
	return b
}

func (b *selectCore) project(items []string) {
	if len(b.proj) == 0 {
		appendAll(&b.sel.Projection, items)
		return
	}
	exprs := make([]Expr, len(items))
	for i, item := range items {
		exprs[i] = RawExpr(item)
	}
	appendAll(&b.proj, exprs)
}

func (b *selectCore) projectExprs(exprs []Expr) {
	if len(exprs) == 0 {
		return
	}
	raw := b.sel.Projection
	b.sel.Projection = nil
	for _, item := range raw {
		appendAll(&b.proj, []Expr{RawExpr(item)})
	}
	appendAll(&b.proj, exprs)
}

// projects reports whether b has a select list of its own.
func (b *selectCore) projects() bool {
	return len(b.proj) > 0 || len(b.sel.Projection) > 0 || len(b.sel.ProjectionExprs) > 0
}

// selectOnly makes item the select list of sel.
func selectOnly(sel *sqlgen.Select, item string) {
	sel.Columns, sel.ProjectionExprs, sel.Projection = nil, nil, []string{item}
}

// Union appends `other` as a UNION arm (duplicate rows removed). other must
// produce the same column shape as the receiver. The receiver's ORDER BY,
// LIMIT, OFFSET, row lock and WITH apply to the whole compound; an arm that
// carries any of its own is a build error. A row lock then locks the rows of
// every arm; it is gated by [dialect.FeatCompoundRowLock] (MySQL, SQL Server).
func (b *SelectBuilder[T]) Union(other *SelectBuilder[T]) *SelectBuilder[T] {
	b.core.compound(&other.core, sqlgen.SetUnion, false)
	return b
}

// UnionAll is Union but keeps duplicate rows.
func (b *SelectBuilder[T]) UnionAll(other *SelectBuilder[T]) *SelectBuilder[T] {
	b.core.compound(&other.core, sqlgen.SetUnion, true)
	return b
}

// Limit sets a row limit. Limit(0) returns no rows on every backend; a
// negative limit is a build error.
func (b *SelectBuilder[T]) Limit(n int) *SelectBuilder[T] {
	b.core.sel.Limit, b.core.sel.HasLimit = n, true
	return b
}

// Offset sets a row offset: the first n rows are skipped. It needs no Limit:
// on a backend whose OFFSET must follow a LIMIT the query renders the largest
// one. A negative offset is a build error.
func (b *SelectBuilder[T]) Offset(n int) *SelectBuilder[T] {
	b.core.sel.Offset, b.core.sel.HasOffset = n, true
	return b
}

// checkPaging rejects a negative limit or offset.
func checkPaging(sel sqlgen.Select) error {
	if sel.HasLimit && sel.Limit < 0 {
		return fmt.Errorf("query: negative limit %d", sel.Limit)
	}
	if sel.HasOffset && sel.Offset < 0 {
		return fmt.Errorf("query: negative offset %d", sel.Offset)
	}
	return nil
}

// resolved returns a copy of the select with typed predicates validated against
// T's columns and rendered into the WHERE list, and the typed ORDER BY / GROUP BY
// terms validated and rendered into their clauses.
func (b *selectCore) resolved() (sqlgen.Select, error) { return b.resolvedOn(b.scoped()) }

// resolvedOn is resolved for d, the dialect of b's session or one that wraps it. A query that
// becomes a part of another one before that is complete takes its session's: a column with a
// table may then be one of the other query.
func (b *selectCore) resolvedOn(d dialect.Dialect) (sqlgen.Select, error) {
	if len(b.proj) > 0 && b.buildErr == nil {
		items, err := b.items(b.proj, d)
		if err != nil {
			return b.sel, err
		}
		return b.projecting(items).resolvedOn(d)
	}
	if len(b.sel.Union) > 0 && (b.sel.Distinct || len(b.distinctOn) > 0) {
		whole, err := b.distinctWhole(d)
		if err != nil {
			return b.sel, err
		}
		return whole.resolvedOn(d)
	}
	sel := b.sel
	if b.buildErr != nil {
		return sel, b.buildErr
	}
	if err := checkPaging(sel); err != nil {
		return sel, err
	}
	if err := b.checkFeatures(d); err != nil {
		return sel, err
	}
	if b.leavesLockOut(d) {
		sel.Lock = nil
	}
	sel.OrderBy = append([]string{}, b.sel.OrderBy...)
	sel.GroupBy = append([]string{}, b.sel.GroupBy...)
	if len(b.preds) == 0 && len(b.orderTerms) == 0 && len(b.groupExprs) == 0 && len(b.distinctOn) == 0 &&
		!hasColumnArg(b.sel.Where) && !hasColumnArg(b.sel.Having) && !hasColumnArg(b.sel.Joins) {
		sel.Where = append([]sqlgen.Expr{}, b.sel.Where...)
		return sel, nil
	}
	fields := scan.FieldsOfType(b.model)
	if len(b.sel.Joins) > 0 {
		d = beside(d, b.source())
	}
	where, err := renderPreds(b.model, b.sel.Where, b.preds, b.source(), fields, d)
	if err != nil {
		return sel, err
	}
	sel.Where = where
	if hasColumnArg(b.sel.Joins) {
		if sel.Joins, err = nameConditions(b.model, b.sel.Joins, fields, d); err != nil {
			return sel, err
		}
	}
	if hasColumnArg(b.sel.Having) {
		if sel.Having, err = nameConditions(b.model, b.sel.Having, fields, d); err != nil {
			return sel, err
		}
	}
	if err := b.renderClauses(&sel, fields, d); err != nil {
		return sel, err
	}
	return sel, nil
}

// source is the name the query's own rows go by: its table, or the alias of the
// derived table it reads.
func (b *selectCore) source() string {
	if b.sel.FromSubquery != nil {
		return b.sel.FromAlias
	}
	return b.sel.Table
}

// renderPreds appends the typed predicates to a copy of base, the raw conditions — each validated
// against the model's fields and rendered for the dialect, its values bound as
// columns of table — returning the combined WHERE list. Shared by the Select,
// Update, and Delete builders.
func renderPreds(t reflect.Type, base []sqlgen.Expr, preds []Predicate, table string, fields scan.Fields, d dialect.Dialect) ([]sqlgen.Expr, error) {
	out, err := nameConditions(t, base, fields, d)
	if err != nil {
		return nil, err
	}
	for _, p := range preds {
		if err := checkPred(t, p, fields, d); err != nil {
			return nil, err
		}
		s, a := p.render(d)
		if err := bindArgs(a, fields, table, d); err != nil {
			return nil, err
		}
		out = append(out, castJSON(d, sqlgen.Expr{SQL: s, Args: a}))
	}
	return out, nil
}

// checkPred runs the per-predicate validity checks (captured construction error,
// unknown column or one whose field does not suit the predicate, unsupported
// dialect feature, a subquery that can't be built).
// The dialect may be nil to skip the dialect checks (dialect-independent column
// validation for subqueries).
func checkPred(t reflect.Type, p Predicate, fields scan.Fields, d dialect.Dialect) error {
	if err := p.problem(); err != nil {
		return err
	}
	for _, c := range p.cols {
		if !fields.Has(c) {
			return unknownColErr(t, c)
		}
	}
	for _, c := range p.fits {
		if f, ok := fields.Of(c.col); ok {
			if why := c.misfit(f); why != "" {
				return fmt.Errorf("query: column %q of table %q %s", c.col, scan.TableNameOf(t), why)
			}
		}
	}
	if d == nil {
		return nil
	}
	if p.feat != 0 && !d.Features().Has(p.feat) {
		return unsupported.Mark(fmt.Errorf("query: predicate requires a SQL feature the %s dialect does not support", d.Name()))
	}
	return buildParts(p.parts, d)
}

// validateColumns runs the dialect-independent column + error checks on this
// builder's predicates. It powers subquery validation (a subquery is validated
// eagerly when it is placed in a predicate, so the outer query reports the error
// before rendering).
func (b *selectCore) validateColumns() error {
	if b.buildErr != nil {
		return b.buildErr
	}
	fields := scan.FieldsOfType(b.model)
	for _, e := range b.proj {
		if err := e.check(b.model, fields); err != nil {
			return err
		}
	}
	for _, p := range b.preds {
		if err := checkPred(b.model, p, fields, nil); err != nil {
			return err
		}
	}
	return nil
}

// featUnion is the OR of every predicate's required feature, propagated to an
// enclosing subquery predicate so the outer feature gate catches it.
func (b *selectCore) featUnion() dialect.Feature {
	var f dialect.Feature
	for _, p := range b.preds {
		f |= p.feat
	}
	return f
}

// fragment renders this builder as a subquery body using "?" placeholders, so an
// enclosing query renumbers them for its dialect. Identifiers and limits still
// render through the real dialect.
func (b *selectCore) fragment(d dialect.Dialect) (string, []any, error) {
	sel, err := b.resolvedOn(b.within(d))
	if err != nil {
		return "", nil, err
	}
	return sel.Build(sqlgen.MarkerDialect{Dialect: plainDialect(d)})
}

// values is fragment for a subquery whose column is read by its place, so that its name can
// change (see [sqlgen.Select.AliasShadowing]).
func (b *selectCore) values(d dialect.Dialect) (string, []any, error) {
	sel, err := b.resolvedOn(b.within(d))
	if err != nil {
		return "", nil, err
	}
	d = sqlgen.MarkerDialect{Dialect: plainDialect(d)}
	sel, _ = sel.AliasShadowing(d)
	return sel.Build(d)
}

func (b *selectCore) buildSQL() (string, []any, error) {
	sel, err := b.resolved()
	if err != nil {
		return "", nil, err
	}
	q, args, _, err := b.build(sel)
	return q, args, err
}

// ExplainPlan returns the query's execution plan (EXPLAIN QUERY PLAN) without
// running the query itself. It builds the same SQL All would run and explains it,
// so it works everywhere the query does — local or over a remote backend. Only
// dialects that support query plans (SQLite) return one; others error.
func (b *SelectBuilder[T]) ExplainPlan(ctx context.Context) (*liteorm.Plan, error) {
	return b.core.explainPlan(ctx)
}

func (b *selectCore) explainPlan(ctx context.Context) (*liteorm.Plan, error) {
	q, args, err := b.buildSQL()
	if err != nil {
		return nil, err
	}
	return liteorm.ExplainPlan(ctx, b.sess, q, args...)
}

// All runs the query and returns all rows as typed T, an empty, non-nil slice when
// there is none. An error part way through the rows returns nil.
func (b *SelectBuilder[T]) All(ctx context.Context) ([]T, error) {
	out := []T{}
	if err := b.core.all(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// all appends the rows of b to the slice of the model that out points to.
func (b *selectCore) all(ctx context.Context, out any) error {
	scan.MustBeModel(b.model, reflect.TypeOf(out).Elem().Elem())
	rows, err := b.query(ctx)
	if err != nil {
		return err
	}
	return scan.AllInto(rows, out, b.readMode())
}

// readMode is how the rows of b are read as T. Under strict scanning, the default
// select list is T's readable columns, so both sets have to match; a list given to
// Project may leave fields out on purpose.
func (b *selectCore) readMode() scan.Mode {
	if b.projects() {
		return scan.ModeFor(b.sess, scan.CheckColumns)
	}
	return scan.ModeFor(b.sess, scan.CheckExact)
}

// Iter returns the query's rows as a sequence that streams them lazily. The
// query is built by Iter but runs when the sequence is ranged, so a sequence that
// is never ranged holds no connection, and ranging it again runs the query again.
// The rows are closed when the loop ends, early or not. An error, of building the
// query included, is yielded with a zero T. Once ctx is done no further row is
// yielded, whatever the driver has buffered: the sequence ends with ctx's error,
// unless every row was already read. Range the sequence on one goroutine.
func (b *SelectBuilder[T]) Iter(ctx context.Context) iter.Seq2[T, error] {
	each := b.core.each(ctx)
	return func(yield func(T, error) bool) {
		var v T
		each(&v, func(err error) bool { return yield(v, err) })
	}
}

// each builds b and returns a function that runs it: it reads each row into the struct dst
// points to and then calls yield, as scan.Each does.
func (b *selectCore) each(ctx context.Context) func(dst any, yield func(error) bool) {
	sel, err := b.resolved()
	if err != nil {
		return func(_ any, yield func(error) bool) { yield(err) }
	}
	q, args, names, err := b.build(sel)
	if err != nil {
		return func(_ any, yield func(error) bool) { yield(err) }
	}
	model, sess, mode := b.model, b.sess, b.readMode()
	return func(dst any, yield func(error) bool) {
		scan.MustBeModel(model, reflect.TypeOf(dst).Elem())
		rows, err := send(ctx, sess, q, args, names)
		if err != nil {
			yield(err)
			return
		}
		scan.Each(ctx, rows, dst, mode, yield)
	}
}

// query resolves and runs the query as built.
func (b *selectCore) query(ctx context.Context) (liteorm.Rows, error) {
	sel, err := b.resolved()
	if err != nil {
		return nil, err
	}
	return b.run(ctx, sel)
}

// queryProjected resolves the query and runs it with its select list replaced
// by exprs, keeping its filters, order and paging. A set operation whose arms read the
// model's columns becomes a derived table, since replacing the list of its first arm alone
// would put that beside other columns of the rest, and Distinct and DistinctOn then choose
// among the values of exprs. Arms with a list of their own are made to go with exprs.
func (b *selectCore) queryProjected(ctx context.Context, exprs []sqlgen.Expr) (liteorm.Rows, error) {
	if len(b.sel.Union) > 0 && !slices.ContainsFunc(b.sel.Union, func(a sqlgen.CompoundTerm) bool {
		return len(a.Select.Projection)+len(a.Select.ProjectionExprs) > 0
	}) {
		whole := *b
		whole.proj, whole.sel.Projection, whole.sel.Columns = nil, nil, columnsOf(b.model, b.source())
		src, err := whole.rowSource(b.sess)
		if err != nil {
			return nil, err
		}
		src.sel.Columns, src.sel.ProjectionExprs = nil, exprs
		return b.run(ctx, src.sel)
	}
	return b.projecting(exprs).query(ctx)
}

// projecting returns b with items as its select list.
func (b *selectCore) projecting(items []sqlgen.Expr) *selectCore {
	p := *b
	p.proj, p.sel.Columns, p.sel.ProjectionExprs = nil, nil, items
	return &p
}

// build renders sel, a resolved copy of the builder's select, as a statement for the
// session's dialect. names has the names that columns of its result are to be read by instead
// of their own (see [sqlgen.Select.AliasShadowing]).
func (b *selectCore) build(sel sqlgen.Select) (q string, args []any, names map[string]string, err error) {
	sel, names = sel.AliasShadowing(b.sess.Dialect())
	q, args, err = sel.Build(b.sess.Dialect())
	return q, args, names, err
}

// run builds sel, a resolved copy of the builder's select, for the session's
// dialect and runs it.
func (b *selectCore) run(ctx context.Context, sel sqlgen.Select) (liteorm.Rows, error) {
	q, args, names, err := b.build(sel)
	if err != nil {
		return nil, err
	}
	return send(ctx, b.sess, q, args, names)
}

// send runs a statement of build in sess.
func send(ctx context.Context, sess liteorm.Session, q string, args []any, names map[string]string) (liteorm.Rows, error) {
	rows, err := sess.Query(ctx, q, args...)
	if err != nil || names == nil {
		return rows, err
	}
	return namedRows{Rows: rows, names: names}, nil
}

// namedRows are rows with other names for the columns that names has.
type namedRows struct {
	liteorm.Rows
	names map[string]string
}

func (r namedRows) Columns() ([]string, error) {
	cols, err := r.Rows.Columns()
	if err != nil {
		return nil, err
	}
	cols = slices.Clone(cols)
	for i, col := range cols {
		if name, ok := r.names[col]; ok {
			cols[i] = name
		}
	}
	return cols, nil
}

// wholeSet resolves b for terminal, an aggregate over every matching row, without
// what never changes one: the order, limit and offset. A row lock is an error, since
// Postgres refuses it on an aggregate, and leaving it out would go unnoticed. The
// builder's own lock counts, not that of the resolved select, which has none where the
// session leaves it out: a program finds the error on SQLite too.
func (b *selectCore) wholeSet(terminal string) (sqlgen.Select, error) {
	sel, err := b.resolved()
	if err != nil {
		return sel, err
	}
	if b.sel.Lock != nil {
		return sel, fmt.Errorf("query: %s cannot lock the rows it reads — lock them with All or Pluck, or one of them with Exists, in the same transaction, and call %s without the lock", terminal, terminal)
	}
	sel.OrderBy, sel.HasLimit, sel.HasOffset = nil, false, false
	return sel, nil
}

// overCompound returns a select of item over the rows of the compound, grouped or
// DISTINCT query sel as a derived table. Its WITH moves to the outer statement (a
// derived table can't carry one on every backend), and a plain column reference in a
// raw select list gets a positional alias, since a derived table's column names must
// be unique (a join projecting a.id and b.id).
func overCompound(sel sqlgen.Select, item string, d dialect.Dialect) sqlgen.Select {
	with := sel.With
	sel.With = nil
	sel.Projection = aliasColumnRefs(sel.Projection, d)
	if len(sel.ProjectionExprs) > 0 {
		texts := make([]string, len(sel.ProjectionExprs))
		for i, e := range sel.ProjectionExprs {
			texts[i] = e.SQL
		}
		sel.ProjectionExprs = slices.Clone(sel.ProjectionExprs)
		for i, text := range aliasColumnRefs(texts, d) {
			sel.ProjectionExprs[i].SQL = text
		}
	}
	return sqlgen.Select{With: with, FromSubquery: &sel, FromAlias: "_cnt", Projection: []string{item}}
}

// scanScalar reads the first column of the first row of rows and closes them.
// No row, or NULL, yields R's zero value.
func scanScalar[R any](rows scan.Rows) (R, error) {
	defer func() { _ = rows.Close() }()
	var v sql.Null[R]
	if rows.Next() {
		if err := rows.Scan(&v); err != nil {
			var zero R
			return zero, err
		}
	}
	return v.V, rows.Err()
}

// First returns the first matching row, or liteorm.ErrNoRows. It limits only
// the statement it runs: the builder keeps its own limit, so it can be reused.
func (b *SelectBuilder[T]) First(ctx context.Context) (T, error) {
	var v T
	err := b.core.first(ctx, &v)
	return v, err
}

// first reads the first row of b into the struct of the model that dst points to.
func (b *selectCore) first(ctx context.Context, dst any) error {
	scan.MustBeModel(b.model, reflect.TypeOf(dst).Elem())
	rows, err := b.limitedTo(1).query(ctx)
	if err != nil {
		return err
	}
	found, err := scan.First(rows, dst, b.readMode())
	if err == nil && !found {
		err = liteorm.ErrNoRows
	}
	return err
}

// limitedTo returns a copy of b that reads at most n rows.
func (b *selectCore) limitedTo(n int) *selectCore {
	c := *b // the limit is a scalar, so a shallow copy shares nothing that changes
	c.sel.Limit, c.sel.HasLimit = n, true
	return &c
}

// Count returns the number of matching rows (ignoring order/limit/offset), of a grouped
// query that of its groups. A query with a row lock (ForUpdate, ForNoKeyUpdate, ForShare,
// ForKeyShare, SkipLocked, NoWait) is an error, since not every database locks the rows it counts:
// lock them with All or Pluck, or one of them with Exists.
func (b *SelectBuilder[T]) Count(ctx context.Context) (int64, error) {
	return b.core.count(ctx)
}

func (b *selectCore) count(ctx context.Context) (int64, error) {
	sel, err := b.wholeSet("Count")
	if err != nil {
		return 0, err
	}
	d := b.sess.Dialect()
	if len(sel.Union) > 0 || len(sel.GroupBy) > 0 || sel.Distinct || len(sel.DistinctOn) > 0 {
		// Swapping the projection would count something else, except that of a grouped
		// query that has none of its own: the model's columns, which few servers select
		// from a group.
		if len(sel.Union) == 0 && !sel.Distinct && len(sel.DistinctOn) == 0 && len(sel.Projection)+len(sel.ProjectionExprs) == 0 {
			selectOnly(&sel, "1 AS n")
		}
		sel = overCompound(sel, sqlgen.CountRows(d), d)
	} else {
		selectOnly(&sel, sqlgen.CountRows(d))
	}
	rows, err := b.run(ctx, sel)
	if err != nil {
		return 0, err
	}
	return scanScalar[int64](rows)
}

// Exists reports whether any row matches (ignoring order/limit/offset). It reads one
// row, SELECT 1 … LIMIT 1, rather than counting them.
//
// With a row lock such as ForUpdate it locks the row it finds, one of the matching rows
// where there are several, and none when it returns false. On a compound query it
// locks what the lock does there (see ForUpdate). With SkipLocked it reports whether
// a row is free, and locks it.
func (b *SelectBuilder[T]) Exists(ctx context.Context) (bool, error) {
	return b.core.exists(ctx)
}

func (b *selectCore) exists(ctx context.Context) (bool, error) {
	sel, err := b.resolved()
	if err != nil {
		return false, err
	}
	switch {
	case len(sel.Union) > 0 && sel.Lock == nil:
		sel.OrderBy, sel.HasLimit, sel.HasOffset = nil, false, false
		sel = overCompound(sel, "1", b.sess.Dialect())
	case len(sel.Union) > 0, len(sel.GroupBy) > 0 && b.projects():
		// The arms need their select lists, and a HAVING may name an item of its own.
	default:
		// DISTINCT doesn't change whether there is a row, and some databases refuse
		// it with a lock. SQLite takes a HAVING without GROUP BY only with an
		// aggregate in the select list.
		sel.Distinct, sel.DistinctOn = false, nil
		selectOnly(&sel, "1")
		if len(sel.Having) > 0 && len(sel.GroupBy) == 0 {
			sel.Projection = []string{sqlgen.CountRows(b.sess.Dialect())}
		}
	}
	sel.OrderBy, sel.HasOffset = nil, false
	sel.HasLimit, sel.Limit = true, 1
	rows, err := b.run(ctx, sel)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		found = true
	}
	return found, rows.Err()
}

// Raw runs a raw SQL query and returns its rows as typed T (the escape hatch), an empty,
// non-nil slice when there is none.
//
// A struct T is filled by column name. A result column no field maps to is
// discarded and a field with no result column keeps its zero value, unless the
// session scans strictly (liteorm.WithStrictScan): then either is an error.
//
// Any other T, a time.Time and a type that implements sql.Scanner included, is
// read from a single column, as Pluck reads one: a result of several columns is
// an error, and so is a NULL a T cannot hold.
//
// The query is sent as written, so its placeholders are the backend's own: $1 on
// Postgres, @p1 on SQL Server, ? on SQLite and MySQL. RawWithMarkers takes "?"
// markers on every backend.
func Raw[T any](ctx context.Context, sess liteorm.Session, query string, args ...any) ([]T, error) {
	if !scan.OneColumn(reflect.TypeFor[T]()) {
		out := []T{}
		if err := rowsInto(ctx, sess, &out, query, args); err != nil {
			return nil, err
		}
		return out, nil
	}
	rows, err := sess.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scan.Scalars[T](rows)
}

// RawWithMarkers is Raw for a query whose parameters are "?" markers on every
// backend: they are rendered as the dialect's placeholders, as in a builder
// fragment such as Where's. A ? in a string literal, a quoted identifier or a
// comment is left as it is, and "??" writes a ? that is an operator, as in
// `data ?? 'k'` for the jsonb operator of Postgres. A slice after an IN becomes
// one parameter per element, as it does in Where. A query with another number of
// markers than args is an error, and is not sent.
func RawWithMarkers[T any](ctx context.Context, sess liteorm.Session, query string, args ...any) ([]T, error) {
	q, bound, err := sqlgen.RenderMarkers(sess.Dialect(), query, args)
	if err != nil {
		return nil, err
	}
	return Raw[T](ctx, sess, q, bound...)
}

// ExecWithMarkers runs a statement that returns no rows, as the session's
// Exec does, with its parameters written as RawWithMarkers takes them.
func ExecWithMarkers(ctx context.Context, sess liteorm.Session, query string, args ...any) (liteorm.Result, error) {
	q, bound, err := sqlgen.RenderMarkers(sess.Dialect(), query, args)
	if err != nil {
		return nil, err
	}
	return sess.Exec(ctx, q, bound...)
}

// rowsInto runs a query and appends one struct per row, filled by column name, to the slice
// that out points to.
func rowsInto(ctx context.Context, sess liteorm.Session, out any, query string, args []any) error {
	rows, err := sess.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	return scan.AllInto(rows, out, scan.ModeFor(sess, scan.CheckExact))
}

// columnRef matches a select-list item that is a plain, optionally qualified,
// column reference — name, t.name, "t"."name", `t`.`name` or [t].[name] — the
// items whose result column is named after the column, so two of them can
// share a name.
var columnRef = regexp.MustCompile(`^\s*(?:` + identRef + `\s*\.\s*)?` + identRef + `\s*$`)

// identRef matches one identifier, bare or quoted in any dialect's quotes.
const identRef = `(?:[A-Za-z_][A-Za-z0-9_$]*|"[^"]+"|` + "`[^`]+`" + `|\[[^\]]+\])`

// aliasColumnRefs returns proj with each plain column reference aliased by its
// position (_c1, _c2, …), leaving any other item (an expression, an aliased
// item, a star) as it is. It is used where proj becomes a derived table, whose
// column names must be unique.
func aliasColumnRefs(proj []string, d dialect.Dialect) []string {
	var out []string
	for i, p := range proj {
		if !columnRef.MatchString(p) {
			continue
		}
		if out == nil {
			out = slices.Clone(proj)
		}
		out[i] = p + " AS " + string(d.QuoteIdent(nil, "_c"+strconv.Itoa(i+1)))
	}
	if out == nil {
		return proj
	}
	return out
}
