package liteorm

import (
	"context"
	"fmt"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/unsupported"
)

// PlanNode is one step of a query plan: SQLite's EXPLAIN QUERY PLAN id/parent
// links resolved into a tree, with Detail the human-readable description (e.g.
// "SEARCH users USING INDEX users_city (city=?)").
type PlanNode struct {
	ID       int        // the step's id in the EXPLAIN QUERY PLAN rows
	Parent   int        // the id of the step this one is part of, 0 for a top-level step
	Detail   string     // what the step does, in the database's words
	Children []PlanNode // the steps this one is made of, in row order
}

// Plan is a query's execution plan — the forest of [PlanNode]s produced by
// EXPLAIN QUERY PLAN. Its String renders the familiar sqlite-CLI tree.
type Plan struct {
	Nodes []PlanNode // the top-level steps, in row order
}

// String renders the plan as an indented tree:
//
//	QUERY PLAN
//	`--SEARCH users USING INDEX users_city (city=?)
//	`--USE TEMP B-TREE FOR ORDER BY
func (p *Plan) String() string {
	var b strings.Builder
	b.WriteString("QUERY PLAN")
	var walk func(nodes []PlanNode, prefix string)
	walk = func(nodes []PlanNode, prefix string) {
		for i, n := range nodes {
			last := i == len(nodes)-1
			branch := "|--"
			if last {
				branch = "`--"
			}
			b.WriteByte('\n')
			b.WriteString(prefix)
			b.WriteString(branch)
			b.WriteString(n.Detail)
			childPrefix := prefix + "|  "
			if last {
				childPrefix = prefix + "   "
			}
			walk(n.Children, childPrefix)
		}
	}
	walk(p.Nodes, "")
	return b.String()
}

// ExplainPlan returns the query plan for query (with its bind args) as a [Plan].
// It runs the dialect's EXPLAIN QUERY PLAN form as ordinary SQL through sess, so
// it works on any session that supports it — local or over a remote backend such
// as quicSQL. The dialect must implement [dialect.QueryPlanExplainer] (SQLite
// does); otherwise it returns an error matching [ErrUnsupported]. For a local SQLite session that avoids
// re-preparing the statement, see liteorm.org/dialect/sqlite.ExplainPlanNative.
func ExplainPlan(ctx context.Context, sess Session, query string, args ...any) (*Plan, error) {
	d, ok := sess.Dialect().(dialect.QueryPlanExplainer)
	if !ok {
		return nil, unsupported.Mark(fmt.Errorf("liteorm: query plans are not supported by the %s dialect", sess.Dialect().Name()))
	}
	rows, err := sess.QueryContext(ctx, d.QueryPlanSQL(query), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var flat []PlanNode
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			return nil, err
		}
		flat = append(flat, PlanNode{ID: id, Parent: parent, Detail: detail})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return NewPlan(flat), nil
}

// NewPlan assembles flat EXPLAIN QUERY PLAN nodes (each with its id, parent id,
// and detail, in result order) into a *Plan tree. Backends that read the plan
// through a native path — e.g. liteorm.org/dialect/sqlite.ExplainPlanNative —
// use it to share this package's Plan type and tree rendering.
func NewPlan(flat []PlanNode) *Plan {
	return &Plan{Nodes: assemblePlanTree(flat)}
}

// assemblePlanTree links flat EXPLAIN QUERY PLAN rows (each carrying its own id
// and its parent's id) into a tree, preserving row order among siblings. Roots
// are rows whose parent id is not itself a node (SQLite uses parent 0 for top
// level). It builds recursively by id so a node's children are materialized
// before it is placed under its own parent.
func assemblePlanTree(flat []PlanNode) []PlanNode {
	if len(flat) == 0 {
		return nil
	}
	node := make(map[int]PlanNode, len(flat))
	for _, n := range flat {
		node[n.ID] = n
	}
	childIDs := map[int][]int{}
	var rootIDs []int
	for _, n := range flat {
		if _, ok := node[n.Parent]; ok && n.Parent != n.ID {
			childIDs[n.Parent] = append(childIDs[n.Parent], n.ID)
		} else {
			rootIDs = append(rootIDs, n.ID)
		}
	}
	var build func(id int) PlanNode
	build = func(id int) PlanNode {
		n := node[id]
		n.Children = nil
		for _, cid := range childIDs[id] {
			n.Children = append(n.Children, build(cid))
		}
		return n
	}
	roots := make([]PlanNode, 0, len(rootIDs))
	for _, id := range rootIDs {
		roots = append(roots, build(id))
	}
	return roots
}
