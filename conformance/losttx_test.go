package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type lostRow struct {
	ID   int64
	Name string `orm:"name,size:40,uniqueindex:ux_lost_name"`
}

func (lostRow) TableName() string { return "lost_rows" }

func lostAdd(ctx context.Context, sess liteorm.Session, name string) error {
	return orm.NewRepo[lostRow](sess).Create(ctx, &lostRow{Name: name})
}

func lostNames(t *testing.T, db *liteorm.DB) []string {
	t.Helper()
	names, err := query.Pluck(context.Background(), query.Select[lostRow](db).OrderBy(query.Asc(query.Col[string]("name"))), query.Col[string]("name"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// lostEnd makes the database end the transaction of tx itself, as something does on each
// backend, and returns the error of the statement that did.
func lostEnd(ctx context.Context, t *testing.T, id conformance.BackendID, tx *liteorm.Tx) error {
	t.Helper()
	exec := func(ctx context.Context, stmt string) error {
		_, err := tx.Exec(ctx, stmt)
		return err
	}
	switch id {
	case conformance.BackendSQLite: // a write whose context ends
		short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
		return exec(short, "INSERT INTO lost_rows (name) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100000000) SELECT 'n' || i FROM n")
	case conformance.BackendMSSQL: // an error under XACT_ABORT
		if err := exec(ctx, "SET XACT_ABORT ON"); err != nil {
			t.Fatal(err)
		}
		return exec(ctx, "INSERT INTO lost_rows (name) VALUES ('first')")
	case conformance.BackendPostgres:
		return exec(ctx, "ROLLBACK")
	}
	return exec(ctx, "CREATE TABLE lost_other (id INT)") // commits
}

// TestTransactionLost: when the database ends a transaction itself while a nested one
// runs, nothing sent on it after that is stored on its own, and every error says so.
func TestTransactionLost(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lost_rows", "lost_other")
			t.Cleanup(func() { dropTables(t, b.db, "lost_rows", "lost_other") })
			if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := lostAdd(ctx, b.db, "first"); err != nil {
				t.Fatal(err)
			}
			var cause error
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				if err := lostAdd(ctx, tx, "before"); err != nil {
					return err
				}
				boom := errors.New("boom")
				err := liteorm.Transaction(ctx, tx, func(mid *liteorm.Tx) error {
					err := liteorm.Transaction(ctx, mid, func(sp *liteorm.Tx) error {
						cause = lostEnd(ctx, t, b.id, sp)
						return boom
					})
					if !errors.Is(err, liteorm.ErrTransactionLost) || !errors.Is(err, boom) || cause != nil && !errors.Is(err, cause) {
						t.Errorf("the nested transaction: %v; want ErrTransactionLost, boom and %v", err, cause)
					}
					if err := lostAdd(ctx, mid, "late"); !errors.Is(err, liteorm.ErrTransactionLost) {
						t.Errorf("a write in the one around it: %v", err)
					}
					return nil
				})
				if !errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("the end of the one around it: %v", err)
				}
				for _, name := range []string{"late", "later"} {
					err := lostAdd(ctx, tx, name)
					if !errors.Is(err, liteorm.ErrTransactionLost) || !errors.Is(err, sql.ErrTxDone) || cause != nil && !errors.Is(err, cause) {
						t.Errorf("a write in the outer transaction: %v", err)
					}
				}
				if _, err := query.Select[lostRow](tx).All(ctx); !errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("a read in the outer transaction: %v", err)
				}
				if _, err := tx.Begin(ctx); !errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("another nested transaction: %v", err)
				}
				return nil
			})
			if !errors.Is(err, liteorm.ErrTransactionLost) {
				t.Errorf("the commit: %v, want ErrTransactionLost", err)
			}
			want := []string{"first"}
			if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
				want = []string{"before", "first"} // committed by the server
			}
			if got := lostNames(t, b.db); !slices.Equal(got, want) {
				t.Errorf("stored %v, want %v", got, want)
			}
			// The connection is fit for the next one.
			if err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error { return lostAdd(ctx, tx, "next") }); err != nil {
				t.Errorf("the next transaction: %v", err)
			}
		})
	}
}

