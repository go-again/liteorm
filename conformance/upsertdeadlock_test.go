package conformance_test

import (
	"context"
	"testing"
	"time"

	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type udlRow struct {
	ID        int64
	Name      string    `orm:"name,size:20,unique,notnull"`
	Hits      int64     `orm:"hits"`
	UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
	hooks     int
}

func (udlRow) TableName() string { return "udl_rows" }

func (r *udlRow) BeforeCreate(context.Context, *orm.Event[udlRow]) error { r.hooks++; return nil }
func (r *udlRow) AfterCreate(context.Context, *orm.Event[udlRow]) error  { r.hooks++; return nil }

type udlTotal struct {
	ID int64 `orm:"id,pk,noauto"`
	N  int64
}

func (udlTotal) TableName() string { return "udl_totals" }

// udlTrigger is the DDL of a trigger that counts each update of udl_rows in udl_totals.
func udlTrigger(id conformance.BackendID) []string {
	const count = "UPDATE udl_totals SET n = n + 1 WHERE id = 1"
	switch id {
	case conformance.BackendPostgres:
		return []string{"CREATE OR REPLACE FUNCTION udl_count() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN " + count + "; RETURN NULL; END $$",
			"CREATE TRIGGER udl_rows_au AFTER UPDATE ON udl_rows FOR EACH ROW EXECUTE FUNCTION udl_count()"}
	case conformance.BackendMSSQL:
		return []string{"CREATE TRIGGER udl_rows_au ON udl_rows AFTER UPDATE AS IF EXISTS (SELECT 1 FROM deleted) " + count}
	}
	return []string{"CREATE TRIGGER udl_rows_au AFTER UPDATE ON udl_rows FOR EACH ROW " + count}
}

// TestUpsertAfterDeadlock: an Upsert that the database gives up for a deadlock runs again and
// does its work once. A trigger makes the statement take a second lock, on a row that another
// transaction holds, which then waits for the row of the upsert.
func TestUpsertAfterDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	hits := query.Col[int64]("hits")
	oc := query.OnConflict("name").DoUpdate("updated_at").Set(hits.ToExpr("? + ?", hits, hits.Proposed()))
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite { // one writer at a time
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			drop := func() { dropTables(t, db, "udl_rows", "udl_totals") }
			drop()
			t.Cleanup(drop)
			if b.id == conformance.BackendPostgres {
				t.Cleanup(func() { execAll(t, db, "DROP FUNCTION IF EXISTS udl_count CASCADE") })
			}
			if err := orm.AutoMigrateAll(ctx, db, []any{udlRow{}, udlTotal{}}); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, udlTrigger(b.id)...)
			totals := orm.NewRepo[udlTotal](db)
			for i := range 30 {
				if err := totals.Create(ctx, &udlTotal{ID: int64(i + 1)}); err != nil {
					t.Fatal(err)
				}
			}
			row := &udlRow{Name: "a", Hits: 1}
			if err := orm.NewRepo[udlRow](db).Create(ctx, row); err != nil {
				t.Fatal(err)
			}
			for i, upsert := range []func(*udlRow) error{
				func(v *udlRow) error { return orm.NewRepo[udlRow](db).Upsert(ctx, v, oc) },
				func(v *udlRow) error { return query.NewRepo[udlRow](db).Upsert(ctx, v, oc) },
			} {
				other, err := db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				// The other transaction has changed more, or has the higher priority, or
				// begins to wait later, so that the database ends the upsert.
				if b.id == conformance.BackendMSSQL {
					if _, err := other.ExecContext(ctx, "SET DEADLOCK_PRIORITY HIGH"); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := other.ExecContext(ctx, "UPDATE udl_totals SET n = n + 100"); err != nil {
					t.Fatal(err)
				}
				v, done := &udlRow{Name: "a", Hits: 5, UpdatedAt: time.Now().UTC().Truncate(time.Second)}, make(chan error, 1)
				go func() { done <- upsert(v) }()
				time.Sleep(400 * time.Millisecond) // until it waits
				if _, err := other.ExecContext(ctx, "UPDATE udl_rows SET hits = hits + 1000 WHERE name = 'a'"); err != nil {
					t.Errorf("the other transaction: %v", err)
				}
				if err := other.Commit(ctx); err != nil {
					t.Error(err)
				}
				if err := <-done; err != nil {
					t.Fatalf("upsert %d: %v", i, err)
				}
				if v.ID != row.ID || i == 0 && v.hooks != 2 {
					t.Errorf("upsert %d: key %d after %d hooks, want %d and 2", i, v.ID, v.hooks, row.ID)
				}
				got, err := orm.NewRepo[udlRow](db).Get(ctx, row.ID)
				total, terr := totals.Get(ctx, 1)
				if want := int64(1 + 1005*(i+1)); err != nil || terr != nil || got.Hits != want || total.N != int64(102*(i+1)) || got.UpdatedAt.IsZero() {
					t.Errorf("upsert %d: stored %+v, %+v, %v, %v; want %d hits and %d", i, got, total, err, terr, want, 102*(i+1))
				}
			}
		})
	}
}
