// Package sqlgen generates SQL for liteorm's core. It is built around a Dialect
// interface plus a Feature capability bitmask and clause-assembly logic, and
// always emits BOUND placeholders (never inlined literals): fragments carry "?"
// markers, which Build rewrites to the dialect's placeholder in one numbering
// pass over the whole statement. The four dialect renderers — SQLite, Postgres,
// MySQL and SQL Server — live in dialects.go.
package sqlgen

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/typedarg"
)

// Column is a (optionally table-qualified) identifier in a SELECT list. Both
// parts are quoted via the dialect; Table is omitted when empty.
type Column struct {
	Table string
	Name  string
}

func (c Column) appendTo(b []byte, d dialect.Dialect) []byte {
	if c.Table != "" {
		b = d.QuoteIdent(b, c.Table)
		b = append(b, '.')
	}
	return d.QuoteIdent(b, c.Name)
}

// Expr is a raw SQL fragment carrying positional "?" markers plus their args.
// The builder rewrites each "?" to the dialect's placeholder and appends args
// in order — this is how a single "?"-based fragment renders as $n (pg) or
// @pN (mssql).
type Expr struct {
	SQL  string
	Args []any
}

// Select is a SELECT statement model. Identifiers in Columns and Table are
// quoted; Joins/Where/OrderBy/GroupBy are raw SQL fragments (Joins/Where/Having
// may carry "?"). When Projection is non-empty it is the raw select list (used
// for count(*) and projections), overriding Columns. Union holds compound arms;
// the outer Select's ORDER BY/LIMIT apply to the whole compound.
type Select struct {
	With         []CTE   // WITH common table expressions, prepended to the statement
	Table        string  // the FROM table (quoted); ignored when FromSubquery is set
	FromSubquery *Select // a derived-table FROM source: FROM (sub) AS FromAlias
	FromAlias    string
	Columns      []Column
	Projection   []string // a raw select list (verbatim, no binds); overridden by ProjectionExprs
	// ProjectionExprs is a select list whose items may carry "?" binds (e.g. a
	// scalar subquery in SELECT). It renders before FROM so its binds number first;
	// it takes precedence over Projection and Columns.
	ProjectionExprs []Expr
	Distinct        bool
	DistinctOn      []string // SELECT DISTINCT ON (cols) — Postgres; overrides Distinct
	Joins           []Expr
	Where           []Expr
	GroupBy         []string
	Having          []Expr
	OrderBy         []string
	Limit           int
	Offset          int
	HasLimit        bool
	HasOffset       bool
	Union           []CompoundTerm
	// Lock is row-level locking (FOR UPDATE/SHARE) of the rows the statement reads.
	// With Union arms it locks the rows of every arm, which only a dialect with
	// dialect.FeatCompoundRowLock can do. On a dialect with
	// dialect.FeatRowLockHint it locks the rows of Table alone, so the builder
	// refuses it with Joins or FromSubquery.
	Lock *Lock
}

// CTE is one named common table expression in a WITH clause. Recursive marks the
// whole WITH as RECURSIVE (the keyword is emitted once if any CTE sets it, on a
// dialect that spells it; see dialect.FeatRecursiveKeyword).
type CTE struct {
	Name      string
	Recursive bool
	Select    Select
}

// SetOp is the set operator of a compound select arm; the zero value is UNION.
type SetOp string

// The set operators.
const (
	SetUnion     SetOp = "UNION"
	SetIntersect SetOp = "INTERSECT"
	SetExcept    SetOp = "EXCEPT"
)

// CompoundTerm is one arm of a compound select. Op is the set operator (the zero
// value means UNION); All keeps duplicates.
type CompoundTerm struct {
	Op     SetOp
	All    bool
	Select Select
}

// LockStrength is the strength of a row lock, the keyword after FOR (see
// appendLock and appendLockHint for the other spellings).
type LockStrength string

