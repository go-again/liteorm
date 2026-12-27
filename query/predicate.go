package query

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
)

// Predicate is a typed, dialect-quoted WHERE/HAVING condition built from Column
// operators and the And/Or/Not combinators. The columns it references are
// validated against the model's schema when the predicate is added to a query
// (an unknown column is an error, not silent). This gives compile-time *value*
// safety and runtime *column* validation today; codegen (liteorm gen) will later
// emit the same Column[V] tokens for compile-time column safety too.
type Predicate struct {
	render func(d dialect.Dialect) (sql string, args []any)
	cols   []string
	// fits check that the field of a column suits the predicate (see fieldCheck).
	fits []fieldCheck
	// feat, when non-zero, is a dialect Feature the predicate requires (e.g.
	// FeatJSONB for jsonb containment, FeatArray for array operators). The query
	// builder rejects the predicate on a dialect that lacks it, so a
	// Postgres-only operator fails loudly at build time rather than as opaque
	// SQL at the database.
	feat dialect.Feature
	// err is a construction-time error (e.g. an invalid subquery) captured so it
	// can surface from the query builder before any SQL is rendered.
	err error
	// parts are the subqueries and raw conditions the predicate renders. Each is
	// built for the query's dialect before the predicate renders, so one that can't
	// be built fails the enclosing query with its own error.
	parts []fragmenter
	// truth is the predicate's value when it is the same for every row; nil is one
	// that depends on the row.
	truth func(dialect.Dialect) truth
}

// fragmenter is a piece of SQL that is built for a dialect.
type fragmenter interface {
	fragment(d dialect.Dialect) (string, []any, error)
}

// problem is the error of a predicate that can't be rendered: the one it was made with, or
// that it is the zero value, which is no condition.
func (p Predicate) problem() error {
	if p.err == nil && p.render == nil {
		return errors.New("query: a Predicate without a condition (its zero value); use And() for one that is true for every row")
	}
	return p.err
}

// truthOn is the truth of p on d.
func (p Predicate) truthOn(d dialect.Dialect) truth {
	if p.truth == nil {
		return truthDepends
	}
	return p.truth(d)
}

// sameTruth is the truth of a predicate that is t on every dialect.
func sameTruth(t truth) func(dialect.Dialect) truth {
	if t == truthDepends {
		return nil
	}
	return func(dialect.Dialect) truth { return t }
}

// negatedTruth is the truth of Not(p).
func negatedTruth(p Predicate) func(dialect.Dialect) truth {
	if p.truth == nil {
		return nil
	}
	return func(d dialect.Dialect) truth { return p.truth(d).not() }
}

// groupTruth is the truth of ps joined with op. Operands that all depend on the row
// make a group that does.
func groupTruth(op string, ps []Predicate) func(dialect.Dialect) truth {
	if len(ps) > 0 && !slices.ContainsFunc(ps, func(p Predicate) bool { return p.truth != nil }) {
		return nil
	}
	return func(d dialect.Dialect) truth { return combinedTruth(op, ps, d) }
}

// fieldCheck is a check of the field a column names, beyond that it exists.
type fieldCheck struct {
	col string
	// misfit says why the field does not suit the predicate, "" when it does.
	misfit func(scan.ColumnField) string
}

// truth is what a predicate evaluates to when that does not depend on the row:
// an empty And or Or, an empty IN or NOT IN list, or a combination of them.
type truth uint8

const (
	// truthDepends: the value depends on the row. It is the zero value.
	truthDepends truth = iota
	// truthAlways: true for every row (an empty And, NOT IN of nothing).
	truthAlways
	// truthNever: false for every row (an empty Or, IN of nothing).
	truthNever
)

// not is the truth of the negation.
func (t truth) not() truth {
	switch t {
	case truthAlways:
		return truthNever
	case truthNever:
		return truthAlways
	}
	return truthDepends
}

// Column is a typed column token. Its operators take values of type V.
//
// A value is bound as the model stores the column. V must be the kind of value
// the field holds, or the query fails when it is built: a bool, a string, an
// integer, a float, a time, bytes, or a composite (a struct, map or slice). The
// check looks through pointers, the sql.Null types and named types, and ignores
// an integer's width and signedness; an integer V also fits a float field. V may
// be anything when it, or the field's type, is any or converts itself
// (driver.Valuer, sql.Scanner).
//
// For a field with a codec, V is compared with the field's type, not the stored
// one, and the value is encoded: Eq, Ne, In and NotIn compare the encoded forms,
// so they suit a codec that encodes equal values alike. Gt, Ge, Lt and Le need a
// codec that stores integers, such as unixtime, and are a build error for any
// other. Like, HasPrefix, HasSuffix and Contains match the stored text.
//
// None of this applies to a column that is Unvalidated, or qualified (Of) with
// another table than the query's own: its values bind as they are.
type Column[V any] struct{ ref colRef }

