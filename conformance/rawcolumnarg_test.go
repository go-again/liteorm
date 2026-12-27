package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rcTask struct {
	ID       int64      `orm:"id,pk,noauto"`
	ParentID int64      `orm:"parent_id"`
	Name     string     `orm:"order,size:50"` // a word that has to be quoted
	N        int64      `orm:"n"`
	Deleted  *time.Time `orm:"deleted_at,softdelete"`
}

func (rcTask) TableName() string { return "rc_tasks" }

type rcNote struct {
	ID     int64 `orm:"id,pk,noauto"`
	TaskID int64 `orm:"task_id"`
	N      int64 `orm:"n"`
}

func (rcNote) TableName() string { return "rc_notes" }

// TestRawConditionColumnArgs: a column among the arguments of a raw condition names the
// column in every statement that takes one, beside joined tables of the same columns too.
func TestRawConditionColumnArgs(t *testing.T) {
	ctx := t.Context()
	id, parent, name, n := query.Col[int64]("id"), query.Col[int64]("parent_id"), query.Col[string]("order"), query.Col[int64]("n")
	taskID := query.Col[int64]("task_id")
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "rc_tasks", "rc_notes")
			t.Cleanup(func() { dropTables(t, db, "rc_tasks", "rc_notes") })
			if err := orm.AutoMigrateAll(ctx, db, []any{rcTask{}, rcNote{}}); err != nil {
				t.Fatal(err)
			}
			tasks := orm.NewRepo[rcTask](db)
			for i := range int64(4) {
				if err := tasks.Create(ctx, &rcTask{ID: i + 1, ParentID: i, Name: fmt.Sprint("t", i+1), N: 10 * (i + 1)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := query.NewRepo[rcNote](db).InsertMany(ctx, []rcNote{{1, 2, 5}, {2, 2, 25}, {3, 4, 50}}); err != nil {
				t.Fatal(err)
			}
			check := func(what string, sel *query.SelectBuilder[rcTask], want ...int64) {
				t.Helper()
				got, err := query.Pluck(ctx, sel.OrderBy(query.Asc(id.Of("rc_tasks"))), id.Of("rc_tasks"))
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("%s: %v, %v; want %v", what, got, err, want)
				}
			}
			sel := func() *query.SelectBuilder[rcTask] { return query.Select[rcTask](db) }
			check("where", sel().Where("? = ?", name, "t2"), 2)
			check("a list", sel().Where("? IN ? AND ? > ?", name, []string{"t2", "t3"}, n, 20), 3)
			check("and, or, not", sel().Filter(query.Not(query.Or(query.RawPredicate("? < ?", n, 20), id.Eq(3)))), 2, 4)
			join := func() *query.SelectBuilder[rcTask] {
				return sel().InnerJoin("rc_notes", "rc_notes.task_id = rc_tasks.id")
			}
			check("a join", join().Where("? > ?", n, n.Of("rc_notes")), 2)
			check("a join, and a predicate", join().Filter(query.RawPredicate("? < ?", n, n.Of("rc_notes"))), 2, 4)
			check("an alias of the table itself", sel().Join("JOIN rc_tasks p ON p.id = rc_tasks.parent_id").Where("? + 10 = ? AND ? = ?", n.Of("p"), n, parent, 3), 4)
			noteTask := taskID.Of("rc_notes").Unvalidated()
			check("the condition of a join", sel().InnerJoin("rc_notes", "? = ? AND ? > ?", noteTask, id, n.Of("rc_notes"), 30), 4)
			check("a raw join", sel().Join("JOIN rc_tasks p ON ? = ? AND ? > ?", id.Of("p"), parent, n, 30), 4)
			check("a joined subquery", sel().JoinSubquery(query.InnerJoin, "s", query.Select[rcNote](db).Where("? > ?", n, 5),
				"? = ? AND ? < ?", taskID.Of("s").Unvalidated(), id, n, 30), 2)
			groups, err := query.PluckRaw[rcTask, int64](ctx, sel().InnerJoin("rc_notes", "? = ?", noteTask, id).
				GroupBy(id.Of("rc_tasks").Expr()).Having("SUM(?) > ? AND MAX(?) < ?", n.Of("rc_notes"), 20, n, 40), "rc_tasks.id")
			if err != nil || !slices.Equal(groups, []int64{2}) {
				t.Errorf("having: %v, %v; want [2]", groups, err)
			}
			if db.Dialect().Features().Has(dialect.FeatLateral) {
				check("a lateral join", sel().JoinLateral(query.InnerJoin, "s", query.Select[rcNote](db).Where("? = ?", taskID, id.Of("rc_tasks").Unvalidated()),
					"? > ?", n.Of("s"), 30), 4)
			}
			check("a subquery", sel().Filter(query.Exists(query.Select[rcNote](db).Project("1").
				Where("? = ? AND ? > ?", taskID, id.Of("rc_tasks").Unvalidated(), n, 30))), 4)

			got, err := tasks.Where("? = ?", name, "t2").Filter(query.RawPredicate("? = ?", n, 20)).Find(ctx)
			if err != nil || len(got) != 1 || got[0].ID != 2 {
				t.Errorf("a view: %+v, %v", got, err)
			}
			v := rcTask{ID: 2, ParentID: 1, Name: "t2", N: 21}
			if err := tasks.Where("? = ?", n, 1).Update(ctx, &v); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("an update outside a view: %v; want ErrNoRows", err)
			}
			if err := tasks.Where("? = ?", n, 20).Update(ctx, &v); err != nil {
				t.Errorf("an update in a view: %v", err)
			}
			if c, err := query.Update[rcTask](db).Set(n.Inc(1)).Where("? = ?", name, "t2").Filter(query.RawPredicate("? = ?", n, 21)).Exec(ctx); err != nil || c != 1 {
				t.Errorf("an update: %d rows, %v", c, err)
			}
			if c, err := tasks.Where("? > ?", n, 35).DeleteMatching(ctx); err != nil || c != 1 {
				t.Errorf("a soft delete: %d rows, %v", c, err)
			}
			if c, err := query.Delete[rcTask](db).Where("? = ?", name, "t4").Exec(ctx); err != nil || c != 1 {
				t.Errorf("a delete: %d rows, %v", c, err)
			}
			if b.id != conformance.BackendMySQL && b.id != conformance.BackendMariaDB {
				c, err := query.Update[rcTask](db).Set(n.To(0)).From("rc_notes").Where("? = ? AND ? = ?", id, taskID.Of("rc_notes").Unvalidated(), n.Of("rc_notes"), 5).Exec(ctx)
				if err != nil || c != 1 {
					t.Errorf("an update from another table: %d rows, %v", c, err)
				}
			}
			check("what is left", sel(), 1, 2, 3)
		})
	}
}

