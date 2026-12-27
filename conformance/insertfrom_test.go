package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ifNetwork is a source of rows.
type ifNetwork struct {
	ID     int64
	Name   string `orm:"name,size:50"`
	Region string `orm:"region,size:20"`
	Active bool
	Score  int64
	Alias  *string `orm:"alias,size:50"`
}

// ifWork is a target. It has columns of the names that the source has too.
type ifWork struct {
	ID         int64
	Kind       string    `orm:"kind,size:20,uniqueindex:ux_if_work:1"`
	ResourceID int64     `orm:"resource_id,uniqueindex:ux_if_work:2"`
	DueAt      time.Time `orm:"due_at,notnull"`
	Seq        int64     `orm:"seq,notnull"`
	Name       *string   `orm:"name,size:50"`
	Score      int64     `orm:"score,notnull,default:7"`
}

func (ifNetwork) TableName() string { return "if_networks" }
func (ifWork) TableName() string    { return "if_work" }

var (
	ifKind     = query.Col[string]("kind")
	ifResource = query.Col[int64]("resource_id")
	ifDue      = query.Col[time.Time]("due_at")
	ifSeq      = query.Col[int64]("seq")
	ifID       = query.Col[int64]("id")
	ifName     = query.Col[string]("name")
	ifScore    = query.Col[int64]("score")
	ifRegion   = query.Col[string]("region")
)

// ifNow is the database's clock.
func ifNow(b liveDB) string {
	switch b.id {
	case conformance.BackendMSSQL:
		return "SYSUTCDATETIME()"
	case conformance.BackendMySQL, conformance.BackendMariaDB:
		return "NOW(6)"
	case conformance.BackendPostgres:
		return "now()"
	}
	return "CURRENT_TIMESTAMP"
}

// ifSetUp makes the tables of ifNetwork and ifWork anew, with the networks n1 to n6: the odd
// ones in "north" and the others in "south", the score of each ten times its number, and n6
// inactive.
func ifSetUp(t *testing.T, b liveDB) []ifNetwork {
	t.Helper()
	ctx := context.Background()
	drop := func() { dropTables(t, b.db, "if_networks", "if_work", "cia_log") }
	drop()
	t.Cleanup(drop)
	if err := orm.AutoMigrateAll(ctx, b.db, []any{ifNetwork{}, ifWork{}, ciaLog{}}); err != nil {
		t.Fatal(err)
	}
	networks := make([]ifNetwork, 6)
	for i := range networks {
		n := &networks[i]
		*n = ifNetwork{Name: fmt.Sprintf("n%d", i+1), Region: []string{"north", "south"}[i%2], Active: i < 5, Score: int64(10 * (i + 1))}
		if err := query.NewRepo[ifNetwork](b.db).Insert(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	return networks
}

// ifWorks returns the rows of if_work in the order of their keys.
func ifWorks(t *testing.T, sess liteorm.Session) []ifWork {
	t.Helper()
	rows, err := query.Select[ifWork](sess).OrderBy(query.Asc(ifID)).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// ifShort writes rows as "kind:resource:seq:score".
func ifShort(rows []ifWork) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s:%d:%d:%d", r.Kind, r.ResourceID, r.Seq, r.Score))
	}
	slices.Sort(out)
	return out
}

// TestInsertFrom: one statement makes a row for each row of the source and leaves out those
// that are there, again and again, and in every session that runs it at the same time.
func TestInsertFrom(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			networks := ifSetUp(t, b)
			oc := query.OnConflict("kind", "resource_id").DoNothing()
			if !hasConflictFilter(b.db) || b.id == conformance.BackendMSSQL {
				// A conflict on any key needs a column there.
			} else {
				oc = query.OnConflict().DoNothing()
			}
			enqueue := func(sess liteorm.Session) (int64, error) {
				return query.InsertFrom[ifWork](sess, query.Select[ifNetwork](sess)).
					Set(
						ifKind.To("network"),
						ifResource.ToExpr("?", ifID),
						ifDue.ToExpr(ifNow(b)),
						ifSeq.To(0),
					).
					OnConflict(oc).
					Exec(ctx)
			}
			before := time.Now()
			for i, want := range []int64{6, 0, 0} {
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
					n, err := enqueue(tx)
					if n != want {
						t.Errorf("run %d inserted %d rows, want %d", i+1, n, want)
					}
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			rows := ifWorks(t, b.db)
			if len(rows) != len(networks) {
				t.Fatalf("%d rows, want %d", len(rows), len(networks))
			}
			for i, r := range rows {
				if r.Kind != "network" || r.ResourceID != networks[i].ID || r.Seq != 0 || r.Name != nil || r.Score != 7 {
					t.Errorf("row %+v of network %+v", r, networks[i])
				}
				if d := r.DueAt.Sub(before).Abs(); d > 24*time.Hour {
					t.Errorf("due at %v, want about %v", r.DueAt, before)
				}
			}
			more := ifNetwork{Name: "n7", Active: true}
			if err := query.NewRepo[ifNetwork](b.db).Insert(ctx, &more); err != nil {
				t.Fatal(err)
			}
			if n, err := enqueue(b.db); err != nil || n != 1 {
				t.Errorf("with one more network: %d, %v; want 1", n, err)
			}
		})
	}
}