// The row-lock strengths.
const (
	LockUpdate LockStrength = "UPDATE"
	LockShare  LockStrength = "SHARE"
)

// LockWait is what a locking read does with a row another transaction holds
// locked.
type LockWait uint8

const (
	// LockWaitBlock waits for the lock (no modifier). It is the zero value.
	LockWaitBlock LockWait = iota
	// LockSkipLocked skips locked rows (SKIP LOCKED).
	LockSkipLocked
	// LockNoWait fails at once (NOWAIT).
	LockNoWait
)

// Lock models SELECT row locking: the lock strength and the wait policy.
type Lock struct {
	Strength LockStrength
	Wait     LockWait
}

// appendFragment copies raw SQL into b, rewriting each '?' to the dialect
// placeholder for parameter *n (1-based) and advancing *n. A '?' inside a string
// literal or a quoted identifier is part of it and is copied as it is; anywhere
// else, comments and operators included, it is a placeholder.
func appendFragment(b []byte, d dialect.Dialect, frag string, n *int) []byte {
	brackets := d.Features().Has(dialect.FeatBracketQuote)
	comment := 0 // the end of the comment i is in: a quote there opens nothing
	for i := 0; i < len(frag); {
		if frag[i] == '?' {
			b = d.AppendPlaceholder(b, *n)
			*n++
			i++
			continue
		}
		l := 1
		if i >= comment {
			comment = i + commentLen(frag[i:])
		}
		if i >= comment {
			l = max(quotedLen(frag, i, brackets), 1)
		}
		b = append(b, frag[i:i+l]...)
		i += l
	}
	return b
}

// commentLen returns the length of the comment s starts with, 0 when it starts
// with none: from -- to the end of the line, or from /* to */. A comment left
// open runs to the end of s.
func commentLen(s string) int {
	end := ""
	switch {
	case strings.HasPrefix(s, "--"):
		end = "\n"
	case strings.HasPrefix(s, "/*"):
		end = "*/"
	default:
		return 0
	}
	if i := strings.Index(s[2:], end); i >= 0 {
		return 2 + i + len(end)
	}
	return len(s)
}

// quotedLen returns the length of the string literal or quoted identifier that
// starts at frag[i], its quotes included, or 0 when none does. The closing quote
// written twice stands for itself. In a Postgres escape string, E'…', a
// backslash also escapes the character after it. A quote that is never closed
// starts nothing. '[' opens an identifier only when brackets is set.
func quotedLen(frag string, i int, brackets bool) int {
	closeCh := frag[i]
	switch closeCh {
	case '\'', '"', '`':
	case '[':
		if !brackets {
			return 0
		}
		closeCh = ']'
	default:
		return 0
	}
	escapes := frag[i] == '\'' && escapeString(frag[:i])
	for j := i + 1; j < len(frag); j++ {
		switch {
		case escapes && frag[j] == '\\':
			j++
		case frag[j] != closeCh:
		case j+1 < len(frag) && frag[j+1] == closeCh:
			j++
		default:
			return j + 1 - i
		}
	}
	return 0
}

// escapeString reports whether a string literal after before is an escape
// string: before ends in an E that is a word of its own.
func escapeString(before string) bool {
	n := len(before)
	if n == 0 || before[n-1]|0x20 != 'e' {
		return false
	}
	return n == 1 || !wordByte(before[n-2])
}

// wordByte reports whether c can be part of an unquoted SQL word.
func wordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}

// place gives args the role r on a dialect whose backend binds by it. args must
// be the statement's own slice, not one a caller passed in.
func place(d dialect.Dialect, args []any, r typedarg.Role) {
	if _, ok := d.(typedarg.Typer); ok {
		typedarg.Place(args, r)
	}
}

// finish returns the built statement and its args. A NUL byte in the text is an
// error: a database that reads the text as a C string would silently drop the
// clauses after it.
func finish(b []byte, args []any) (string, []any, error) {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return "", nil, fmt.Errorf("liteorm: the SQL text holds a NUL byte, after %q", b[max(i-20, 0):i])
	}
	return string(b), args, nil
}

