package query

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// scopeDialect is the dialect a condition renders for where its columns need more than
// their names: next to other sources that may have one of the same name, in an upsert,
// where the existing row and the proposed one are both in scope, and where a statement reads
// or writes another table than its model's, or a subquery may.
type scopeDialect struct {
	dialect.Dialect
	// scopes are those of the statement and of the subqueries around the condition, the
	// statement's first.
	scopes []scope
	// source, when set, qualifies a column argument of a raw condition that doesn't name a
	// table of its own.
	source string
	// clause says that source also qualifies a typed column of a GROUP BY, ORDER BY or
	// DISTINCT ON that doesn't name a table: a name alone can mean an item of the select
	// list there, whichever table that is from.
	clause bool
	// proposed says that an upsert is around, which has a proposed row.
	proposed bool
}

// scope is what a statement or a subquery reads or writes.
type scope struct {
	own    string        // the table of its model
	source string        // the name its rows go by: own, another table or an alias
	beside []sqlgen.Expr // its joins, or the FROM of an UPDATE
	row    string        // what the existing row of an upsert goes by, quoted
}

// reads reports whether table is a name of s, whose SQL is written for a dialect with feats.
func (s *scope) reads(table string, feats dialect.Feature) bool {
	return s.source == table || slices.ContainsFunc(s.beside, func(e sqlgen.Expr) bool { return hasWord(outsideSubqueries(e.SQL, feats), table) })
}

// outsideSubqueries returns text without the subqueries in it, whose tables have no names
// outside them.
func outsideSubqueries(text string, feats dialect.Feature) string {
	if !strings.Contains(text, "(") {
		return text
	}
	var b strings.Builder
	depth := 0 // of the parentheses since the one that opened a subquery, itself included
	for i := 0; i < len(text); {
		n := max(1, sqlgen.OpaqueLen(text, i, feats))
		switch {
		case text[i] == '(' && (depth > 0 || subqueryStart.MatchString(text[i:])):
			depth++
		case text[i] == ')' && depth > 0:
			depth--
		case depth == 0:
			b.WriteString(text[i : i+n])
		}
		i += n
	}
	return b.String()
}

// subqueryStart matches the parenthesis that opens a subquery.
var subqueryStart = regexp.MustCompile(`(?i)^\(\s*(SELECT|WITH|VALUES)\b`)

// follow returns the name that a column of table is qualified with, and what stands for it
// when it is one of the existing row of an upsert. A scope that has the name means it, the
// innermost first, as in SQL. Without one, table is taken for the model's own table of a scope that
// reads or writes another one instead. When two do, or a scope in between has the name of
// the other one, table stays as it is, for the database to refuse: a guess could compare a
// row with itself.
func (s scopeDialect) follow(table string) (name, row string) {
	for i := len(s.scopes) - 1; i >= 0; i-- {
		if s.scopes[i].reads(table, s.Features()) {
			return table, s.scopes[i].row
		}
	}
	at := slices.IndexFunc(s.scopes, func(c scope) bool { return c.own == table })
	if at < 0 {
		return table, ""
	}
	to, inner := s.scopes[at].source, s.scopes[at+1:]
	if slices.ContainsFunc(inner, func(c scope) bool { return c.own == table || c.reads(to, s.Features()) }) {
		return table, ""
	}
	return to, ""
}

// existing returns what the existing row of an upsert goes by where a column without a table
// is one of it: not in a subquery, whose own it is there.
func (s scopeDialect) existing() string {
	if len(s.scopes) != 1 {
		return ""
	}
	return s.scopes[0].row
}

// followed returns r with the table it is qualified with where it renders for d.
func (r colRef) followed(d dialect.Dialect) colRef {
	if s, ok := d.(scopeDialect); ok && r.tbl != "" {
		r.tbl, _ = s.follow(r.tbl)
	}
	return r
}

// scope returns what b reads.
func (b *selectCore) scope() scope {
	c := scope{source: b.source(), beside: b.sel.Joins}
	if b.sel.FromSubquery == nil {
		c.own = scan.TableNameOf(b.model)
	}
	return c
}

// scoped returns the dialect that b renders for as a statement of its own, with exprs in its
// select list. Most queries need no scope: those that read the model's table and have no
// subquery.
func (b *selectCore) scoped(exprs ...Expr) dialect.Dialect {
	d, c := b.sess.Dialect(), b.scope()
	withParts := func(e Expr) bool { return len(e.parts) > 0 }
	if (c.own == "" || c.own == c.source) && !hasParts(b.preds) && !slices.ContainsFunc(exprs, withParts) && !slices.ContainsFunc(b.proj, withParts) {
		return d
	}
	return scopeDialect{Dialect: d, scopes: []scope{c}}
}