// TestInsertFromAtOnce: of several sessions that insert the same rows at the same time, each
// row comes from one, and none fails. No update of a row that they all update is lost.
func TestInsertFromAtOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			networks := ifSetUp(t, b)
			for round := range 10 {
				var wg sync.WaitGroup
				var mu sync.Mutex
				var total int64
				for range 6 {
					wg.Go(func() {
						n, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
							Set(ifKind.To(fmt.Sprint("round", round)), ifResource.ToExpr("?", ifID), ifDue.To(time.Now()), ifSeq.To(1)).
							OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).Exec(ctx)
						mu.Lock()
						defer mu.Unlock()
						total += n
						if err != nil {
							t.Errorf("round %d: %v", round, err)
						}
					})
				}
				wg.Wait()
				if total != int64(len(networks)) {
					t.Errorf("round %d: the sessions say that they inserted %d rows, want %d", round, total, len(networks))
				}
			}
			if n, err := query.Select[ifWork](b.db).Count(ctx); err != nil || n != int64(10*len(networks)) {
				t.Errorf("%d rows, %v; want %d", n, err, 10*len(networks))
			}
			var wg sync.WaitGroup
			for range 6 {
				wg.Go(func() {
					for range 5 {
						n, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
							Set(ifKind.To("updated"), ifResource.ToExpr("?", ifID), ifDue.To(time.Now()), ifSeq.To(1)).
							OnConflict(query.OnConflict("kind", "resource_id").Set(ifSeq.ToExpr("? + ?", ifSeq, ifSeq.Proposed()))).Exec(ctx)
						if err != nil || n != int64(len(networks)) {
							t.Errorf("an update: %d, %v; want %d", n, err, len(networks))
						}
					}
				})
			}
			wg.Wait()
			updated, err := query.Select[ifWork](b.db).Filter(ifKind.Eq("updated"), ifSeq.Eq(30)).Count(ctx)
			if err != nil || updated != int64(len(networks)) {
				t.Errorf("%d rows were updated each time, %v; want %d", updated, err, len(networks))
			}
		})
	}
}

// TestInsertFromWaits: a statement that meets the rows of an open transaction waits for its
// end, and then leaves out the rows that were committed.
func TestInsertFromWaits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	type answer struct {
		n   int64
		err error
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			enqueue := func(sess liteorm.Session, kind string) (a answer) {
				a.n, a.err = query.InsertFrom[ifWork](sess, query.Select[ifNetwork](sess)).
					Set(ifKind.To(kind), ifResource.ToExpr("?", ifID), ifDue.To(time.Now()), ifSeq.To(0)).
					OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).Exec(ctx)
				return a
			}
			for kind, commit := range map[string]bool{"committed": true, "undone": false} {
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if a := enqueue(tx, kind); a.err != nil || a.n != 6 {
					t.Fatalf("the first session: %+v", a)
				}
				second := make(chan answer, 1)
				go func() { second <- enqueue(b.db, kind) }()
				select {
				case a := <-second:
					t.Errorf("the second session didn't wait: %+v", a)
				case <-time.After(300 * time.Millisecond):
				}
				end, want := tx.Rollback, int64(6)
				if commit {
					end, want = tx.Commit, 0
				}
				if err := end(ctx); err != nil {
					t.Fatal(err)
				}
				if a := <-second; a.err != nil || a.n != want {
					t.Errorf("%s: the second session got %+v, want %d", kind, a, want)
				}
			}
		})
	}
}

