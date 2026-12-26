package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type qpItem struct {
	ID   int64
	Name string
	Grp  int64
}

func (qpItem) TableName() string { return "qp_items" }

// setupQPItems creates qp_items with ids 1..5 in groups 1,1,2,2,3 and returns
// a cleanup-registered db handle.
func setupQPItems(t *testing.T, b liveDB) {
	t.Helper()
	execAll(t, b.db,
		"DROP TABLE IF EXISTS qp_tags",
		"DROP TABLE IF EXISTS qp_items",
		"CREATE TABLE qp_items (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20) NOT NULL, grp INTEGER NOT NULL)",
		"INSERT INTO qp_items (id, name, grp) VALUES (1, 'a', 1), (2, 'b', 1), (3, 'c', 2), (4, 'd', 2), (5, 'e', 3)",
		"CREATE TABLE qp_tags (id INTEGER NOT NULL PRIMARY KEY, item_id INTEGER NOT NULL, name VARCHAR(20) NOT NULL)",
		"INSERT INTO qp_tags (id, item_id, name) VALUES (1, 1, 'x'), (2, 1, 'y'), (3, 2, 'x')",
	)
	t.Cleanup(func() {
		_, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS qp_tags")
		_, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS qp_items")
	})
}

func qpIDs(items []qpItem) []int64 {
	out := make([]int64, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func qpCount(t *testing.T, db *liteorm.DB) int64 {
	t.Helper()
	n, err := query.Select[qpItem](db).Count(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestEmptyCombinatorsAllBackends: an empty Or matches no row and an empty And
// matches every row; an UPDATE or DELETE filtered by nothing but an
// always-true predicate is refused like a WHERE-less write, while an explicit
// Where("1 = 1") still opts in.
func TestEmptyCombinatorsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			var none []query.Predicate
			got, err := query.Select[qpItem](b.db).Filter(query.Or(none...)).All(ctx)
			if err != nil || len(got) != 0 {
				t.Errorf("Select Filter(Or()) = %v, %v; want no rows", qpIDs(got), err)
			}
			got, err = query.Select[qpItem](b.db).Filter(query.And(none...)).All(ctx)
			if err != nil || len(got) != 5 {
				t.Errorf("Select Filter(And()) = %v, %v; want every row", qpIDs(got), err)
			}
			n, err := query.Delete[qpItem](b.db).Filter(query.Or(none...)).Exec(ctx)
			if err != nil || n != 0 {
				t.Errorf("Delete Filter(Or()) = %d, %v; want 0 rows deleted", n, err)
			}
			for name, p := range map[string]query.Predicate{
				"And()":          query.And(none...),
				"Not(Or())":      query.Not(query.Or(none...)),
				"NotIn()":        query.Col[int64]("id").NotIn(),
				"Or(x, And())":   query.Or(query.Col[int64]("id").Eq(1), query.And(none...)),
				"And(And(), ())": query.And(query.And(none...), query.And(none...)),
			} {
				if _, err := query.Delete[qpItem](b.db).Filter(p).Exec(ctx); err == nil {
					t.Errorf("Delete Filter(%s): want the WHERE-less write refusal", name)
				}
				if _, err := query.Update[qpItem](b.db).Set(query.Col[string]("name").To("z")).Filter(p).Exec(ctx); err == nil {
					t.Errorf("Update Filter(%s): want the WHERE-less write refusal", name)
				}
			}
			if c := qpCount(t, b.db); c != 5 {
				t.Fatalf("after the refused writes: %d rows, want 5", c)
			}
			n, err = query.Delete[qpItem](b.db).Filter(query.And(query.Col[int64]("id").Eq(5), query.And(none...))).Exec(ctx)
			if err != nil || n != 1 {
				t.Errorf("Delete Filter(And(id=5, And())) = %d, %v; want 1", n, err)
			}
			n, err = query.Update[qpItem](b.db).Set(query.Col[string]("name").To("z")).Where("1 = 1").Exec(ctx)
			if err != nil || n != 4 {
				t.Errorf("Update Where(1 = 1) = %d, %v; want 4", n, err)
			}
		})
	}
}