// colRef is the value-type-erased identity of a Column: its name, optional
// table/alias qualifier, and whether model-schema validation is waived. It is compiled
// once where the methods of Column are for each V (see selectCore), and does their work;
// Column doesn't embed it, which would give each V a copy of its methods too. Every
// position that renders a column (predicates, expressions, aggregates, order
// terms, window functions, subquery membership) goes through sql and validated,
// so Of and Unvalidated compose everywhere.
type colRef struct {
	name string
	tbl  string // optional table/alias qualifier; "" = unqualified
	// unvalidated skips the model-schema column validation (see Unvalidated). The
	// column is still dialect-quoted; only the "is this a declared column?" check
	// is waived, so its predicates/expressions/order terms emit no cols for validation.
	unvalidated bool
}

// of reports whether r is a column of the query's model, read from table: not
// one of another source, nor one the model may lack.
func (r colRef) of(table string) bool {
	return !r.unvalidated && (r.tbl == "" || r.tbl == table)
}

// Col names a typed column, e.g. Col[string]("email").Eq("a@b.c").
func Col[V any](name string) Column[V] { return Column[V]{colRef{name: name}} }

// Of qualifies the column with a table name or alias, so every rendering of it
// (predicates, Expr, Asc/Desc, aggregates, window functions, InQuery) is
// "table"."col" — for a joined table or to correlate a subquery to its outer
// query (see EqCol). Validation still checks the bare column name against the
// query's model.
func (c Column[V]) Of(table string) Column[V] { c.ref.tbl = table; return c }

// Unvalidated waives the model-schema validation that normally rejects a column
// not declared on the model (a typo guard). Use it for columns that exist on the
// underlying table but aren't fields on the model: a virtual table's HIDDEN
// constraint columns (e.g. spellfix1's "scope", which drives xFilter), or the
// implicit "rowid"/"oid". The column is still typed and dialect-quoted — only the
// "is this a declared column?" check is skipped:
//
//	Filter(query.Col[int]("scope").Unvalidated().Le(2)) // renders "scope" <= ?
//
// Its values bind as they are: no type is checked and no codec applies.
// Everything else composes as usual: operators, Of, Expr, Asc/Desc, Pluck, the
// aggregates (SumAs…, Sum…), window functions and window ordering, and InQuery.
func (c Column[V]) Unvalidated() Column[V] { c.ref.unvalidated = true; return c }

// validated is the column list a predicate/expression carries for model-schema
// validation: the column name normally, or nil when unvalidated (skips the check,
// the same way RawExpr does).
func (r colRef) validated() []string {
	if r.unvalidated {
		return nil
	}
	return []string{r.name}
}

func quoteCol(d dialect.Dialect, name string) string {
	return string(d.QuoteIdent(nil, name))
}

// sql renders the column reference, qualified by its table/alias when set.
func (r colRef) sql(d dialect.Dialect) string {
	if s, ok := d.(scopeDialect); ok {
		row := s.existing()
		if r.tbl != "" {
			r.tbl, row = s.follow(r.tbl)
		} else if s.clause && !r.unvalidated {
			r.tbl = s.source
		}
		if row != "" {
			return row + "." + quoteCol(d, r.name)
		}
	}
	if r.tbl == "" {
		return quoteCol(d, r.name)
	}
	return quoteCol(d, r.tbl) + "." + quoteCol(d, r.name)
}

func (c Column[V]) cmp(op string, v V, use argUse) Predicate {
	return c.ref.cmp(op, reflect.TypeFor[V](), v, use)
}

// cmp is the predicate `col op ?` binding v, a value of the type typ.
func (r colRef) cmp(op string, typ reflect.Type, v any, use argUse) Predicate {
	return r.binary(" "+op+" ?", r.arg(typ, v, use))
}

// like is the predicate `col <op>` binding a pattern.
func (r colRef) like(op, pattern string) Predicate {
	return r.binary(op, r.arg(reflect.TypeFor[string](), pattern, useOperand))
}