// TestInsertFromSources: each form of a query is a source, with a conflict clause and
// without one.
func TestInsertFromSources(t *testing.T) {
	ctx := t.Context()
	of := func(c query.Column[int64]) query.Column[int64] { return c.Of("if_networks") }
	type source struct {
		name  string
		query func(b liveDB, sel func() *query.SelectBuilder[ifNetwork]) query.Subquery
		set   []query.Assignment // beside kind and due_at
		want  []string           // resource:seq
	}
	each := []query.Assignment{ifResource.ToExpr("?", ifID), ifSeq.ToExpr("? + ?", ifScore, 1)}
	type sel = func() *query.SelectBuilder[ifNetwork]
	sources := []source{
		{"filters", func(b liveDB, s sel) query.Subquery {
			return s().Filter(ifRegion.Eq("north")).Where("? > ?", ifScore, 10)
		}, each, []string{"3:31", "5:51"}},
		{"a subquery in a filter", func(b liveDB, s sel) query.Subquery {
			return s().Filter(ifID.InQuery(s().Project("id").Filter(ifScore.Le(20))))
		}, each, []string{"1:11", "2:21"}},
		{"order, limit and offset", func(b liveDB, s sel) query.Subquery {
			return s().OrderBy(query.Desc(ifScore)).Limit(2).Offset(1)
		}, each, []string{"4:41", "5:51"}},
		// The target's seq, and the item for it, must not be taken for the source's score.
		{"order by a column with the name of a target column", func(b liveDB, s sel) query.Subquery {
			return s().OrderBy(query.Desc(ifScore)).Limit(2)
		}, []query.Assignment{ifResource.ToExpr("?", ifID), ifSeq.To(0), ifScore.ToExpr("0 - ?", ifScore)}, []string{"5:0", "6:0"}},
		{"limit alone", func(b liveDB, s sel) query.Subquery { return s().Filter(ifID.Eq(2)).Limit(5) }, each, []string{"2:21"}},
		{"a join", func(b liveDB, s sel) query.Subquery {
			return s().InnerJoin("if_networks_2", "if_networks_2.score = ? + ?", ifScore, 10).Filter(of(ifID).Le(2))
		}, []query.Assignment{ifResource.ToExpr("?", ifID.Of("if_networks_2")), ifSeq.ToExpr("?", ifScore)}, []string{"2:10", "3:20"}},
		{"a raw join at the end", func(b liveDB, s sel) query.Subquery {
			return s().Join("JOIN if_networks_2 ON if_networks_2.id = if_networks.id")
		}, each, []string{"1:11", "2:21", "3:31", "4:41", "5:51", "6:61"}},
		{"groups", func(b liveDB, s sel) query.Subquery {
			return s().GroupBy(ifRegion.Expr()).Having("max(?) > ?", ifScore, 50)
		}, []query.Assignment{ifResource.ToExpr("count(*)"), ifSeq.ToExpr("max(?)", ifScore)}, []string{"3:60"}},
		{"distinct values", func(b liveDB, s sel) query.Subquery { return s().Distinct() },
			[]query.Assignment{ifResource.ToExpr("? % 2", ifID), ifSeq.To(4)}, []string{"0:4", "1:4"}},
		{"distinct values, ordered and limited", func(b liveDB, s sel) query.Subquery {
			return s().Distinct().OrderBy(query.Desc(ifScore)).Limit(2)
		}, []query.Assignment{ifResource.ToExpr("?", ifScore), ifSeq.To(4)}, []string{"50:4", "60:4"}},
		{"distinct values, limited", func(b liveDB, s sel) query.Subquery { return s().Distinct().Filter(ifID.Eq(4)).Limit(2) },
			[]query.Assignment{ifResource.ToExpr("?", ifScore), ifSeq.To(4)}, []string{"40:4"}},
		{"distinct bound values", func(b liveDB, s sel) query.Subquery { return s().Distinct() },
			[]query.Assignment{ifResource.To(9), ifSeq.To(4)}, []string{"9:4"}},
		{"distinct bound values of no row", func(b liveDB, s sel) query.Subquery { return s().Distinct().Filter(ifID.Eq(99)) },
			[]query.Assignment{ifResource.To(9), ifSeq.To(4)}, nil},
		{"a union", func(b liveDB, s sel) query.Subquery {
			return s().Filter(ifID.Le(2)).Union(s().Filter(ifID.Ge(2))).OrderBy(query.Desc(ifID)).Limit(5)
		}, each, []string{"2:21", "3:31", "4:41", "5:51", "6:61"}},
		{"a union with no order", func(b liveDB, s sel) query.Subquery {
			return s().Filter(ifID.Eq(1)).UnionAll(s().Filter(ifID.Eq(6)))
		}, each, []string{"1:11", "6:61"}},
		{"distinct values of a union", func(b liveDB, s sel) query.Subquery { return s().UnionAll(s()).Distinct() },
			[]query.Assignment{ifResource.ToExpr("? % 2", ifID), ifSeq.To(4)}, []string{"0:4", "1:4"}},
		{"a projected union", func(b liveDB, s sel) query.Subquery {
			return s().Project("id", "score").Filter(ifID.Eq(1)).UnionAll(s().Project("score", "id").Filter(ifID.Eq(6)))
		}, each, []string{"1:11", "60:7"}},
		{"a common table expression", func(b liveDB, s sel) query.Subquery {
			return s().WithCTE("best", s().Filter(ifScore.Gt(40))).From("best").Filter(of(ifID).Gt(0))
		}, []query.Assignment{ifResource.ToExpr("?", of(ifID)), ifSeq.ToExpr("best.score")}, []string{"5:50", "6:60"}},
		{"a union of a common table expression", func(b liveDB, s sel) query.Subquery {
			return s().WithCTE("best", s().Filter(ifScore.Gt(40))).From("best").Filter(ifID.Eq(5)).UnionAll(s().Filter(ifID.Eq(1)))
		}, []query.Assignment{ifResource.ToExpr("?", of(ifID)), ifSeq.ToExpr("?", ifScore)}, []string{"1:10", "5:50"}},
		{"a subquery", func(b liveDB, s sel) query.Subquery {
			return query.FromSubquery[ifNetwork](b.db, "sub", s().Filter(ifID.Ge(3))).Filter(ifID.Le(4))
		}, []query.Assignment{ifResource.ToExpr("?", ifID), ifSeq.ToExpr("sub.score")}, []string{"3:30", "4:40"}},
		{"another table", func(b liveDB, s sel) query.Subquery {
			return s().From("if_networks_2").Filter(of(ifID).Eq(4))
		}, []query.Assignment{ifResource.ToExpr("?", of(ifID)), ifSeq.ToExpr("?", ifScore)}, []string{"4:40"}},
		{"locked rows", func(b liveDB, s sel) query.Subquery {
			if b.id == conformance.BackendSQLite {
				return s().Filter(ifID.Le(2))
			}
			return s().Filter(ifID.Le(2)).ForUpdate()
		}, []query.Assignment{ifResource.ToExpr("?", ifID), ifSeq.ToExpr("CASE WHEN ? IN ? THEN 1 ELSE 2 END", ifID, []int64{2, 3})}, []string{"1:2", "2:1"}},
		{"a projection, which the assignments replace", func(b liveDB, s sel) query.Subquery {
			return s().Project("nothing").Filter(ifID.Eq(4))
		}, each, []string{"4:41"}},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			dropTables(t, b.db, "if_networks_2")
			t.Cleanup(func() { dropTables(t, b.db, "if_networks_2") })
			if b.id == conformance.BackendMSSQL {
				execAll(t, b.db, "SELECT * INTO if_networks_2 FROM if_networks")
			} else {
				execAll(t, b.db, "CREATE TABLE if_networks_2 AS SELECT * FROM if_networks")
			}
			for _, s := range sources {
				for _, conflict := range []bool{false, true} {
					name := s.name
					if conflict {
						name += ", with a conflict clause"
					}
					execAll(t, b.db, "DELETE FROM if_work")
					in := query.InsertFrom[ifWork](b.db, s.query(b, func() *query.SelectBuilder[ifNetwork] { return query.Select[ifNetwork](b.db) })).
						Set(ifKind.To("k"), ifDue.To(time.Now())).Set(s.set...)
					if conflict {
						in.OnConflict(query.OnConflict("kind", "resource_id").DoNothing())
					}
					for run, want := range []int64{int64(len(s.want)), 0} {
						if run > 0 && !conflict {
							break
						}
						if n, err := in.Exec(ctx); err != nil || n != want {
							t.Errorf("%s, run %d: %d, %v; want %d", name, run+1, n, err, want)
						}
					}
					got := []string{}
					for _, r := range ifWorks(t, b.db) {
						got = append(got, fmt.Sprintf("%d:%d", r.ResourceID, r.Seq))
					}
					slices.Sort(got)
					if !slices.Equal(got, append([]string{}, s.want...)) {
						t.Errorf("%s: %v, want %v", name, got, s.want)
					}
				}
			}
		})
	}
}