// TestLimitOffsetAllBackends: Offset without Limit skips rows; Limit(0)
// returns no rows; a negative limit or offset is a build error.
func TestLimitOffsetAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			byID := func() *query.SelectBuilder[qpItem] {
				return query.Select[qpItem](b.db).OrderBy(query.Asc(query.Col[int64]("id")))
			}
			got, err := byID().Offset(3).All(ctx)
			if err != nil || fmt.Sprint(qpIDs(got)) != "[4 5]" {
				t.Errorf("Offset(3) = %v, %v; want [4 5]", qpIDs(got), err)
			}
			got, err = query.Select[qpItem](b.db).Offset(4).All(ctx)
			if err != nil || len(got) != 1 {
				t.Errorf("Offset(4), no order = %v, %v; want one row", qpIDs(got), err)
			}
			got, err = byID().Limit(0).All(ctx)
			if err != nil || len(got) != 0 {
				t.Errorf("Limit(0) = %v, %v; want no rows", qpIDs(got), err)
			}
			got, err = byID().Limit(0).Offset(2).All(ctx)
			if err != nil || len(got) != 0 {
				t.Errorf("Limit(0).Offset(2) = %v, %v; want no rows", qpIDs(got), err)
			}
			got, err = query.Select[qpItem](b.db).Limit(0).All(ctx)
			if err != nil || len(got) != 0 {
				t.Errorf("Limit(0), no order = %v, %v; want no rows", qpIDs(got), err)
			}
			got, err = query.Select[qpItem](b.db).Distinct().Limit(0).All(ctx)
			if err != nil || len(got) != 0 {
				t.Errorf("Distinct().Limit(0) = %v, %v; want no rows", qpIDs(got), err)
			}
			sub := query.Select[qpItem](b.db).Project("1").Limit(0)
			got, err = query.Select[qpItem](b.db).Filter(query.NotExists(sub)).All(ctx)
			if err != nil || len(got) != 5 {
				t.Errorf("NOT EXISTS (subquery Limit(0)) = %v, %v; want every row", qpIDs(got), err)
			}
			if n, err := byID().Limit(0).Count(ctx); err != nil || n != 5 {
				t.Errorf("Limit(0).Count = %d, %v; want 5 (a count ignores the limit)", n, err)
			}
			if _, err := byID().Limit(-1).All(ctx); err == nil {
				t.Error("Limit(-1): want a build error")
			}
			if _, err := byID().Offset(-1).All(ctx); err == nil {
				t.Error("Offset(-1): want a build error")
			}
		})
	}
}

// TestSubqueryBuildErrorsAllBackends: a subquery that can't be built makes the
// outer query fail with the subquery's own error, before any SQL runs.
func TestSubqueryBuildErrorsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			typo := func() *query.SelectBuilder[qpItem] {
				return query.Select[qpItem](b.db).Project("id").OrderBy(query.Asc(query.Col[int64]("typo")))
			}
			check := func(name string, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), `unknown column "typo"`) {
					t.Errorf("%s: err = %v, want the subquery's unknown-column error", name, err)
				}
			}
			_, err := query.Select[qpItem](b.db).Filter(query.Exists(typo())).All(ctx)
			check("Exists", err)
			_, err = query.Select[qpItem](b.db).Filter(query.NotExists(typo())).All(ctx)
			check("NotExists", err)
			_, err = query.Select[qpItem](b.db).Filter(query.Col[int64]("id").InQuery(typo())).All(ctx)
			check("InQuery", err)
			_, err = query.Select[qpItem](b.db).Filter(query.Not(query.Or(query.Col[int64]("id").Eq(1), query.Exists(typo())))).All(ctx)
			check("Exists nested in Not(Or)", err)
			_, err = query.Delete[qpItem](b.db).Filter(query.Col[int64]("id").InQuery(typo())).Exec(ctx)
			check("Delete InQuery", err)
			nested := query.Select[qpItem](b.db).Project("id").Filter(query.Exists(typo()))
			_, err = query.Select[qpItem](b.db).Filter(query.Col[int64]("id").InQuery(nested)).All(ctx)
			check("InQuery of a subquery with a bad Exists", err)
			type row struct {
				ID  int64
				Has bool
				N   int64
			}
			_, err = query.Into[qpItem, row](ctx, query.Select[qpItem](b.db), query.Name("id"), query.ExistsSubquery("has", typo()))
			check("ExistsSubquery", err)
			_, err = query.Into[qpItem, row](ctx, query.Select[qpItem](b.db), query.Name("id"), query.ScalarSubquery("n", typo()))
			check("ScalarSubquery", err)
			_, err = query.Select[qpItem](b.db).WithCTE("c", typo()).From("c").All(ctx)
			check("With", err)
			if c := qpCount(t, b.db); c != 5 {
				t.Fatalf("%d rows, want 5", c)
			}
		})
	}
}