// TestTransactionKept: a savepoint that can't be ended says nothing about the transaction
// around it, which goes on, and the savepoint can be rolled back later.
func TestTransactionKept(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lost_rows")
			t.Cleanup(func() { dropTables(t, b.db, "lost_rows") })
			if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				if err := lostAdd(ctx, tx, "before"); err != nil {
					return err
				}
				sp, err := tx.Begin(ctx)
				if err != nil {
					return err
				}
				if err := lostAdd(ctx, sp, "nested"); err != nil {
					return err
				}
				ended, cancel := context.WithCancel(ctx)
				cancel()
				if b.id != conformance.BackendMSSQL { // where a savepoint isn't released
					if err := sp.Commit(ended); !errors.Is(err, context.Canceled) || errors.Is(err, liteorm.ErrTransactionLost) {
						t.Errorf("Commit with a context that has ended: %v", err)
					}
				}
				if err := sp.Rollback(ended); !errors.Is(err, context.Canceled) || errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("Rollback with a context that has ended: %v", err)
				}
				if err := sp.Rollback(ctx); err != nil {
					t.Errorf("Rollback again: %v", err)
				}
				return lostAdd(ctx, tx, "after")
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"after", "before"}
			if got := lostNames(t, b.db); !slices.Equal(got, want) {
				t.Errorf("stored %v, want %v", got, want)
			}
		})
	}
}

// TestTransactionLostByDeadlock: the victim of a deadlock on MySQL has no transaction any
// more, and an error that says so is one to run it again for.
func TestTransactionLostByDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendMySQL && b.id != conformance.BackendMariaDB {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lost_rows")
			t.Cleanup(func() { dropTables(t, b.db, "lost_rows") })
			if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a", "b", "c", "d", "e"} {
				if err := lostAdd(ctx, b.db, name); err != nil {
					t.Fatal(err)
				}
			}
			change := func(sess liteorm.Session, name string) error {
				_, err := sess.Exec(ctx, "UPDATE lost_rows SET name = CONCAT('x', name) WHERE name = '"+name+"'")
				return err
			}
			// The other transaction changes more rows, so the server ends this one.
			other, err := b.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback(ctx)
			for _, name := range []string{"b", "c", "d", "e"} {
				if err := change(other, name); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				if err := change(tx, "a"); err != nil {
					return err
				}
				go func() { done <- change(other, "a") }()
				time.Sleep(200 * time.Millisecond) // until it waits
				err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error { return change(sp, "b") })
				if !errors.Is(err, liteorm.ErrDeadlock) || !errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("the nested transaction: %v, want ErrDeadlock and ErrTransactionLost", err)
				}
				return lostAdd(ctx, tx, "late")
			})
			if !errors.Is(err, liteorm.ErrTransactionLost) || !liteorm.IsRetryable(err) {
				t.Errorf("the transaction: %v, want ErrTransactionLost and one to retry", err)
			}
			if err := <-done; err != nil {
				t.Errorf("the other transaction: %v", err)
			}
			if err := other.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if got, want := lostNames(t, b.db), []string{"a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
				t.Errorf("stored %v, want %v", got, want)
			}
		})
	}
}