// TestInsertFromDuplicates: of the rows of the source with one key the first is inserted, by
// the order of the source where it has one, and rows with a NULL in the key don't conflict.
func TestInsertFromDuplicates(t *testing.T) {
	ctx := t.Context()
	oc := query.OnConflict("kind", "resource_id").DoNothing()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			for _, c := range []struct {
				name string
				src  *query.SelectBuilder[ifNetwork]
				want []string
			}{
				{"ascending", query.Select[ifNetwork](b.db).OrderBy(query.Asc(ifScore)), []string{"north:1:10:7", "south:1:20:7"}},
				{"descending", query.Select[ifNetwork](b.db).OrderBy(query.Desc(ifScore)), []string{"north:1:50:7", "south:1:60:7"}},
				{"descending, limited", query.Select[ifNetwork](b.db).OrderBy(query.Desc(ifScore)).Limit(3).Offset(1), []string{"north:1:50:7", "south:1:40:7"}},
				{"distinct", query.Select[ifNetwork](b.db).Distinct().OrderBy(query.Desc(ifScore)), []string{"north:1:50:7", "south:1:60:7"}},
			} {
				execAll(t, b.db, "DELETE FROM if_work")
				in := query.InsertFrom[ifWork](b.db, c.src).
					Set(ifKind.ToExpr("?", ifRegion), ifResource.To(1), ifSeq.ToExpr("?", ifScore), ifDue.To(time.Now())).OnConflict(oc)
				if n, err := in.Exec(ctx); err != nil || n != 2 {
					t.Errorf("%s: %d, %v; want 2", c.name, n, err)
				}
				if got := ifShort(ifWorks(t, b.db)); !slices.Equal(got, c.want) {
					t.Errorf("%s: %v, want %v", c.name, got, c.want)
				}
			}
			if b.db.Dialect().Features().Has(dialect.FeatDistinctOn) {
				execAll(t, b.db, "DELETE FROM if_work")
				best := query.Select[ifNetwork](b.db).DistinctOn(ifRegion.Expr()).OrderBy(query.Asc(ifRegion), query.Desc(ifScore))
				n, err := query.InsertFrom[ifWork](b.db, best).
					Set(ifKind.To("best"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).Exec(ctx)
				if got, want := ifShort(ifWorks(t, b.db)), []string{"best:5:1:7", "best:6:1:7"}; err != nil || n != 2 || !slices.Equal(got, want) {
					t.Errorf("DISTINCT ON: %d, %v, %v; want %v", n, err, got, want)
				}
				execAll(t, b.db, "DELETE FROM if_work")
				best = query.Select[ifNetwork](b.db).Filter(ifScore.Le(50)).UnionAll(query.Select[ifNetwork](b.db).Filter(ifScore.Gt(20))).
					DistinctOn(ifRegion.Expr()).OrderBy(query.Asc(ifRegion), query.Desc(ifScore))
				n, err = query.InsertFrom[ifWork](b.db, best).
					Set(ifKind.To("best"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).Exec(ctx)
				if got, want := ifShort(ifWorks(t, b.db)), []string{"best:5:1:7", "best:6:1:7"}; err != nil || n != 2 || !slices.Equal(got, want) {
					t.Errorf("DISTINCT ON of a union: %d, %v, %v; want %v", n, err, got, want)
				}
			}
			execAll(t, b.db, "DELETE FROM if_work")
			in := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
				Set(ifKind.To("one"), ifResource.To(1), ifSeq.To(1), ifDue.To(time.Now())).OnConflict(oc)
			if n, err := in.Exec(ctx); err != nil || n != 1 {
				t.Errorf("bound keys: %d, %v; want 1", n, err)
			}
			for run, want := range []int64{3, 3} { // six rows in two regions, half of them with no key
				in := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
					Set(ifKind.ToExpr("CASE WHEN ? = 'north' THEN NULL ELSE 'null' END", ifRegion), ifResource.To(1), ifSeq.To(1), ifDue.To(time.Now())).OnConflict(oc)
				if run == 0 {
					want++
				}
				if n, err := in.Exec(ctx); err != nil || n != want {
					t.Errorf("NULL in the key, run %d: %d, %v; want %d", run+1, n, err, want)
				}
			}
		})
	}
}