// TestDistinctAndCompoundPagingAllBackends: a DISTINCT or compound query with
// a limit and no explicit order runs on every backend.
func TestDistinctAndCompoundPagingAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			got, err := query.Select[qpItem](b.db).Distinct().Limit(2).All(ctx)
			if err != nil || len(got) != 2 {
				t.Errorf("Distinct().Limit(2) = %v, %v; want 2 rows", qpIDs(got), err)
			}
			if _, err := query.Select[qpItem](b.db).Distinct().First(ctx); err != nil {
				t.Errorf("Distinct().First: %v", err)
			}
			got, err = query.Select[qpItem](b.db).Distinct().Offset(4).All(ctx)
			if err != nil || len(got) != 1 {
				t.Errorf("Distinct().Offset(4) = %v, %v; want 1 row", qpIDs(got), err)
			}
			lo := query.Select[qpItem](b.db).Filter(query.Col[int64]("id").Le(2))
			hi := query.Select[qpItem](b.db).Filter(query.Col[int64]("id").Ge(4))
			got, err = lo.Union(hi).Limit(3).All(ctx)
			if err != nil || len(got) != 3 {
				t.Errorf("Union().Limit(3) = %v, %v; want 3 rows", qpIDs(got), err)
			}
			type grp struct{ Grp int64 }
			gs, err := query.Into[qpItem, grp](ctx, query.Select[qpItem](b.db).Distinct().Limit(2), query.Name("grp"))
			if err != nil || len(gs) != 2 {
				t.Errorf("Into(grp) Distinct().Limit(2) = %v, %v; want 2 rows", gs, err)
			}
		})
	}
}

// TestCompoundArmsAndCountAllBackends: a compound arm carrying its own order,
// limit, offset or CTE is a build error; Count over a query with a CTE, and
// over a distinct join projecting two same-named columns, counts correctly.
func TestCompoundArmsAndCountAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			setupQPItems(t, b)
			base := func() *query.SelectBuilder[qpItem] { return query.Select[qpItem](b.db) }
			for name, arm := range map[string]*query.SelectBuilder[qpItem]{
				"Limit":   base().Limit(1),
				"Offset":  base().Offset(1),
				"Order":   base().OrderBy(query.Asc(query.Col[int64]("id"))),
				"OrderBy": base().OrderBy(query.OrderExpr("id")),
				"With":    base().WithCTE("c", base()).From("c"),
			} {
				_, err := base().Union(arm).All(ctx)
				if err == nil || !strings.Contains(err.Error(), "arm") {
					t.Errorf("Union with an arm carrying %s: err = %v, want a build error naming the arm", name, err)
				}
			}
			cte := base().WithCTE("c", base().Filter(query.Col[int64]("grp").Le(2))).From("c")
			n, err := cte.Distinct().Count(ctx)
			if err != nil || n != 4 {
				t.Errorf("Distinct Count over a CTE = %d, %v; want 4", n, err)
			}
			n, err = base().WithCTE("c", base().Filter(query.Col[int64]("grp").Eq(1))).From("c").
				Union(base().Filter(query.Col[int64]("id").Eq(5))).Count(ctx)
			if err != nil || n != 3 {
				t.Errorf("Count of a CTE query's UNION = %d, %v; want 3", n, err)
			}
			n, err = base().GroupBy(query.RawExpr("grp")).Project("grp").Count(ctx)
			if err != nil || n != 3 {
				t.Errorf("grouped Count = %d, %v; want 3", n, err)
			}
			n, err = base().GroupBy(query.Name("grp")).Having("COUNT(*) > ?", 1).Count(ctx)
			if all, err2 := base().GroupBy(query.Name("grp")).Having("COUNT(*) > ?", 1).Project("grp").Count(ctx); err != nil || err2 != nil || n != all || n == 0 {
				t.Errorf("grouped Count without a projection = %d, %v; want %d, %v", n, err, all, err2)
			}
			n, err = base().Distinct().Project("qp_items.id", "qp_tags.id").
				InnerJoin("qp_tags", "qp_tags.item_id = qp_items.id").Count(ctx)
			if err != nil || n != 3 {
				t.Errorf("Count of a distinct join projecting two id columns = %d, %v; want 3", n, err)
			}
		})
	}
}