// Build renders s for the dialect, returning the SQL and ordered args. When s
// has Union arms it renders `core UNION [ALL] core …` and applies the outer
// ORDER BY/LIMIT to the whole compound. Placeholder numbering (n) is global
// across the join, where, having, and every union arm — so a single "?"-based
// model renders as $1,$2,… in order on Postgres. Every argument is compared.
func (s Select) Build(d dialect.Dialect) (string, []any, error) {
	var b []byte
	var args []any
	n := 1

	b, args = s.appendWith(b, args, d, &n)
	b, args = s.appendSelect(b, args, d, &n)
	place(d, args, typedarg.Compared)
	return finish(b, args)
}

// appendWith renders the leading WITH [RECURSIVE] clause, if any, threading the
// shared placeholder counter so a CTE body's binds number before the main query's.
// The RECURSIVE keyword is emitted only on a dialect with FeatRecursiveKeyword;
// T-SQL recursive CTEs take none.
func (s Select) appendWith(b []byte, args []any, d dialect.Dialect, n *int) ([]byte, []any) {
	if len(s.With) == 0 {
		return b, args
	}
	b = append(b, "WITH "...)
	if s.anyRecursive() && d.Features().Has(dialect.FeatRecursiveKeyword) {
		b = append(b, "RECURSIVE "...)
	}
	for i, c := range s.With {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = d.QuoteIdent(b, c.Name)
		b = append(b, " AS ("...)
		b, args = c.Select.appendSelect(b, args, d, n)
		b = append(b, ')')
	}
	b = append(b, ' ')
	return b, args
}

func (s Select) anyRecursive() bool {
	for _, c := range s.With {
		if c.Recursive {
			return true
		}
	}
	return false
}

// appendSelect renders the core SELECT, its compound (UNION/INTERSECT/EXCEPT)
// arms, the trailing ORDER BY/LIMIT and the row lock — everything except a
// leading WITH. It is reused to render CTE bodies and derived-table subqueries
// inline, so their placeholders flow through the same global counter n. A lock on
// a compound is rendered on each arm: written after the last one it would lock
// that arm's rows only.
func (s Select) appendSelect(b []byte, args []any, d dialect.Dialect, n *int) ([]byte, []any) {
	if len(s.Union) == 0 {
		b, args = s.appendCore(b, args, d, n, s.Lock)
		return appendLock(s.appendTail(b, d), d, s.Lock), args
	}
	b, args = s.appendArm(b, args, d, n, s.Lock)
	for _, u := range s.Union {
		op := u.Op
		if op == "" {
			op = SetUnion
		}
		b = append(b, ' ')
		b = append(b, op...)
		b = append(b, ' ')
		if u.All {
			b = append(b, "ALL "...)
		}
		b, args = u.Select.appendArm(b, args, d, n, s.Lock)
	}
	return s.appendTail(b, d), args
}

// appendArm renders s as one arm of a compound select, taking lock when it is
// not nil. An arm that ends in a lock clause is in parentheses.
func (s Select) appendArm(b []byte, args []any, d dialect.Dialect, n *int, lock *Lock) ([]byte, []any) {
	if lock == nil || d.Features().Has(dialect.FeatRowLockHint) {
		return s.appendCore(b, args, d, n, lock)
	}
	b = append(b, '(')
	b, args = s.appendCore(b, args, d, n, lock)
	return append(appendLock(b, d, lock), ')'), args
}