// TestInsertFromItself: a table can be the source of its own rows.
func TestInsertFromItself(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			if _, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
				Set(ifKind.To("a"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			again := query.InsertFrom[ifWork](b.db, query.Select[ifWork](b.db).Filter(ifResource.Le(4)).OrderBy(query.Asc(ifResource))).
				Set(ifKind.To("b"), ifResource.ToExpr("?", ifResource), ifSeq.ToExpr("? + 1", ifSeq), ifDue.ToExpr("?", ifDue)).
				OnConflict(query.OnConflict("kind", "resource_id").DoNothing())
			for run, want := range []int64{4, 0} {
				if n, err := again.Exec(ctx); err != nil || n != want {
					t.Errorf("run %d: %d, %v; want %d", run+1, n, err, want)
				}
			}
			if _, err := query.InsertFrom[ifWork](b.db, query.Select[ifWork](b.db).Filter(ifKind.Eq("b"))).
				Set(ifKind.To("c"), ifResource.ToExpr("?", ifResource), ifSeq.ToExpr("? + 1", ifSeq), ifDue.ToExpr("?", ifDue)).Exec(ctx); err != nil {
				t.Error(err)
			}
			want := []string{"a:1:1:7", "a:2:1:7", "a:3:1:7", "a:4:1:7", "a:5:1:7", "a:6:1:7", "b:1:2:7", "b:2:2:7", "b:3:2:7", "b:4:2:7", "c:1:3:7", "c:2:3:7", "c:3:3:7", "c:4:3:7"}
			if got := ifShort(ifWorks(t, b.db)); !slices.Equal(got, want) {
				t.Errorf("%v, want %v", got, want)
			}
		})
	}
}

// TestInsertFromWithTriggers: what the triggers of the table write isn't counted.
func TestInsertFromWithTriggers(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			execAll(t, b.db, ciaTriggers(b.id, "if_work")...)
			in := func(kind string) interface {
				Exec(context.Context) (int64, error)
			} {
				in := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Ge(3))).
					Set(ifKind.To(kind), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now()))
				if kind == "conflict" {
					in.OnConflict(query.OnConflict("kind", "resource_id").DoNothing())
				}
				return in
			}
			if n, err := in("plain").Exec(ctx); err != nil || n != 4 {
				t.Errorf("without a conflict clause: %d, %v; want 4", n, err)
			}
			for run, want := range []int64{4, 0} {
				if n, err := in("conflict").Exec(ctx); err != nil || n != want {
					t.Errorf("run %d: %d, %v; want %d", run+1, n, err, want)
				}
			}
		})
	}
}

// TestInsertFromReturning: Returning gives the rows that were inserted, with what the
// database put into the columns that aren't named.
func TestInsertFromReturning(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			in := func(max int64) ([]ifWork, error) {
				return query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Le(max))).
					Set(ifKind.To("r"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).
					OnConflict(query.OnConflict("kind", "resource_id").DoNothing()).Returning(ctx)
			}
			first, err := in(2)
			if !hasConflictFilter(b.db) {
				if !errors.Is(err, liteorm.ErrUnsupported) || len(ifWorks(t, b.db)) != 0 {
					t.Errorf("%v, want ErrUnsupported and nothing inserted", err)
				}
				return
			}
			if want := []string{"r:1:1:7", "r:2:1:7"}; err != nil || !slices.Equal(ifShort(first), want) || first[0].ID == 0 {
				t.Errorf("%+v, %v; want %v with keys", first, err, want)
			}
			next, err := in(3)
			if want := []string{"r:3:1:7"}; err != nil || !slices.Equal(ifShort(next), want) {
				t.Errorf("%+v, %v; want %v", next, err, want)
			}
			if none, err := in(3); err != nil || none == nil || len(none) != 0 {
				t.Errorf("%+v, %v; want an empty slice", none, err)
			}
		})
	}
}