// qpAcct has an auto-increment key and a unique email, for upserts.
type qpAcct struct {
	ID    int64  `orm:"id,pk,auto"`
	Email string `orm:"email,unique,size:100"`
	Name  string `orm:"name,size:100"`
}

func (qpAcct) TableName() string { return "qp_accts" }

// TestUpsertKeepsKeyAllBackends: an upsert that updates the conflicting row,
// or does nothing, leaves the model's key as it was (on MySQL the key is read
// from LastInsertId, which only an insert sets).
func TestUpsertKeepsKeyAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "qp_accts")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS qp_accts") })
			if err := orm.AutoMigrate[qpAcct](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			r := query.NewRepo[qpAcct](b.db)
			for _, e := range []string{"a@x", "b@x", "c@x"} {
				if err := r.Insert(ctx, &qpAcct{Email: e, Name: "n"}); err != nil {
					t.Fatal(err)
				}
			}
			b2, err := query.Select[qpAcct](b.db).Filter(query.Col[string]("email").Eq("b@x")).First(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				name string
				oc   query.OnConflictSpec
			}{
				{"DoUpdate (changed)", query.OnConflict("email").DoUpdate("name")},
				{"DoUpdate (unchanged)", query.OnConflict("email").DoUpdate("name")},
				{"DoNothing", query.OnConflict("email").DoNothing()},
			} {
				v := b2
				v.Name = "m"
				if err := r.Upsert(ctx, &v, c.oc); err != nil {
					t.Fatalf("%s: %v", c.name, err)
				}
				if v.ID != b2.ID {
					t.Errorf("%s: key = %d after the upsert, want %d", c.name, v.ID, b2.ID)
				}
			}
			// A model without its key that matches an existing row: DoNothing
			// leaves the key unset; DoUpdate leaves it unset or reads back the
			// updated row's key, never another value.
			v := qpAcct{Email: "c@x", Name: "n"}
			if err := r.Upsert(ctx, &v, query.OnConflict("email").DoNothing()); err != nil || v.ID != 0 {
				t.Errorf("DoNothing without a key: key = %d, %v; want 0", v.ID, err)
			}
			c3, err := query.Select[qpAcct](b.db).Filter(query.Col[string]("email").Eq("c@x")).First(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"q", "q"} {
				v = qpAcct{Email: "c@x", Name: name}
				if err := r.Upsert(ctx, &v, query.OnConflict("email").DoUpdate("name")); err != nil || (v.ID != 0 && v.ID != c3.ID) {
					t.Errorf("DoUpdate without a key (name %s): key = %d, %v; want 0 or %d", name, v.ID, err, c3.ID)
				}
				t.Logf("DoUpdate without a key: key %d (row key %d)", v.ID, c3.ID)
			}
			fresh := qpAcct{Email: "d@x", Name: "n"}
			if err := r.Upsert(ctx, &fresh, query.OnConflict("email").DoUpdate("name")); err != nil {
				t.Fatal(err)
			}
			if fresh.ID == 0 || fresh.ID == b2.ID {
				t.Errorf("inserting upsert: key = %d, want the new row's key", fresh.ID)
			}
			got, err := r.Get(ctx, fresh.ID)
			if err != nil || got.Email != "d@x" {
				t.Errorf("Get(%d) = %+v, %v; want d@x", fresh.ID, got, err)
			}
		})
	}
}