// appendCore renders SELECT…HAVING (the part each compound arm carries) using
// the shared running placeholder counter n. lock is the lock the rows take, which
// the core carries only on a dialect that writes it as a table hint.
func (s Select) appendCore(b []byte, args []any, d dialect.Dialect, n *int, lock *Lock) ([]byte, []any) {
	b = append(b, "SELECT "...)
	switch {
	case len(s.DistinctOn) > 0:
		b = append(b, "DISTINCT ON ("...)
		b = append(b, strings.Join(s.DistinctOn, ", ")...)
		b = append(b, ") "...)
	case s.Distinct:
		b = append(b, "DISTINCT "...)
	}
	switch {
	case len(s.ProjectionExprs) > 0:
		for i, e := range s.ProjectionExprs {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = appendFragment(b, d, e.SQL, n)
			args = append(args, e.Args...)
		}
	case len(s.Projection) > 0:
		b = append(b, strings.Join(s.Projection, ", ")...)
	case len(s.Columns) == 0:
		b = append(b, '*')
	default:
		for i, c := range s.Columns {
			if i > 0 {
				b = append(b, ", "...)
			}
			b = c.appendTo(b, d)
		}
	}

	b = append(b, " FROM "...)
	if s.FromSubquery != nil {
		b = append(b, '(')
		b, args = s.FromSubquery.appendSelect(b, args, d, n)
		b = append(b, ") AS "...)
		b = d.QuoteIdent(b, s.FromAlias)
	} else {
		b = appendLockHint(d.QuoteIdent(b, s.Table), d, lock)
	}

	for _, j := range s.Joins {
		b = append(b, ' ')
		b = appendFragment(b, d, j.SQL, n)
		args = append(args, j.Args...)
	}

	b, args = appendAndList(b, d, " WHERE ", s.Where, n, args)

	if len(s.GroupBy) > 0 {
		b = append(b, " GROUP BY "...)
		b = append(b, strings.Join(s.GroupBy, ", ")...)
	}

	b, args = appendAndList(b, d, " HAVING ", s.Having, n, args)
	return b, args
}

// appendAndList renders "<keyword> a AND b AND …" for a list of bind-bearing
// fragments, threading the shared placeholder counter. It is the single place
// WHERE and HAVING clauses are assembled (for SELECT, UPDATE, and DELETE).
func appendAndList(b []byte, d dialect.Dialect, keyword string, exprs []Expr, n *int, args []any) ([]byte, []any) {
	if len(exprs) == 0 {
		return b, args
	}
	b = append(b, keyword...)
	for i, e := range exprs {
		if i > 0 {
			b = append(b, " AND "...)
		}
		b = appendFragment(b, d, e.SQL, n)
		args = append(args, e.Args...)
	}
	return b, args
}

// appendTail renders ORDER BY / LIMIT / OFFSET, which bind to the whole compound.
func (s Select) appendTail(b []byte, d dialect.Dialect) []byte {
	switch {
	case len(s.OrderBy) > 0:
		b = append(b, " ORDER BY "...)
		b = append(b, strings.Join(s.OrderBy, ", ")...)
	case (s.HasLimit || s.HasOffset) && d.Features().Has(dialect.FeatOffsetFetch):
		// OFFSET…FETCH requires an ORDER BY. A DISTINCT or compound select may
		// order only by its select-list items, so it is ordered by the first one;
		// any other select takes a no-op order.
		if s.Distinct || len(s.DistinctOn) > 0 || len(s.Union) > 0 {
			b = append(b, " ORDER BY 1"...)
		} else {
			b = append(b, " ORDER BY (SELECT NULL)"...)
		}
	}
	return appendLimitOffset(b, d, s.HasLimit, s.Limit, s.HasOffset, s.Offset)
}

