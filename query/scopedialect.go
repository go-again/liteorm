package query

import (
	"errors"
	"fmt"
	"reflect"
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
// where the existing row and the proposed one are both in scope, and in a write to another
// table than the model's.
type scopeDialect struct {
	dialect.Dialect
	// source, when set, qualifies a column argument of a raw condition that doesn't name a
	// table of its own.
	source string
	// existing is what the row that the statement writes goes by, quoted, where that isn't
	// table: the existing row of an upsert, or the row of another table than the model's. It
	// is "" where there is none in scope. inner says that this is a subquery, in which a
	// column without a table is the subquery's own.
	table, existing string
	inner           bool
	// written is the table of an UPDATE or DELETE that isn't table.
	written string
	// proposed says that an upsert is around, which has a proposed row.
	proposed bool
}

// names reports whether r is a column of the row that existing stands for.
func (s scopeDialect) names(r colRef) bool {
	return s.existing != "" && (r.tbl == s.table || r.tbl == "" && s.proposed && !s.inner)
}

// within returns the dialect that b, a subquery in a condition that renders for d, renders
// for.
func (b *selectCore) within(d dialect.Dialect) dialect.Dialect {
	s, ok := d.(scopeDialect)
	if !ok || !s.proposed && s.existing == "" {
		return b.sess.Dialect()
	}
	s.inner, s.source = true, ""
	// Where b reads the table that is written itself, that name is its own row.
	for _, name := range []string{s.table, s.written} {
		reads := func(j sqlgen.Expr) bool { return hasWord(j.SQL, name) }
		if name != "" && (b.source() == name || slices.ContainsFunc(b.sel.Joins, reads)) {
			s.existing = ""
		}
	}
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

// writing returns d for the conditions of an UPDATE or DELETE of table, for a model whose
// own table is another one: a column qualified with that is one of table.
func writing(d dialect.Dialect, own, table string) dialect.Dialect {
	if own == table {
		return d
	}
	return scopeDialect{Dialect: d, table: own, written: table, existing: quoteCol(d, table)}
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
	if s, ok := d.(scopeDialect); ok && r.tbl == "" && !r.unvalidated && !s.names(r) {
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
		err = fmt.Errorf("query: the condition %q has %w", e.SQL, err)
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