// ufClock is a key whose time the database sets by its own clock.
type ufClock struct {
	Key     string    `orm:"key,pk,size:50"`
	Hash    string    `orm:"request_hash,size:50"`
	Created time.Time `orm:"created_at,omitzero,default:(CURRENT_TIMESTAMP)"`
}

func (ufClock) TableName() string { return "uf_clock" }

// TestUpsertFilterServerClock: a claim can go by the clock of the database alone, which
// sets the time of the row that is inserted or updated, and is what the condition compares
// that of the existing one with.
func TestUpsertFilterServerClock(t *testing.T) {
	ctx := t.Context()
	at := query.Col[time.Time]("created_at")
	older := map[conformance.BackendID]query.Predicate{
		conformance.BackendSQLite:   query.RawPredicate("? < datetime('now', ?)", at, "-1 day"),
		conformance.BackendPostgres: query.RawPredicate("? < now() - ?::interval", at, 24*time.Hour),
		conformance.BackendMSSQL:    query.RawPredicate("? < DATEADD(hour, ?, CURRENT_TIMESTAMP)", at, -24),
	}
	for _, b := range liveBackends(t) {
		if !hasConflictFilter(b.db) {
			continue
		}
		keys := orm.NewRepo[ufClock](b.db)
		claims := func(t *testing.T, upsert func(context.Context, *ufClock, query.OnConflictSpec) error) {
			dropTables(t, b.db, "uf_clock")
			t.Cleanup(func() { dropTables(t, b.db, "uf_clock") })
			if err := orm.AutoMigrate[ufClock](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			claim := func(hash string) error {
				k := ufClock{Key: "k", Hash: hash}
				err := upsert(ctx, &k, query.OnConflict("key").DoUpdate("request_hash", "created_at").Filter(older[b.id]))
				if (err == nil) == k.Created.IsZero() {
					t.Errorf("%s: %v, and the struct has the time %s", hash, err, k.Created)
				}
				return err
			}
			check := func(hash string) {
				t.Helper()
				got, err := keys.Get(ctx, "k")
				if age := time.Since(got.Created); err != nil || got.Hash != hash || age.Abs() > 10*time.Minute {
					t.Errorf("the row is %+v, %v; want %s, of now", got, err, hash)
				}
			}
			for _, c := range []struct {
				hash, holds string
				is          error
			}{{"inserted", "inserted", nil}, {"too early", "inserted", liteorm.ErrNoRows}} {
				if err := claim(c.hash); !errors.Is(err, c.is) {
					t.Errorf("%s: %v; want %v", c.hash, err, c.is)
				}
				check(c.holds)
			}
			if n, err := query.Update[ufClock](b.db).Set(at.To(time.Now().Add(-25 * time.Hour))).Where("1 = 1").Exec(ctx); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			if err := claim("updated"); err != nil {
				t.Errorf("an old row: %v", err)
			}
			check("updated")
			if err := claim("again"); !errors.Is(err, liteorm.ErrNoRows) {
				t.Errorf("after the update: %v; want ErrNoRows", err)
			}
		}
		t.Run(string(b.id)+"/orm", func(t *testing.T) { claims(t, keys.Upsert) })
		t.Run(string(b.id)+"/query", func(t *testing.T) { claims(t, query.NewRepo[ufClock](b.db).Upsert) })
	}
}
