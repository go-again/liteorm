package sqlite

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"

	gosqlite "gosqlite.org"
	"liteorm.org"
	"liteorm.org/internal/unsupported"
)

// explainStmt is the subset of the gosqlite driver statement that flips EXPLAIN
// modes at runtime (sqlite3_stmt_explain). gosqlite's concrete statement type is
// unexported, so we reach the capability through this interface.
type explainStmt interface {
	Explain(gosqlite.ExplainMode) error
	IsExplain() gosqlite.ExplainMode
}

// ExplainPlanNative returns the query plan for query using gosqlite's native
// sqlite3_stmt_explain: it prepares the statement once, flips it to EXPLAIN QUERY
// PLAN mode, and steps it — no "EXPLAIN QUERY PLAN" SQL text and no second
// prepare. It requires a local SQLite session opened by this package (any other
// session returns an error wrapping ErrUnsupportedBackend) and SQLite 3.46 or
// newer. For a remote/quicSQL session, or a portable path that runs the
// plan as ordinary SQL on any backend, use [liteorm.ExplainPlan]. args are bound
// before stepping (they rarely change the plan; an unconvertible arg errors).
func ExplainPlanNative(ctx context.Context, sess liteorm.Session, query string, args ...any) (*liteorm.Plan, error) {
	g, ok := Native(sess)
	if !ok {
		return nil, fmt.Errorf("%w: ExplainPlanNative requires a local *liteorm.DB opened by dialect/sqlite; use liteorm.ExplainPlan for remote sessions", ErrUnsupportedBackend)
	}
	sc, err := g.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sc.Close() }()

	var flat []liteorm.PlanNode
	rawErr := sc.Raw(func(dc any) error {
		c, ok := dc.(*gosqlite.Conn)
		if !ok {
			return fmt.Errorf("sqlite: unexpected driver conn %T", dc)
		}
		ds, err := c.Prepare(query)
		if err != nil {
			return err
		}
		defer func() { _ = ds.Close() }()
		es, ok := ds.(explainStmt)
		if !ok {
			return unsupported.Mark(errors.New("sqlite: this gosqlite build does not support statement EXPLAIN (needs SQLite 3.46+)"))
		}
		if err := es.Explain(gosqlite.ExplainQueryPlan); err != nil {
			return err
		}
		qs, ok := ds.(driver.StmtQueryContext)
		if !ok {
			return errors.New("sqlite: gosqlite statement is not a driver.StmtQueryContext")
		}
		nvs, err := namedValues(args)
		if err != nil {
			return err
		}
		rows, err := qs.QueryContext(ctx, nvs)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		cols := rows.Columns()
		if len(cols) < 3 {
			return fmt.Errorf("sqlite: unexpected EXPLAIN QUERY PLAN columns %v", cols)
		}
		dest := make([]driver.Value, len(cols))
		for {
			if err := rows.Next(dest); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return err
			}
			// EXPLAIN QUERY PLAN yields (id, parent, notused, detail).
			flat = append(flat, liteorm.PlanNode{
				ID:     driverInt(dest[0]),
				Parent: driverInt(dest[1]),
				Detail: driverString(dest[len(dest)-1]),
			})
		}
		return nil
	})
	if rawErr != nil {
		return nil, rawErr
	}
	return liteorm.NewPlan(flat), nil
}

// namedValues converts positional args to ordinal driver.NamedValues for a raw
// driver statement (database/sql's conversion is bypassed at the driver level).
func namedValues(args []any) ([]driver.NamedValue, error) {
	nvs := make([]driver.NamedValue, len(args))
	for i, a := range args {
		v, err := driver.DefaultParameterConverter.ConvertValue(a)
		if err != nil {
			return nil, fmt.Errorf("sqlite: explain arg %d: %w", i+1, err)
		}
		nvs[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return nvs, nil
}

func driverInt(v driver.Value) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int:
		return x
	default:
		return 0
	}
}

func driverString(v driver.Value) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}