// appendLock renders FOR UPDATE / FOR SHARE [SKIP LOCKED | NOWAIT], with FOR
// SHARE as LOCK IN SHARE MODE under FeatLockInShareMode, and nothing under
// FeatRowLockHint (see appendLockHint). Dialect support is gated by the builder
// (FeatRowLocking), so this only renders for a dialect that accepts the syntax.
func appendLock(b []byte, d dialect.Dialect, lock *Lock) []byte {
	if lock == nil || d.Features().Has(dialect.FeatRowLockHint) {
		return b
	}
	if lock.Strength == LockShare && d.Features().Has(dialect.FeatLockInShareMode) {
		b = append(b, " LOCK IN SHARE MODE"...)
	} else {
		b = append(b, " FOR "...)
		b = append(b, lock.Strength...)
	}
	switch lock.Wait {
	case LockNoWait:
		b = append(b, " NOWAIT"...)
	case LockSkipLocked:
		b = append(b, " SKIP LOCKED"...)
	}
	return b
}

// appendLockHint renders lock as the hint that follows a table name under
// FeatRowLockHint, and nothing elsewhere. UPDLOCK holds an update lock to the end
// of the transaction, as REPEATABLEREAD does a shared one, whatever the
// transaction's isolation level; ROWLOCK asks for row rather than page locks, so
// that a neighbouring row stays free.
func appendLockHint(b []byte, d dialect.Dialect, lock *Lock) []byte {
	if lock == nil || !d.Features().Has(dialect.FeatRowLockHint) {
		return b
	}
	if lock.Strength == LockShare {
		b = append(b, " WITH (REPEATABLEREAD, ROWLOCK"...)
	} else {
		b = append(b, " WITH (UPDLOCK, ROWLOCK"...)
	}
	switch lock.Wait {
	case LockNoWait:
		b = append(b, ", NOWAIT"...)
	case LockSkipLocked:
		b = append(b, ", READPAST"...)
	}
	return append(b, ')')
}

// maxRowCount is the row count that stands for "every row" where a count must
// be written: the largest signed 64-bit integer, which every dialect accepts as
// a LIMIT or an OFFSET.
const maxRowCount = math.MaxInt64

// appendLimitOffset renders LIMIT/OFFSET, switching to OFFSET..FETCH for
// dialects that advertise FeatOffsetFetch (MSSQL). Bounds are inlined as
// integer literals (safe, and the common convention); the builder rejects a
// negative one. A zero limit returns no rows on every dialect: OFFSET..FETCH
// rejects FETCH NEXT 0, so it skips past every row instead. An offset with no
// limit, on a dialect whose OFFSET must follow a LIMIT
// (FeatOffsetRequiresLimit), takes the largest LIMIT.
func appendLimitOffset(b []byte, d dialect.Dialect, hasLimit bool, limit int, hasOffset bool, offset int) []byte {
	if d.Features().Has(dialect.FeatOffsetFetch) {
		if !hasLimit && !hasOffset {
			return b
		}
		off := 0
		if hasOffset {
			off = offset
		}
		if hasLimit && limit == 0 {
			b = append(b, " OFFSET "...)
			b = strconv.AppendInt(b, maxRowCount, 10)
			return append(b, " ROWS"...)
		}
		b = append(b, " OFFSET "...)
		b = strconv.AppendInt(b, int64(off), 10)
		b = append(b, " ROWS"...)
		if hasLimit {
			b = append(b, " FETCH NEXT "...)
			b = strconv.AppendInt(b, int64(limit), 10)
			b = append(b, " ROWS ONLY"...)
		}
		return b
	}
	switch {
	case hasLimit:
		b = append(b, " LIMIT "...)
		b = strconv.AppendInt(b, int64(limit), 10)
	case hasOffset && d.Features().Has(dialect.FeatOffsetRequiresLimit):
		b = append(b, " LIMIT "...)
		b = strconv.AppendInt(b, maxRowCount, 10)
	}
	if hasOffset {
		b = append(b, " OFFSET "...)
		b = strconv.AppendInt(b, int64(offset), 10)
	}
	return b
}

// CountRows is the select item that counts rows in 64 bits on d.
func CountRows(d dialect.Dialect) string {
	if d.Features().Has(dialect.FeatCountBig) {
		return "COUNT_BIG(*)"
	}
	return "count(*)"
}