// TestInsertFromUpdate: on a conflict the existing row is updated, with what the insert
// proposes, with an expression over both rows, or on a condition, and the count is that of
// the rows inserted and updated.
func TestInsertFromUpdate(t *testing.T) {
	ctx := t.Context()
	key := query.OnConflict("kind", "resource_id")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			execAll(t, b.db, ciaTriggers(b.id, "if_work")...)
			// in writes the networks from to the last, with their scores and seq, and compares
			// the rows of the table by their network, seq and score with want.
			in := func(what string, oc query.OnConflictSpec, from, seq, wantN int64, want ...string) {
				t.Helper()
				n, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Ge(from)).OrderBy(query.Asc(ifID))).
					Set(ifKind.To("u"), ifResource.ToExpr("?", ifID), ifSeq.To(seq), ifScore.ToExpr("? + ?", ifScore, seq), ifDue.To(time.Now())).
					OnConflict(oc).Exec(ctx)
				if err != nil || n != wantN {
					t.Errorf("%s: %d, %v; want %d", what, n, err, wantN)
				}
				for i := range want {
					want[i] = "u:" + want[i]
				}
				if got := ifShort(ifWorks(t, b.db)); !slices.Equal(got, want) {
					t.Errorf("%s: %v, want %v", what, got, want)
				}
			}
			in("into an empty table", key, 5, 1, 2, "5:1:51", "6:1:61")
			in("every column", key, 5, 2, 2, "5:2:52", "6:2:62")
			in("the same values again", key.DoUpdate("seq"), 5, 2, 2, "5:2:52", "6:2:62")
			in("one column, with a new row", key.DoUpdate("score"), 4, 3, 3, "4:3:43", "5:2:53", "6:2:63")
			in("both rows", key.Set(ifSeq.ToExpr("? * 10 + ?", ifSeq, ifSeq.Proposed())), 5, 4, 2, "4:3:43", "5:24:53", "6:24:63")
			in("a value and a column", key.DoUpdate("seq").Set(ifScore.To(-1)), 6, 5, 1, "4:3:43", "5:24:53", "6:5:-1")
			if !hasConflictFilter(b.db) {
				_, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db)).
					Set(ifKind.To("u"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).
					OnConflict(key.DoUpdate("seq").Filter(ifSeq.Lt(5))).Exec(ctx)
				if !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("a condition: %v, want ErrUnsupported", err)
				}
				return
			}
			in("a condition", key.DoUpdate("seq").Filter(ifSeq.Lt(6)), 3, 7, 3, "3:7:37", "4:7:43", "5:24:53", "6:7:-1")
			in("a condition on both rows", key.DoUpdate("seq", "score").Filter(query.RawPredicate("? < ?", ifSeq, ifSeq.Proposed())), 3, 8, 3, "3:8:38", "4:8:48", "5:24:53", "6:8:68")
			in("a condition that no row meets", key.DoUpdate("seq").Filter(ifSeq.Gt(100)), 3, 9, 0, "3:8:38", "4:8:48", "5:24:53", "6:8:68")
			rows, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Ge(2))).
				Set(ifKind.To("u"), ifResource.ToExpr("?", ifID), ifSeq.To(9), ifDue.To(time.Now())).
				OnConflict(key.DoUpdate("seq").Filter(ifSeq.Eq(8))).Returning(ctx)
			if want := []string{"u:2:9:7", "u:3:9:38", "u:4:9:48", "u:6:9:68"}; err != nil || !slices.Equal(ifShort(rows), want) {
				t.Errorf("Returning gives %v, %v; want %v", ifShort(rows), err, want)
			}
		})
	}
}

// TestInsertFromUpdateItself: a table that is its own source can be updated on a conflict.
func TestInsertFromUpdateItself(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			if _, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Le(2))).
				Set(ifKind.To("a"), ifResource.ToExpr("?", ifID), ifSeq.To(1), ifDue.To(time.Now())).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			for run, want := range [][]string{{"a:1:1:7", "a:2:1:7", "a:3:5:7"}, {"a:1:1:7", "a:2:1:7", "a:3:7:7", "a:4:5:7"}} {
				n, err := query.InsertFrom[ifWork](b.db, query.Select[ifWork](b.db).Filter(ifResource.Ge(2))).
					Set(ifKind.ToExpr("?", ifKind), ifResource.ToExpr("? + 1", ifResource), ifSeq.To(5), ifDue.ToExpr("?", ifDue)).
					OnConflict(query.OnConflict("kind", "resource_id").Set(ifSeq.ToExpr("? + 2", ifSeq))).Exec(ctx)
				if got := ifShort(ifWorks(t, b.db)); err != nil || n != int64(run+1) || !slices.Equal(got, want) {
					t.Errorf("run %d: %d, %v, %v; want %v", run+1, n, err, got, want)
				}
			}
		})
	}
}

// TestInsertFromUpdateTwice: two rows of the source with the conflict columns of one row are
// an error on Postgres and SQL Server, which leaves the table as it was, and elsewhere the
// second updates what the first has written.
func TestInsertFromUpdateTwice(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			n, err := query.InsertFrom[ifWork](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Le(2)).OrderBy(query.Asc(ifID))).
				Set(ifKind.To("t"), ifResource.To(1), ifSeq.ToExpr("?", ifScore), ifDue.To(time.Now())).
				OnConflict(query.OnConflict("kind", "resource_id").Set(ifSeq.ToExpr("? + ?", ifSeq, ifSeq.Proposed()))).Exec(ctx)
			got := ifShort(ifWorks(t, b.db))
			if b.id == conformance.BackendPostgres || b.id == conformance.BackendMSSQL {
				if err == nil || len(got) > 0 {
					t.Errorf("%d, %v, %v; want an error and no row", n, err, got)
				}
				return
			}
			if want := []string{"t:1:30:7"}; err != nil || n != 2 || !slices.Equal(got, want) {
				t.Errorf("%d, %v, %v; want 2 and %v", n, err, got, want)
			}
		})
	}
}