// binary is the predicate of the column followed by op, which binds arg.
func (r colRef) binary(op string, arg *colArg) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			return arg.col.sql(d) + op, []any{arg}
		},
		cols: r.validated(),
	}
}

// Eq tests col = v. A NULL column matches none of Eq, Ne, Gt, Ge, Lt and Le;
// test it with IsNull.
func (c Column[V]) Eq(v V) Predicate { return c.cmp("=", v, useEqual) }

// Ne tests col <> v.
func (c Column[V]) Ne(v V) Predicate { return c.cmp("<>", v, useEqual) }

// Gt tests col > v.
func (c Column[V]) Gt(v V) Predicate { return c.cmp(">", v, useOrder) }

// Ge tests col >= v.
func (c Column[V]) Ge(v V) Predicate { return c.cmp(">=", v, useOrder) }

// Lt tests col < v.
func (c Column[V]) Lt(v V) Predicate { return c.cmp("<", v, useOrder) }

// Le tests col <= v.
func (c Column[V]) Le(v V) Predicate { return c.cmp("<=", v, useOrder) }

// Like matches a SQL LIKE pattern. The pattern is bound verbatim, so its % and _
// are wildcards — use HasPrefix/HasSuffix/Contains when you want a literal needle
// with its wildcards escaped.
func (c Column[V]) Like(pattern string) Predicate { return c.ref.like(" LIKE ?", pattern) }

// HasPrefix matches a column that starts with the literal prefix. Any LIKE
// metacharacter (%, _, and [ on SQL Server) in the needle is escaped so it
// matches literally:
// HasPrefix("100%") does not match "1000". HasPrefix, HasSuffix and Contains
// render `col LIKE ? ESCAPE '~'` and are portable across all four backends.
func (c Column[V]) HasPrefix(prefix string) Predicate { return c.ref.likeEsc("", prefix, "%") }

// HasSuffix matches a column that ends with the literal suffix (see
// HasPrefix).
func (c Column[V]) HasSuffix(suffix string) Predicate { return c.ref.likeEsc("%", suffix, "") }

// Contains matches a column that contains the literal substring sub anywhere
// (see HasPrefix).
func (c Column[V]) Contains(sub string) Predicate { return c.ref.likeEsc("%", sub, "%") }

// likeEsc matches the literal needle with the wildcards before and after around it.
func (r colRef) likeEsc(before, needle, after string) Predicate {
	return r.like(` LIKE ? ESCAPE '~'`, before+escapeLike(needle)+after)
}

// escapeLike escapes the LIKE metacharacters %, _ and [ (and the escape char ~) so
// a user string matches literally under `LIKE ? ESCAPE '~'`. [ opens a character
// class on SQL Server only; elsewhere an escaped [ is still a literal [. Tilde is the escape
// character (not backslash) because a backslash in a SQL string literal is itself
// special on MySQL — `ESCAPE '~'` is unambiguous on all four dialects.
func escapeLike(s string) string {
	return strings.NewReplacer("~", "~~", "%", "~%", "_", "~_", "[", "~[").Replace(s)
}

// EqCol renders a column-to-column equality (c = other) — for correlating a
// subquery to its outer query, e.g. inside the subquery of an ExistsSubquery:
// Col[int64]("post_id").EqCol(Col[int64]("id").Of("posts")). Only c is validated
// against the (subquery's) model; other references an outer scope and is emitted
// as written, so qualify it with Of.
func (c Column[V]) EqCol(other Column[V]) Predicate { return c.ref.eqCol(other.ref) }

func (r colRef) eqCol(other colRef) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			return r.sql(d) + " = " + other.sql(d), nil
		},
		cols: r.validated(),
	}
}

// In matches a column equal to one of vs. In of no values matches no row.
func (c Column[V]) In(vs ...V) Predicate { return c.inList("IN", vs) }

// NotIn matches a column equal to none of vs. NotIn of no values matches every
// row, so an UPDATE or DELETE filtered by it alone is refused like a WHERE-less
// one.
func (c Column[V]) NotIn(vs ...V) Predicate { return c.inList("NOT IN", vs) }