// hasParts reports whether one of preds has a subquery or a raw condition.
func hasParts(preds []Predicate) bool {
	return slices.ContainsFunc(preds, func(p Predicate) bool { return len(p.parts) > 0 })
}

// writing returns d for an UPDATE or DELETE of table with preds, for a model whose own table
// is own. from is the FROM of an UPDATE.
func writing(d dialect.Dialect, own, table string, from *sqlgen.Expr, preds []Predicate) dialect.Dialect {
	if own == table && !hasParts(preds) {
		return d
	}
	c := scope{own: own, source: table}
	if from != nil {
		c.beside = []sqlgen.Expr{*from}
	}
	return scopeDialect{Dialect: d, scopes: []scope{c}}
}

// within returns the dialect that b, a subquery in a condition that renders for d, renders
// for. Without a scope in d nothing is known of what is around b.
func (b *selectCore) within(d dialect.Dialect) dialect.Dialect {
	s, ok := d.(scopeDialect)
	if !ok || len(s.scopes) == 0 {
		return b.sess.Dialect()
	}
	s.source, s.clause, s.scopes = "", false, append(slices.Clip(s.scopes), b.scope())
	return s
}

// hasWord reports whether word stands in text on its own, in whatever case, and not as a
// part of a longer name.
func hasWord(text, word string) bool {
	text, word = strings.ToLower(text), strings.ToLower(word)
	inName := func(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		at := strings.Index(text[from:], word)
		if at < 0 || word == "" {
			return false
		}
		at += from
		last, _ := utf8.DecodeLastRuneInString(text[:at])
		next, _ := utf8.DecodeRuneInString(text[at+len(word):])
		if !inName(last) && !inName(next) {
			return true
		}
		from = at + len(word)
	}
}

// beside returns d for conditions on source that stand next to other sources.
func beside(d dialect.Dialect, source string) dialect.Dialect {
	s, ok := d.(scopeDialect)
	if !ok {
		s.Dialect = d
	}
	s.source = source
	return s
}

// plainDialect returns d without a scope.
func plainDialect(d dialect.Dialect) dialect.Dialect {
	if s, ok := d.(scopeDialect); ok {
		return s.Dialect
	}
	return d
}

// argSQL renders r as an argument of a raw condition.
func (r colRef) argSQL(d dialect.Dialect) string {
	if s, ok := d.(scopeDialect); ok && r.tbl == "" && !r.unvalidated && s.existing() == "" {
		r.tbl = s.source
	}
	return r.sql(d)
}

// hasColumnArg reports whether an argument of one of exprs is a column.
func hasColumnArg(exprs []sqlgen.Expr) bool {
	return slices.ContainsFunc(exprs, func(e sqlgen.Expr) bool {
		return slices.ContainsFunc(e.Args, func(a any) bool { _, ok := a.(columnArg); return ok })
	})
}

// nameArgs writes the columns among the arguments of e, a raw condition, into its text.
// One of a proposed row is left to the upsert around it, and is an error without one.
func nameArgs(d dialect.Dialect, e sqlgen.Expr) (sqlgen.Expr, error) {
	return nameArgsOf(d, e, "condition")
}

// nameArgsOf is nameArgs for an expression that an error calls what.
func nameArgsOf(d dialect.Dialect, e sqlgen.Expr, what string) (sqlgen.Expr, error) {
	named, err := sqlgen.NameArgs(plainDialect(d), e, func(arg any) (string, error) {
		c, ok := arg.(columnArg)
		if !ok {
			return "", nil
		}
		ref, col := c.asRef()
		if !ref.Proposed {
			return col.argSQL(d), nil
		}
		if s, ok := d.(scopeDialect); !ok || !s.proposed {
			return "", fmt.Errorf("query: column %q is one of a Proposed row, which only the Set and the Filter of an upsert have", col.name)
		}
		return "", nil
	})
	if errors.Is(err, sqlgen.ErrFewMarkers) {
		err = fmt.Errorf("query: the %s %q has %w", what, e.SQL, err)
	}
	return named, err
}

// nameConditions returns a copy of conds, the raw conditions of a statement on the model t,
// with their column arguments checked against its fields and written into the text.
func nameConditions(t reflect.Type, conds []sqlgen.Expr, fields scan.Fields, d dialect.Dialect) ([]sqlgen.Expr, error) {
	out := append([]sqlgen.Expr{}, conds...)
	for i, e := range out {
		if err := unknownCol(t, fields, columnsIn(e.Args)...); err != nil {
			return nil, err
		}
		var err error
		if out[i], err = nameArgs(d, e); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// columnsIn returns the names of the columns among the arguments of a raw condition that
// its model must have.
func columnsIn(args []any) []string {
	var cols []string
	for _, a := range args {
		if c, ok := a.(columnArg); ok {
			if ref, col := c.asRef(); !ref.Proposed {
				cols = append(cols, col.validated()...)
			}
		}
	}
	return cols
}
