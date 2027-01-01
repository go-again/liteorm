package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// TestRemote_TransactionLost: a statement of a remote transaction whose context ends while it
// runs leaves the driver unable to go on with the transaction, also after a read, which
// changes nothing on a local database. What follows says that the transaction is lost and
// why, and nothing of it is stored.
func TestRemote_TransactionLost(t *testing.T) {
	const endless = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) "
	ctx := context.Background()
	for name, stmt := range map[string]string{
		"read":  endless + "SELECT count(*) FROM n",
		"write": "INSERT INTO ro (n) " + endless + "SELECT i FROM n",
	} {
		t.Run(name, func(t *testing.T) {
			db := openRemoteFake(t)
			err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
				if _, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (1)"); err != nil {
					return err
				}
				short, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
				defer cancel()
				if _, err := tx.Exec(short, stmt); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, liteorm.ErrTransactionLost) {
					t.Errorf("the statement cut short: %v, want its own error", err)
				}
				lost := func(what string, err error) {
					t.Helper()
					if !errors.Is(err, liteorm.ErrTransactionLost) || !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("%s: %v, want ErrTransactionLost and the error that led to it", what, err)
					}
				}
				_, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (2)")
				lost("a write", err)
				_, err = tx.Query(ctx, "SELECT n FROM ro")
				lost("a read", err)
				_, err = tx.Begin(ctx)
				lost("a nested transaction", err)
				return nil
			})
			if !errors.Is(err, liteorm.ErrTransactionLost) {
				t.Errorf("the commit: %v, want ErrTransactionLost", err)
			}
			if n := countRo(t, db); n != 0 {
				t.Errorf("%d rows are stored, want none", n)
			}
		})
	}
}

// TestRemote_TransactionGoesOn: an error that is the database's answer, and a context that
// ended before anything was sent, leave a remote transaction as it is.
func TestRemote_TransactionGoesOn(t *testing.T) {
	ctx := context.Background()
	db := openRemoteFake(t)
	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (NULL)"); !errors.Is(err, liteorm.ErrNotNull) {
			t.Errorf("a NULL: %v, want ErrNotNull", err)
		}
		done, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := tx.Exec(done, "INSERT INTO ro (n) VALUES (1)"); !errors.Is(err, context.Canceled) {
			t.Errorf("a canceled context: %v", err)
		}
		_, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (2)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := countRo(t, db); n != 1 {
		t.Errorf("%d rows are stored, want 1", n)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (3)"); errors.Is(err, liteorm.ErrTransactionLost) || err == nil {
		t.Errorf("a statement on a finished transaction: %v", err)
	}
}

// TestRemote_CommitWithoutAnswer: a COMMIT that the server doesn't answer leaves it open
// whether the work is stored, and one that it refuses doesn't.
func TestRemote_CommitWithoutAnswer(t *testing.T) {
	ctx := context.Background()
	db, srv := openRemoteFakeServer(t)
	lost := errors.New("connection reset by peer")
	srv.LoseCommit(lost)
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO ro (n) VALUES (1)")
		return err
	})
	if !errors.Is(err, liteorm.ErrUnknownResult) || !errors.Is(err, lost) || liteorm.IsRetryable(err) {
		t.Errorf("a lost answer: %v, want ErrUnknownResult and the driver's error", err)
	}
	if n := countRo(t, db); n != 1 {
		t.Errorf("%d rows are stored, want 1", n)
	}
}

func countRo(t *testing.T, db *liteorm.DB) (n int) {
	t.Helper()
	if err := db.QueryRow(context.Background(), "SELECT count(*) FROM ro").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