// TestTransactionLostByClosedConnection: a connection that is closed while a nested
// transaction runs, by the driver when the context of a statement ends or by the server,
// takes the transaction with it, and the errors say so.
func TestTransactionLostByClosedConnection(t *testing.T) {
	ctx := context.Background()
	slow := map[conformance.BackendID]string{
		conformance.BackendPostgres: "SELECT pg_sleep(1)",
		conformance.BackendMySQL:    "SELECT SLEEP(1)",
		conformance.BackendMariaDB:  "SELECT SLEEP(1)",
	}
	own := map[conformance.BackendID]string{
		conformance.BackendPostgres: "SELECT pg_backend_pid()",
		conformance.BackendMySQL:    "SELECT CONNECTION_ID()",
		conformance.BackendMariaDB:  "SELECT CONNECTION_ID()",
		conformance.BackendMSSQL:    "SELECT CAST(@@SPID AS BIGINT)",
	}
	for _, b := range liveBackends(t) {
		if own[b.id] == "" {
			continue // SQLite runs in the process
		}
		canceled := func(tx *liteorm.Tx) error {
			short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			_, err := tx.Exec(short, slow[b.id])
			return err
		}
		killed := func(tx *liteorm.Tx) error {
			var id int64
			rows, err := tx.Query(ctx, own[b.id])
			if err != nil {
				return err
			}
			for rows.Next() {
				if err := rows.Scan(&id); err != nil {
					return err
				}
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			kill := fmt.Sprintf("KILL %d", id)
			if b.id == conformance.BackendPostgres {
				kill = fmt.Sprintf("SELECT pg_terminate_backend(%d)", id)
			}
			if _, err := b.db.Exec(ctx, kill); err != nil {
				return err
			}
			time.Sleep(100 * time.Millisecond)
			return lostAdd(ctx, tx, "nested")
		}
		for name, end := range map[string]func(*liteorm.Tx) error{"canceled": canceled, "killed": killed} {
			if name == "canceled" && slow[b.id] == "" {
				continue // the driver keeps the connection
			}
			for _, begins := range []bool{false, true} { // a savepoint that can't be set finds out too
				t.Run(fmt.Sprintf("%s/%s/%t", b.id, name, begins), func(t *testing.T) {
					dropTables(t, b.db, "lost_rows")
					t.Cleanup(func() { dropTables(t, b.db, "lost_rows") })
					if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
						t.Fatal(err)
					}
					var cause error
					isLost := func(what string, err error) {
						t.Helper()
						if !errors.Is(err, liteorm.ErrTransactionLost) || !errors.Is(err, sql.ErrTxDone) || !errors.Is(err, cause) {
							t.Errorf("%s: %v; want ErrTransactionLost and %v", what, err, cause)
						}
						if name == "canceled" && !errors.Is(err, context.DeadlineExceeded) {
							t.Errorf("%s: %v; want the context's error too", what, err)
						}
					}
					err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
						if err := lostAdd(ctx, tx, "before"); err != nil {
							return err
						}
						if begins {
							if cause = end(tx); cause == nil {
								t.Fatal("the statement went through")
							}
						}
						err := liteorm.Transaction(ctx, tx, func(sp *liteorm.Tx) error {
							if cause = end(sp); cause == nil {
								t.Error("the statement went through")
							}
							return cause
						})
						isLost("the nested transaction", err)
						isLost("a write after it", lostAdd(ctx, tx, "late"))
						return nil
					})
					isLost("the commit", err)
					if got := lostNames(t, b.db); len(got) != 0 {
						t.Errorf("stored %v", got)
					}
				})
			}
		}
	}
}

// TestTransactionLostAmongRows: when the context of a nested transaction ends while a result
// is open, and the driver closes the connection for it, the error says what ended the
// transaction.
func TestTransactionLostAmongRows(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lost_rows")
			t.Cleanup(func() { dropTables(t, b.db, "lost_rows") })
			if err := orm.AutoMigrate[lostRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				if err := lostAdd(ctx, b.db, fmt.Sprint("row", i)); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 40 { // the driver may be too late to notice
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
					short, cancel := context.WithCancel(ctx)
					defer cancel()
					if err := liteorm.Transaction(short, tx, func(sp *liteorm.Tx) error {
						rows, err := sp.Query(short, "SELECT id FROM lost_rows")
						if err != nil {
							return err
						}
						cancel()
						if i%2 == 0 {
							return errors.Join(short.Err(), rows.Close())
						}
						for rows.Next() {
						}
						_ = rows.Close()
						return nil // Transaction finds that the context has ended
					}); !errors.Is(err, context.Canceled) {
						t.Errorf("the nested transaction: %v", err)
					}
					if _, err := tx.Exec(ctx, "UPDATE lost_rows SET name = 'changed' WHERE name = 'row0'"); err != nil {
						return err
					}
					return errTakenBack
				})
				if !errors.Is(err, errTakenBack) && (!errors.Is(err, liteorm.ErrTransactionLost) || !errors.Is(err, context.Canceled)) {
					t.Fatalf("the transaction: %v, want one that names the end of the context", err)
				}
			}
			if got := lostNames(t, b.db); !slices.Equal(got, []string{"row0", "row1", "row2"}) {
				t.Errorf("stored %v", got)
			}
		})
	}
}

var errTakenBack = errors.New("taken back")