func (c Column[V]) inList(op string, vs []V) Predicate {
	p := c.ref.inList(op, len(vs))
	p.render = func(d dialect.Dialect) (string, []any) {
		args, typ := make([]any, len(vs)), reflect.TypeFor[V]()
		for i, v := range vs {
			args[i] = c.ref.arg(typ, v, useEqual)
		}
		return c.ref.listSQL(d, op, len(vs)), args
	}
	return p
}

// inList is the predicate `col op (?, …)` of n values, for which listSQL renders the text.
func (r colRef) inList(op string, n int) Predicate {
	t := truthDepends
	if n == 0 {
		t = truthNever
		if op == "NOT IN" {
			t = truthAlways
		}
	}
	return Predicate{truth: sameTruth(t), cols: r.validated()}
}

func (r colRef) listSQL(d dialect.Dialect, op string, n int) string {
	if n == 0 {
		// IN () is invalid SQL; an empty set is always-false for IN and
		// always-true for NOT IN.
		if op == "NOT IN" {
			return "1=1"
		}
		return "1=0"
	}
	var b strings.Builder
	b.WriteString(r.sql(d))
	b.WriteByte(' ')
	b.WriteString(op)
	b.WriteString(" (")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('?')
	}
	b.WriteByte(')')
	return b.String()
}

// IsNull tests col IS NULL.
func (c Column[V]) IsNull() Predicate { return c.ref.nullCheck(" IS NULL") }

// IsNotNull tests col IS NOT NULL.
func (c Column[V]) IsNotNull() Predicate { return c.ref.nullCheck(" IS NOT NULL") }

func (r colRef) nullCheck(suffix string) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			return r.sql(d) + suffix, nil
		},
		cols: r.validated(),
	}
}

// And matches a row that every one of ps matches. And of no predicates is true
// for every row (it renders 1=1), the identity of AND; an UPDATE or DELETE
// whose filters are all true for every row is refused like a WHERE-less one.
func And(ps ...Predicate) Predicate { return combine("AND", ps) }

// Or matches a row that at least one of ps matches. Or of no predicates is
// false for every row (it renders 1=0), the identity of OR.
func Or(ps ...Predicate) Predicate { return combine("OR", ps) }

// Not negates p: NOT (p).
func Not(p Predicate) Predicate {
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			s, a := p.render(d)
			return "NOT (" + s + ")", a
		},
		cols:  p.cols,
		fits:  p.fits,
		feat:  p.feat,
		err:   p.problem(),
		parts: p.parts,
		truth: negatedTruth(p),
	}
}

func combine(op string, ps []Predicate) Predicate {
	if len(ps) == 1 {
		return ps[0]
	}
	var cols []string
	var fits []fieldCheck
	var feat dialect.Feature
	var firstErr error
	var parts []fragmenter
	for _, p := range ps {
		cols = append(cols, p.cols...)
		fits = append(fits, p.fits...)
		feat |= p.feat
		if firstErr == nil {
			firstErr = p.problem()
		}
		parts = append(parts, p.parts...)
	}
	return Predicate{
		render: func(d dialect.Dialect) (string, []any) {
			if len(ps) == 0 {
				if op == "OR" {
					return "1=0", nil // OR of nothing: false for every row
				}
				return "1=1", nil // AND of nothing: true for every row
			}
			texts := make([]string, len(ps))
			var args []any
			for i, p := range ps {
				s, a := p.render(d)
				texts[i] = s
				args = append(args, a...)
			}
			// Wrap the whole group in one set of parens so it stays atomic when
			// AND-joined with other Where/Filter conditions (a bare `a OR b` would
			// otherwise bind as `… AND a OR b`). Nesting parenthesizes at each level.
			return "(" + strings.Join(texts, " "+op+" ") + ")", args
		},
		cols:  cols,
		fits:  fits,
		feat:  feat,
		err:   firstErr,
		parts: parts,
		truth: groupTruth(op, ps),
	}
}

// combinedTruth is the truth of ps joined by op ("AND" or "OR"): one operand
// that decides the result for every row (false for AND, true for OR) decides
// it; operands that are all the identity (true for AND, false for OR, as with
// no operands) give the identity; anything else depends on the row.
func combinedTruth(op string, ps []Predicate, d dialect.Dialect) truth {
	decides, identity := truthNever, truthAlways
	if op == "OR" {
		decides, identity = truthAlways, truthNever
	}
	all := true
	for _, p := range ps {
		t := p.truthOn(d)
		if t == decides {
			return decides
		}
		all = all && t == identity
	}
	if all {
		return identity
	}
	return truthDepends
}