// qpMember is a soft-delete model with a unique email: AutoMigrate gives it a
// unique index over the live rows only.
type qpMember struct {
	ID        int64        `orm:"id,pk,auto"`
	Email     string       `orm:"email,unique,size:100"`
	Name      string       `orm:"name,size:100"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (qpMember) TableName() string { return "qp_members" }

// TestUpsertSoftDeleteUniqueAllBackends: an upsert whose conflict columns are
// a soft-delete model's unique column targets the live-rows-only index: it
// updates the live row, and a soft-deleted row with the same value is left
// alone while a new live row is inserted. On a server whose unique index covers
// all rows, the soft-deleted row is the conflicting one: it is updated and stays
// deleted.
func TestUpsertSoftDeleteUniqueAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "qp_members")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS qp_members") })
			if err := orm.AutoMigrate[qpMember](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[qpMember](b.db)
			if err := repo.Upsert(ctx, &qpMember{Email: "a@x", Name: "1"}, query.OnConflict("email").DoUpdate("name")); err != nil {
				t.Fatalf("orm Upsert insert: %v", err)
			}
			if err := repo.Upsert(ctx, &qpMember{Email: "a@x", Name: "2"}, query.OnConflict("email").DoUpdate("name")); err != nil {
				t.Fatalf("orm Upsert update: %v", err)
			}
			qr := query.NewRepo[qpMember](b.db)
			if err := qr.Upsert(ctx, &qpMember{Email: "a@x", Name: "3"}, query.OnConflict("email").DoUpdate("name")); err != nil {
				t.Fatalf("query Upsert update: %v", err)
			}
			if err := qr.Upsert(ctx, &qpMember{Email: "a@x", Name: "4"}, query.OnConflict("email").DoNothing()); err != nil {
				t.Fatalf("query Upsert do nothing: %v", err)
			}
			all, err := query.Select[qpMember](b.db).All(ctx)
			if err != nil || len(all) != 1 || all[0].Name != "3" {
				t.Fatalf("rows = %+v, %v; want one row named 3", all, err)
			}
			live := all[0]
			if err := repo.Delete(ctx, &live); err != nil {
				t.Fatal(err)
			}
			if err := repo.Upsert(ctx, &qpMember{Email: "a@x", Name: "5"}, query.OnConflict("email").DoUpdate("name")); err != nil {
				t.Fatalf("orm Upsert next to a soft-deleted row: %v", err)
			}
			all, err = query.Select[qpMember](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if !indexesLiveRows(b.db) {
				if err != nil || len(all) != 1 || all[0].Name != "5" || !all[0].DeletedAt.Valid {
					t.Errorf("rows = %+v, %v; want the soft-deleted row alone, updated to 5", all, err)
				}
				return
			}
			if err != nil || len(all) != 2 || all[0].Name != "3" || !all[0].DeletedAt.Valid || all[1].Name != "5" || all[1].DeletedAt.Valid {
				t.Errorf("rows = %+v, %v; want the soft-deleted row 3 untouched and a live row 5", all, err)
			}
		})
	}
}

type qpBulk struct {
	ID   int64 `orm:"id,pk,noauto"`
	Name string
}

func (qpBulk) TableName() string { return "qp_bulk" }

// TestInsertManyAtomicAllBackends: an InsertMany on a *DB that needs several
// statements and fails part-way leaves no row behind.
func TestInsertManyAtomicAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS qp_bulk", "CREATE TABLE qp_bulk (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20) NOT NULL)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS qp_bulk") })
			vs := make([]qpBulk, 1200)
			for i := range vs {
				vs[i] = qpBulk{ID: int64(i + 1), Name: "n"}
			}
			vs[1100].ID = 1 // a duplicate key in the last chunk
			err := query.NewRepo[qpBulk](b.db).InsertMany(ctx, vs)
			if !errors.Is(err, liteorm.ErrUnique) {
				t.Fatalf("InsertMany: err = %v, want a unique violation", err)
			}
			n, err := query.Select[qpBulk](b.db).Count(ctx)
			if err != nil || n != 0 {
				t.Errorf("after the failed InsertMany: %d rows, %v; want 0", n, err)
			}
			vs[1100].ID = 1101
			if err := query.NewRepo[qpBulk](b.db).InsertMany(ctx, vs); err != nil {
				t.Fatal(err)
			}
			if n, err := query.Select[qpBulk](b.db).Count(ctx); err != nil || n != 1200 {
				t.Errorf("InsertMany: %d rows, %v; want 1200", n, err)
			}
		})
	}
}
