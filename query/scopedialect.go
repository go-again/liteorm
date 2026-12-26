package query

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// scopeDialect is the dialect a condition renders for where its columns need more than
// their names: next to other sources that may have one of the same name, and in an upsert,
// where the existing row and the proposed one are both in scope.
type scopeDialect struct {
	dialect.Dialect
	// source, when set, qualifies a column argument of a raw condition that doesn't name a
	// table of its own.
	source string
	// existing is the name, quoted, of the existing row of an upsert into table, or "" where
	// there is none in scope. inner says that this is a subquery, in which a column without
	// a table is the subquery's own.
	table, existing string
	inner           bool
	// proposed says that an upsert is around, which has a proposed row.
	proposed bool
}

// names reports whether r is a column of the existing row of an upsert.
func (s scopeDialect) names(r colRef) bool {
	return s.existing != "" && (r.tbl == s.table || r.tbl == "" && !s.inner)
}

// within returns the dialect that b, a subquery in a condition that renders for d, renders
// for.
func (b *selectCore) within(d dialect.Dialect) dialect.Dialect {
	s, ok := d.(scopeDialect)
	if !ok || !s.proposed {
		return b.sess.Dialect()
	}
	s.inner, s.source = true, ""
	// Where b reads the table of the upsert itself, that name is its own row.
	reads := func(j sqlgen.Expr) bool { return strings.Contains(strings.ToLower(j.SQL), strings.ToLower(s.table)) }
	if b.source() == s.table || slices.ContainsFunc(b.sel.Joins, reads) {
		s.existing = ""
	}
	return s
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
