package sqladapter

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"sync"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// A driver may read the result of a query without arguments in another form than that of a
// prepared one, and lose digits in it: MySQL writes a FLOAT as text with six of them, so
// 16777216 becomes 16777200. Such a query is prepared then. One round trip more for each of
// these queries would be too much, so the texts of those whose result has no column of such
// a type are remembered, and only their first run is prepared.

// exactReads runs the queries without arguments of a pool. A nil one runs them as they are.
type exactReads struct {
	rounds func(databaseType string) bool // Config.Rounds
	feats  dialect.Feature
	mu     sync.Mutex
	plain  map[string]struct{} // the queries whose result has no column that is rounded
}

// maxPlain is how many texts an exactReads remembers. It forgets them all when there are
// more, as in a program that writes values in its statements.
const maxPlain = 1000

// query runs text on x, and returns the statement of the rows when it had to be prepared,
// which must stay open as long as they are.
func (e *exactReads) query(ctx context.Context, x sqlQuerier, text string, args []any) (*sql.Rows, *sql.Stmt, error) {
	p, ok := x.(interface {
		PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	})
	if e == nil || !ok || len(args) > 0 || !isSelect(text, e.feats) || countsProblems(text) || e.isPlain(text) {
		rows, err := x.QueryContext(ctx, text, args...)
		return rows, nil, err
	}
	var rows *sql.Rows
	stmt, err := p.PrepareContext(ctx, text)
	if err != nil {
		// Not every statement can be prepared. One that can't be run either fails again.
		stmt = nil
		rows, err = x.QueryContext(ctx, text)
	} else if rows, err = stmt.QueryContext(ctx); err != nil {
		_ = stmt.Close()
	}
	if err != nil {
		return nil, nil, err
	}
	if types, err := rows.ColumnTypes(); err == nil && !slices.ContainsFunc(types, func(t *sql.ColumnType) bool { return e.rounds(t.DatabaseTypeName()) }) {
		e.setPlain(text)
	}
	return rows, stmt, nil
}

func (e *exactReads) isPlain(text string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, plain := e.plain[text]
	return plain
}

func (e *exactReads) setPlain(text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.plain == nil || len(e.plain) >= maxPlain {
		e.plain = map[string]struct{}{}
	}
	e.plain[strings.Clone(text)] = struct{}{}
}

// countsProblems reports whether text asks for the number of warnings or errors of the last
// statement (@@warning_count), which would be those of its own preparation.
func countsProblems(text string) bool {
	if !strings.Contains(text, "@@") {
		return false
	}
	text = strings.ToLower(text)
	return strings.Contains(text, "warning_count") || strings.Contains(text, "error_count")
}

// isSelect reports whether text starts as a query that reads rows does, after comments as a
// dialect with features feats reads them. A procedure, whose result a driver may not read
// from a prepared CALL, isn't one.
func isSelect(text string, feats dialect.Feature) bool {
	for {
		text = strings.TrimLeft(text, " \t\r\n(")
		if text == "" || !strings.ContainsRune("-/#", rune(text[0])) {
			break
		}
		n := sqlgen.OpaqueLen(text, 0, feats)
		if n == 0 {
			return false
		}
		text = text[n:]
	}
	n := strings.IndexFunc(text, func(r rune) bool { return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') })
	if n < 0 {
		return false
	}
	return slices.Contains([]string{"SELECT", "WITH", "TABLE", "VALUES"}, strings.ToUpper(text[:n]))
}