// ifKinds has a column of each kind.
type ifKinds struct {
	ID    int64           `orm:"id,pk"`
	Key   string          `orm:"key_name,size:20,unique"`
	Short string          `orm:"short,size:20"`
	Long  string          `orm:"long_text,size:-1"`
	Ptr   *string         `orm:"ptr,size:20"`
	Null  sql.Null[int64] `orm:"null_int"`
	Int   int             `orm:"int_col"`
	Small int16           `orm:"small"`
	Byte  uint8           `orm:"byte_col"`
	Float float64         `orm:"float_col"`
	Real  float32         `orm:"real_col"`
	Bool  bool            `orm:"bool_col"`
	Bools *bool           `orm:"bool_ptr"`
	At    time.Time       `orm:"at"`
	Later *time.Time      `orm:"later"`
	Bytes []byte          `orm:"bytes_col"`
	Blob  []byte          `orm:"blob_col,size:-1"`
	Price string          `orm:"price,type:DECIMAL(18)"`
	Day   *time.Time      `orm:"day_col,type:DATE"`
	Unix  time.Time       `orm:"unix_at,codec:unixtime"`
	Tags  []string        `orm:"tags,codec:json"`
}

func (ifKinds) TableName() string { return "if_kinds" }

// TestInsertFromValues: a value that To binds is stored as an insert of the model stores the
// field, whatever its type, NULL included, and whatever becomes of the SELECT around it.
func TestInsertFromValues(t *testing.T) {
	ctx := t.Context()
	text, yes := "x", true
	at := time.Date(2026, 5, 6, 7, 8, 9, 123456000, time.UTC)
	day := time.Date(2026, 5, 6, 0, 0, 0, 0, time.UTC)
	values := map[string]ifKinds{
		"zero": {Price: "0", At: at, Unix: at},
		"set": {
			Short: "héé", Long: strings.Repeat("long ü", 20000), Ptr: &text, Null: sql.Null[int64]{V: 1 << 60, Valid: true}, Int: -5, Small: -300, Byte: 200,
			Float: 0.1, Real: 0.25, Bool: true, Bools: &yes, At: at, Later: &at, Bytes: []byte{0, 1, 0xff}, Blob: []byte(strings.Repeat("\x00\xfe", 60000)),
			Price: "123456789012345678", Day: &day, Unix: at.Truncate(time.Second), Tags: []string{"a", "b"},
		},
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			dropTables(t, b.db, "if_kinds")
			t.Cleanup(func() { dropTables(t, b.db, "if_kinds") })
			if err := orm.AutoMigrate[ifKinds](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[ifKinds](b.db)
			key := query.Col[string]("key_name")
			for name, v := range values {
				v.Key = name
				if err := repo.Insert(ctx, &v); err != nil {
					t.Fatal(err)
				}
				want, err := repo.Get(ctx, v.ID)
				if err != nil {
					t.Fatal(err)
				}
				var set []query.Assignment
				rv := reflect.ValueOf(v)
				for i := 2; i < rv.NumField(); i++ {
					col, _, _ := strings.Cut(rv.Type().Field(i).Tag.Get("orm"), ",")
					set = append(set, query.Col[any](col).To(rv.Field(i).Interface()))
				}
				one := func() *query.SelectBuilder[ifNetwork] { return query.Select[ifNetwork](b.db).Filter(ifID.Eq(1)) }
				for form, src := range map[string]query.Subquery{"select": one(), "distinct": one().Distinct(), "union": one().Union(one())} {
					for _, conflict := range []bool{false, true} {
						k := fmt.Sprint(name, form, conflict)
						in := query.InsertFrom[ifKinds](b.db, src).Set(key.To(k)).Set(set...)
						if conflict {
							in.OnConflict(query.OnConflict("key_name").DoNothing())
						}
						if n, err := in.Exec(ctx); err != nil || n != 1 {
							t.Errorf("%s: %d, %v; want 1", k, n, err)
							continue
						}
						got, err := repo.Find(ctx, key.Eq(k))
						if err != nil || len(got) != 1 {
							t.Errorf("%s: %d rows, %v", k, len(got), err)
							continue
						}
						got[0].ID, got[0].Key = want.ID, want.Key
						if !reflect.DeepEqual(got[0], want) {
							for i := range rv.NumField() {
								if g, w := reflect.ValueOf(got[0]).Field(i).Interface(), reflect.ValueOf(want).Field(i).Interface(); !reflect.DeepEqual(g, w) {
									t.Errorf("%s: %s is %.60v, want %.60v", k, rv.Type().Field(i).Name, g, w)
								}
							}
						}
					}
				}
			}
		})
	}
}

