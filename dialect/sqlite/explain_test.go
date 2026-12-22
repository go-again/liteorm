package sqlite_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org"
	sqlite "liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type explUser struct {
	ID   int64  `orm:"id,pk"`
	City string `orm:"city"`
	Age  int    `orm:"age"`
}

func (explUser) TableName() string { return "users" }

func seedExplain(t *testing.T) (context.Context, *liteorm.DB) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[explUser](ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE INDEX users_city ON users(city)`,
		`INSERT INTO users(city, age) VALUES ('paris', 20), ('london', 25), ('paris', 30)`,
	} {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	return ctx, db
}

// TestExplainPlan drives both the portable (EXPLAIN QUERY PLAN as SQL) and the
// native (sqlite3_stmt_explain) paths and asserts they agree that the query uses
// the index, and that the tree renders with a QUERY PLAN header.
func TestExplainPlan(t *testing.T) {
	ctx, db := seedExplain(t)
	const q = `SELECT id, age FROM users WHERE city = ? ORDER BY age`

	portable, err := liteorm.ExplainPlan(ctx, db, q, "paris")
	if err != nil {
		t.Fatalf("ExplainPlan: %v", err)
	}
	if len(portable.Nodes) == 0 {
		t.Fatal("portable plan has no nodes")
	}
	if got := portable.String(); !strings.HasPrefix(got, "QUERY PLAN") || !strings.Contains(got, "users_city") {
		t.Errorf("portable plan should render a tree using users_city:\n%s", got)
	}

	native, err := sqlite.ExplainPlanNative(ctx, db, q, "paris")
	if err != nil {
		t.Fatalf("ExplainPlanNative: %v", err)
	}
	if len(native.Nodes) == 0 {
		t.Fatal("native plan has no nodes")
	}
	if got := native.String(); !strings.Contains(got, "users_city") {
		t.Errorf("native plan should use users_city:\n%s", got)
	}
}

// TestExplainPlanQueryBuilder proves the query-builder surface delegates to the
// portable path.
func TestExplainPlanQueryBuilder(t *testing.T) {
	ctx, db := seedExplain(t)
	p, err := query.Select[explUser](db).ExplainPlan(ctx)
	if err != nil {
		t.Fatalf("builder ExplainPlan: %v", err)
	}
	if len(p.Nodes) == 0 || !strings.HasPrefix(p.String(), "QUERY PLAN") {
		t.Errorf("builder plan malformed:\n%s", p.String())
	}
}
