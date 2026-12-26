package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type ciaConsent struct {
	UserID   string    `orm:"user_id,pk"`
	ClientID string    `orm:"client_id,pk"`
	Scope    string    `orm:"scope"`
	Created  time.Time `orm:"created,autocreatetime"`

	before, after int
}

func (ciaConsent) TableName() string { return "cia_consent" }

func (c *ciaConsent) BeforeCreate(context.Context, *orm.Event[ciaConsent]) error {
	c.before++
	return nil
}

func (c *ciaConsent) AfterCreate(context.Context, *orm.Event[ciaConsent]) error {
	c.after++
	return nil
}

// ciaDoc has a key the database assigns and two unique columns.
type ciaDoc struct {
	ID        int64      `orm:"id,pk"`
	Slug      string     `orm:"slug,unique,size:50"`
	Code      string     `orm:"code,unique,size:50"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (ciaDoc) TableName() string { return "cia_doc" }

// ciaNote has a key of its own that a row may set or leave to the database, and a column
// whose default the database computes.
type ciaNote struct {
	ID   int64  `orm:"id,pk,autoincrement,omitzero"`
	Name string `orm:"name,unique,size:50"`
	N    int64  `orm:"n,omitzero,default:(1+1)"`
}

func (ciaNote) TableName() string { return "cia_note" }

// ciaLog is what the triggers of the other tables write.
type ciaLog struct {
	ID   int64  `orm:"id,pk"`
	What string `orm:"what,size:20"`
}

func (ciaLog) TableName() string { return "cia_log" }

// addScope adds scope to what the user granted the client, and reports whether there was
// a grant before.
func addScope(ctx context.Context, db *liteorm.DB, user, client, scope string) (existed bool, err error) {
	err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		repo := orm.NewRepo[ciaConsent](tx)
		created, err := repo.CreateIfAbsent(ctx, &ciaConsent{UserID: user, ClientID: client}, "user_id", "client_id")
		if err != nil {
			return err
		}
		row, err := query.Select[ciaConsent](tx).Where("user_id = ? AND client_id = ?", user, client).ForUpdate().First(ctx)
		if err != nil {
			return err
		}
		existed = !created
		row.Scope += scope
		return repo.Update(ctx, &row)
	})
	return existed, err
}

// ifAbsent is an insert of a row that may be there, by one of the front-ends.
type ifAbsent[T any] func(sess liteorm.Session, v *T, conflictColumns ...string) (bool, error)

func ifAbsentForms[T any](ctx context.Context) map[string]ifAbsent[T] {
	return map[string]ifAbsent[T]{
		"orm": func(sess liteorm.Session, v *T, cols ...string) (bool, error) {
			return orm.NewRepo[T](sess).CreateIfAbsent(ctx, v, cols...)
		},
		"query": func(sess liteorm.Session, v *T, cols ...string) (bool, error) {
			return query.NewRepo[T](sess).InsertIfAbsent(ctx, v, cols...)
		},
	}
}

func onDuplicateKey(db *liteorm.DB) bool {
	return db.Dialect().Features().Has(dialect.FeatOnDuplicateKey)
}

func TestCreateIfAbsent(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "cia_consent", "cia_doc", "cia_note")
			if err := orm.AutoMigrateAll(ctx, db, []any{ciaConsent{}, ciaDoc{}, ciaNote{}}); err != nil {
				t.Fatal(err)
			}

			// Hooks and stamps before the insert always run, After hooks for a stored row.
			c := ciaConsent{UserID: "u", ClientID: "d", Scope: "x"}
			consents := orm.NewRepo[ciaConsent](db)
			for i, want := range []bool{true, false} {
				created, err := consents.CreateIfAbsent(ctx, &c, "user_id", "client_id")
				if err != nil || created != want || c.before != i+1 || c.after != 1 || c.Created.IsZero() {
					t.Errorf("call %d: created %t, hooks ran %d and %d times, %v", i, created, c.before, c.after, err)
				}
			}
			if created, err := consents.CreateIfAbsent(ctx, &ciaConsent{UserID: "u", ClientID: "d", Scope: "y"}, "client_id", "user_id"); err != nil || created {
				t.Errorf("another value: created %t, %v", created, err)
			}
			if got, err := consents.Get(ctx, "u", "d"); err != nil || got.Scope != "x" {
				t.Errorf("the stored row changed: %+v, %v", got, err)
			}
			if _, err := consents.CreateIfAbsent(ctx, nil, "user_id"); err == nil {
				t.Error("a nil model: want an error")
			}

			for form, insert := range ifAbsentForms[ciaDoc](ctx) {
				check := func(s liteorm.Session, v ciaDoc, want bool, cols ...string) int64 {
					t.Helper()
					v.ID = 77 // not a key of the table: a skipped row keeps it
					got, err := insert(s, &v, cols...)
					if err != nil || got != want || want == (v.ID == 77) {
						t.Errorf("%s: %t, %v, id %d; want %t", form, got, err, v.ID, want)
					}
					return v.ID
				}
				id := check(db, ciaDoc{Slug: form, Code: form}, true, "slug")
				check(db, ciaDoc{Slug: form, Code: form + "2"}, false, "slug")
				if got, err := orm.NewRepo[ciaDoc](db).Where("slug = ?", form).First(ctx); err != nil || got.ID != id || got.Code != form {
					t.Errorf("%+v, %v; want id %d", got, err, id)
				}
				// A conflict leaves a transaction usable, and says nothing of the next insert.
				err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					check(tx, ciaDoc{Slug: form, Code: form}, false, "slug")
					check(tx, ciaDoc{Slug: form + "tx", Code: form + "tx"}, true, "slug")
					check(tx, ciaDoc{Slug: form, Code: form}, false, "slug")
					created, err := query.NewRepo[ciaConsent](tx).InsertIfAbsent(ctx, &ciaConsent{UserID: form, ClientID: "c", Created: time.Now()}, "user_id", "client_id")
					if err != nil || !created {
						t.Errorf("%s: after a conflict: created %t, %v", form, created, err)
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}

				// Another unique column than the one named.
				got, err := insert(db, &ciaDoc{Slug: "new" + form, Code: form}, "slug")
				if onDuplicateKey(db) {
					if got || err != nil {
						t.Errorf("%s: other column: %t, %v; want false", form, got, err)
					}
				} else if got || !errors.Is(err, liteorm.ErrUnique) {
					t.Errorf("%s: other column: %t, %v; want ErrUnique", form, got, err)
				}

				// No column: any unique constraint, or an error.
				if db.Dialect().Features().Has(dialect.FeatMerge) {
					if got, err := insert(db, &ciaDoc{Slug: form + "z", Code: form + "z"}); got || err == nil {
						t.Errorf("%s: no column: %t, %v; want an error", form, got, err)
					}
				} else {
					check(db, ciaDoc{Slug: form + "z", Code: form}, false)
					check(db, ciaDoc{Slug: form + "z", Code: form + "z"}, true)
				}
			}

			// A soft-deleted row is there, unless the unique index leaves it out.
			docs := orm.NewRepo[ciaDoc](db)
			d := ciaDoc{Slug: "sd", Code: "sd"}
			if err := docs.Create(ctx, &d); err != nil {
				t.Fatal(err)
			}
			if err := docs.Delete(ctx, &d); err != nil {
				t.Fatal(err)
			}
			created, err := docs.CreateIfAbsent(ctx, &ciaDoc{Slug: "sd", Code: "sd"}, "slug")
			if err != nil || created != indexesLiveRows(db) {
				t.Errorf("over a soft-deleted row: created %t, %v", created, err)
			}

			// A key the caller sets, any number, and a default the database computes.
			notes := orm.NewRepo[ciaNote](db)
			for _, key := range []int64{-1, -2, 41, 0} {
				n := ciaNote{ID: key, Name: fmt.Sprint("n", key)}
				if created, err := notes.CreateIfAbsent(ctx, &n, "name"); err != nil || !created || n.N != 2 || key != 0 && n.ID != key || n.ID == 0 {
					t.Errorf("key %d: created %t, %+v, %v", key, created, n, err)
				}
				n = ciaNote{ID: key, Name: fmt.Sprint("n", key)}
				if created, err := notes.CreateIfAbsent(ctx, &n, "name"); err != nil || created || n.ID != key || n.N != 0 {
					t.Errorf("key %d again: created %t, %+v, %v", key, created, n, err)
				}
			}
		})
	}
}

// TestCreateIfAbsentConcurrent: of callers that insert one row at a time, exactly one is
// told that it did, whether each has a transaction of its own or not.
func TestCreateIfAbsentConcurrent(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "cia.db"), liteorm.WithOptionalRowLocks(true)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cia_consent", "cia_doc")
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ciaConsent{}, ciaDoc{}}); err != nil {
				t.Fatal(err)
			}
			const callers, rounds = 12, 20
			atOnce := func(what string, insert func(caller int) (bool, error)) {
				t.Helper()
				var first atomic.Int32
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i := range callers {
					wg.Go(func() {
						<-start
						created, err := insert(i)
						if err != nil {
							t.Errorf("%s: %v", what, err)
						}
						if created {
							first.Add(1)
						}
					})
				}
				close(start)
				wg.Wait()
				if n := first.Load(); n != 1 {
					t.Errorf("%s: %d callers were told that they stored the row", what, n)
				}
			}
			for round := range rounds {
				name := fmt.Sprint("r", round)
				atOnce("a row without a generated key", func(int) (bool, error) {
					return orm.NewRepo[ciaConsent](b.db).CreateIfAbsent(ctx, &ciaConsent{UserID: name, ClientID: "c"}, "user_id", "client_id")
				})
				atOnce("a row with one", func(i int) (bool, error) {
					return orm.NewRepo[ciaDoc](b.db).CreateIfAbsent(ctx, &ciaDoc{Slug: name, Code: fmt.Sprint(name, " ", i)}, "slug")
				})
				atOnce("InsertIfAbsent", func(i int) (bool, error) {
					for { // it leaves a deadlock to the caller
						ok, err := query.NewRepo[ciaDoc](b.db).InsertIfAbsent(ctx, &ciaDoc{Slug: "q" + name, Code: fmt.Sprint("q", name, " ", i)}, "slug")
						if !errors.Is(err, liteorm.ErrDeadlock) {
							return ok, err
						}
					}
				})
			}
			for round := range 3 {
				user := fmt.Sprint("t", round)
				atOnce("in a transaction", func(i int) (bool, error) {
					existed, err := addScope(ctx, b.db, user, "c", string(rune('a'+i)))
					return !existed, err
				})
				if row, err := orm.NewRepo[ciaConsent](b.db).Get(ctx, user, "c"); err != nil || len(row.Scope) != callers {
					t.Errorf("scope %q, %v; want %d letters", row.Scope, err, callers)
				}
			}
		})
	}
}

// TestCreateIfAbsentOtherRows: callers that insert different rows at the same time all
// store theirs, also where the server locks the whole of a small table for each.
func TestCreateIfAbsentOtherRows(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "cia.db")) {
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, b.db, "cia_doc") })
			for range 8 {
				dropTables(t, b.db, "cia_doc")
				if err := orm.AutoMigrate[ciaDoc](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				for i := range 12 {
					wg.Go(func() {
						if created, err := orm.NewRepo[ciaDoc](b.db).CreateIfAbsent(ctx, &ciaDoc{Slug: fmt.Sprint(i), Code: fmt.Sprint(i)}, "slug"); err != nil || !created {
							t.Errorf("row %d: created %t, %v", i, created, err)
						}
					})
				}
				wg.Wait()
			}
		})
	}
}

// TestCreateIfAbsentWaits: a caller that meets a row another transaction has not committed
// waits for it, and stores its own row when that transaction is rolled back.
func TestCreateIfAbsentWaits(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // one writer at a time
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cia_consent")
			if err := orm.AutoMigrate[ciaConsent](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			insert := func(sess liteorm.Session, user string) (bool, error) {
				return orm.NewRepo[ciaConsent](sess).CreateIfAbsent(ctx, &ciaConsent{UserID: user, ClientID: "c"}, "user_id", "client_id")
			}
			for _, commit := range []bool{true, false} {
				user := fmt.Sprint("commit ", commit)
				tx, err := b.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if created, err := insert(tx, user); err != nil || !created {
					t.Fatalf("first: %t, %v", created, err)
				}
				type answer struct {
					created bool
					err     error
				}
				second := make(chan answer, 1)
				go func() {
					created, err := insert(b.db, user)
					second <- answer{created, err}
				}()
				select {
				case a := <-second:
					t.Errorf("the second caller didn't wait: %+v", a)
				case <-time.After(300 * time.Millisecond):
				}
				end := tx.Rollback
				if commit {
					end = tx.Commit
				}
				if err := end(ctx); err != nil {
					t.Fatal(err)
				}
				if a := <-second; a.err != nil || a.created == commit {
					t.Errorf("committed %t: the second caller got %+v", commit, a)
				}
			}
		})
	}
}

// ciaTriggers are triggers that write a row of a table with a counting key for each
// statement on table, or each row where the database has no other: a stored row, a skipped
// one, and one that the dialect's form of skipping updates.
func ciaTriggers(id conformance.BackendID, table string) []string {
	switch id {
	case conformance.BackendSQLite:
		return []string{
			"CREATE TRIGGER " + table + "_bi BEFORE INSERT ON " + table + " BEGIN INSERT INTO cia_log (what) VALUES ('before'); END",
			"CREATE TRIGGER " + table + "_ai AFTER INSERT ON " + table + " BEGIN INSERT INTO cia_log (what) VALUES ('after'), ('after'); END",
		}
	case conformance.BackendPostgres:
		return []string{
			"CREATE OR REPLACE FUNCTION " + table + "_log() RETURNS trigger AS $$ BEGIN INSERT INTO cia_log (what) VALUES ('x'), ('y'); RETURN NEW; END $$ LANGUAGE plpgsql",
			"CREATE TRIGGER " + table + "_bi BEFORE INSERT ON " + table + " FOR EACH ROW EXECUTE FUNCTION " + table + "_log()",
			"CREATE TRIGGER " + table + "_ai AFTER INSERT ON " + table + " FOR EACH STATEMENT EXECUTE FUNCTION " + table + "_log()",
		}
	case conformance.BackendMSSQL:
		return []string{"CREATE TRIGGER " + table + "_ai ON " + table + " AFTER INSERT, UPDATE AS INSERT INTO cia_log (what) VALUES ('x'), ('y')"}
	}
	var ddl []string
	for _, on := range []string{"BEFORE INSERT", "AFTER INSERT", "BEFORE UPDATE", "AFTER UPDATE"} {
		ddl = append(ddl, fmt.Sprintf("CREATE TRIGGER %s_%c%c %s ON %s FOR EACH ROW INSERT INTO cia_log (what) VALUES ('%s')", table, on[0], on[len(on)-6], on, table, on))
	}
	return ddl
}

// TestCreateIfAbsentWithTriggers: what the triggers of the table write doesn't count as a
// stored row, nor does it give the row a key.
func TestCreateIfAbsentWithTriggers(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "cia_consent", "cia_doc", "cia_log")
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ciaConsent{}, ciaDoc{}, ciaLog{}}); err != nil {
				t.Fatal(err)
			}
			execAll(t, b.db, append(ciaTriggers(b.id, "cia_consent"), ciaTriggers(b.id, "cia_doc")...)...)
			for form, insert := range ifAbsentForms[ciaConsent](ctx) {
				for _, want := range []bool{true, false, false} {
					if got, err := insert(b.db, &ciaConsent{UserID: form, ClientID: "c", Created: time.Now()}, "user_id", "client_id"); err != nil || got != want {
						t.Errorf("%s: %t, %v; want %t", form, got, err, want)
					}
				}
			}
			for form, insert := range ifAbsentForms[ciaDoc](ctx) {
				d := ciaDoc{Slug: form, Code: form}
				if got, err := insert(b.db, &d, "slug"); err != nil || !got {
					t.Errorf("%s, a generated key: %t, %v; want true", form, got, err)
				}
				if stored, err := orm.NewRepo[ciaDoc](b.db).Get(ctx, d.ID); err != nil || stored.Slug != form {
					t.Errorf("%s: key %d is of %+v, %v", form, d.ID, stored, err)
				}
				again := ciaDoc{Slug: form, Code: form}
				if got, err := insert(b.db, &again, "slug"); err != nil || got || again.ID != 0 {
					t.Errorf("%s, a generated key again: %t, key %d, %v; want false", form, got, again.ID, err)
				}
			}
		})
	}
}
