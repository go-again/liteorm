package conformance_test

import (
	"context"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type obsUnique struct {
	ID   int64
	Name string `orm:",unique,size:50"`
}

func (obsUnique) TableName() string { return "obs_uniques" }

// lastEvent keeps the last statement's event.
type lastEvent struct{ ev liteorm.QueryEvent }

func (o *lastEvent) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}
func (o *lastEvent) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) { o.ev = *ev }

// TestObserverSeesQueryFailureAllBackends: a statement read back as a query (an
// insert that returns its key) and a SELECT that fails as it runs give the
// observer their error, whether the driver reports it from the query or with the
// first row. The connection is given back (the pool has only one).
func TestObserverSeesQueryFailureAllBackends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	o := &lastEvent{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			dropTables(t, b.db, "obs_uniques")
			t.Cleanup(func() { dropTables(t, b.db, "obs_uniques") })
			if err := orm.AutoMigrate[obsUnique](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[obsUnique](b.db)
			if err := repo.Insert(ctx, &obsUnique{Name: "a"}); err != nil {
				t.Fatal(err)
			}
			err := repo.Insert(ctx, &obsUnique{Name: "a"})
			if err == nil {
				t.Fatal("a second row with the same name was stored")
			}
			if o.ev.Err == nil {
				t.Errorf("the observer got no error for the insert that failed with %v", err)
			}

			// A row that cannot be computed: the statement prepares, then fails.
			fails := map[conformance.BackendID]string{
				conformance.BackendSQLite:   "SELECT abs(-9223372036854775808 + id - id) FROM obs_uniques",
				conformance.BackendPostgres: "SELECT 1 / (id - id) FROM obs_uniques",
				conformance.BackendMSSQL:    "SELECT 1 / (id - id) FROM obs_uniques",
			}[b.id]
			if fails == "" {
				return
			}
			var n int64
			err = b.db.QueryRowContext(ctx, fails).Scan(&n)
			if err == nil {
				t.Fatalf("%s gave %d", fails, n)
			}
			if o.ev.Err == nil {
				t.Errorf("the observer got no error for the SELECT that failed with %v", err)
			}
		})
	}
}

// TestObservedQueryRowsAllBackends: watching a query changes nothing about its
// rows: the columns are known without a row, and every row is read once.
func TestObservedQueryRowsAllBackends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, b := range singleConnBackends(t, liteorm.WithObserver(&lastEvent{})) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { closeWithin(t, b.db) })
			setupQPItems(t, b)
			for where, want := range map[string]int{"id > 0": 5, "id = 1": 1, "id < 0": 0} {
				rows, err := b.db.QueryContext(ctx, "SELECT id, name FROM qp_items WHERE "+where+" ORDER BY id")
				if err != nil {
					t.Fatal(err)
				}
				if cols, err := rows.Columns(); err != nil || len(cols) != 2 {
					t.Errorf("%s: columns = %v, %v; want two", where, cols, err)
				}
				var ids []int64
				for rows.Next() {
					var id int64
					var name string
					if err := rows.Scan(&id, &name); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, id)
				}
				if err := rows.Err(); err != nil || len(ids) != want {
					t.Errorf("%s: read %v, %v; want %d rows", where, ids, err, want)
				}
				if rows.Next() {
					t.Errorf("%s: Next is true after the last row", where)
				}
				if err := rows.Close(); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