// ifDoc has a key that an insert writes when it is set, and a unique column among the rows
// that aren't deleted.
type ifDoc struct {
	ID        int64      `orm:"id,pk,omitzero"`
	Slug      string     `orm:"slug,size:20,unique"`
	State     string     `orm:"state,size:20,notnull,omitzero,default:draft"`
	CreatedAt *time.Time `orm:"created_at,autocreatetime"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (ifDoc) TableName() string { return "if_docs" }

// TestInsertFromNextNumber: an auto-increment column takes a 0 as the next number on MySQL and
// MariaDB and stores it elsewhere, and a NULL from an expression as the next number on SQLite
// too, where the others refuse it.
func TestInsertFromNextNumber(t *testing.T) {
	ctx := t.Context()
	id := query.Col[int64]("id")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ifSetUp(t, b)
			dropTables(t, b.db, "if_docs")
			t.Cleanup(func() { dropTables(t, b.db, "if_docs") })
			if err := orm.AutoMigrate[ifDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			mysql := b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB
			insert := func(slug string, a query.Assignment) (int64, error) {
				t.Helper()
				if n, err := query.InsertFrom[ifDoc](b.db, query.Select[ifNetwork](b.db).Filter(ifID.Eq(1))).
					Set(a, query.Col[string]("slug").To(slug)).Exec(ctx); err != nil || n != 1 {
					return n, err
				}
				d, err := query.NewRepo[ifDoc](b.db).Find(ctx, query.Col[string]("slug").Eq(slug))
				if err != nil || len(d) != 1 {
					return 0, fmt.Errorf("%d rows, %w", len(d), err)
				}
				return d[0].ID, nil
			}
			for slug, a := range map[string]query.Assignment{"zero": id.To(0), "zero expression": id.ToExpr("? - ?", ifID, ifID)} {
				got, err := insert(slug, a)
				if err != nil || (got == 0) == mysql {
					t.Errorf("%s: id %d, %v", slug, got, err)
				}
				if _, err := query.Delete[ifDoc](b.db).Filter(id.Eq(0)).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got, err := insert("null", id.ToExpr("? + NULL", ifID))
			if mysql || b.id == conformance.BackendSQLite {
				if err != nil || got == 0 {
					t.Errorf("a NULL: id %d, %v; want the next number", got, err)
				}
			} else if !errors.Is(err, liteorm.ErrNotNull) {
				t.Errorf("a NULL: id %d, %v; want ErrNotNull", got, err)
			}
		})
	}
}

// TestInsertFromTags: a key that an insert writes can be copied, a column that isn't named
// has the default of its table, a zero value that is named is stored, and only live rows of a
// soft-delete model conflict.
func TestInsertFromTags(t *testing.T) {
	ctx := t.Context()
	slug, state, deleted := query.Col[string]("slug"), query.Col[string]("state"), query.Col[*time.Time]("deleted_at")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			networks := ifSetUp(t, b)
			dropTables(t, b.db, "if_docs")
			t.Cleanup(func() { dropTables(t, b.db, "if_docs") })
			if err := orm.AutoMigrate[ifDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			docs := orm.NewRepo[ifDoc](b.db)
			oc := query.OnConflict("slug").DoNothing()
			src := query.Select[ifNetwork](b.db).Filter(ifID.Le(2))
			for run, want := range []int64{2, 0} {
				n, err := query.InsertFrom[ifDoc](b.db, src).
					Set(ifID.ToExpr("? + 100", ifID), slug.ToExpr("?", ifName)).OnConflict(oc).Exec(ctx)
				if err != nil || n != want {
					t.Fatalf("run %d: %d, %v; want %d", run+1, n, err, want)
				}
			}
			doc, err := docs.Get(ctx, networks[0].ID+100)
			if err != nil || doc.Slug != "n1" || doc.State != "draft" || doc.CreatedAt != nil {
				t.Errorf("the copy of n1 is %+v, %v; want its key, the default state and no time", doc, err)
			}
			if _, err := query.InsertFrom[ifDoc](b.db, src.Limit(1)).
				Set(ifID.To(500), slug.To("named"), state.To("")).Exec(ctx); err != nil {
				t.Fatal(err)
			}
			if doc, err := docs.Get(ctx, 500); err != nil || doc.State != "" {
				t.Errorf("a zero value that is named: %+v, %v", doc, err)
			}
			if !b.db.Dialect().Features().Has(dialect.FeatPartialIndex) && !b.db.Dialect().Features().Has(dialect.FeatFunctionalIndex) {
				return // the index covers the deleted rows too
			}
			if err := docs.Delete(ctx, &doc); err != nil {
				t.Fatal(err)
			}
			all := func() *query.SelectBuilder[ifDoc] { return query.Select[ifDoc](b.db) }
			if n, err := query.InsertFrom[ifDoc](b.db, all().Filter(deleted.IsNotNull())).
				Set(slug.ToExpr("?", slug)).OnConflict(oc).Exec(ctx); err != nil || n != 1 {
				t.Errorf("a new row beside a deleted one: %d, %v; want 1", n, err)
			}
			// Rows that are deleted from the start conflict with none.
			if n, err := query.InsertFrom[ifDoc](b.db, query.Select[ifNetwork](b.db)).
				Set(slug.To("n1"), deleted.To(new(time.Now()))).OnConflict(oc).Exec(ctx); err != nil || n != 6 {
				t.Errorf("deleted rows: %d, %v; want 6", n, err)
			}
		})
	}
}
