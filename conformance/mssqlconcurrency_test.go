package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/query"
)

// openMSSQL opens the SQL Server database named by LITEORM_MSSQL_DSN, or skips.
func openMSSQL(t *testing.T) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run SQL Server scenarios")
	}
	db, err := mssql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open mssql: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestMSSQLSnapshotUpdateConflict: under SNAPSHOT isolation, a transaction that
// updates a row another transaction changed and committed after its snapshot
// began fails with ErrSerialization, which is retryable. It is skipped when the
// database does not allow snapshot isolation (ALTER DATABASE … SET
// ALLOW_SNAPSHOT_ISOLATION ON).
func TestMSSQLSnapshotUpdateConflict(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	if queryInt(t, db, "SELECT snapshot_isolation_state FROM sys.databases WHERE name = DB_NAME()") != 1 {
		t.Skip("the database does not allow snapshot isolation")
	}
	execAll(t, db, "DROP TABLE IF EXISTS snap_rows", "CREATE TABLE snap_rows (id INT PRIMARY KEY, n INT NOT NULL)", "INSERT INTO snap_rows (id, n) VALUES (1, 0)")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS snap_rows") })

	// snapshotTx runs fn in a transaction begun on a connection whose session
	// isolation level is SNAPSHOT, and restores READ COMMITTED afterwards.
	snapshotTx := func(fn func(tx *liteorm.BoundTx) error) error {
		return db.RunPinned(ctx, func(p *liteorm.DB) error {
			if _, err := p.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL SNAPSHOT"); err != nil {
				return err
			}
			defer func() { _, _ = p.ExecContext(ctx, "SET TRANSACTION ISOLATION LEVEL READ COMMITTED") }()
			return liteorm.Transaction(ctx, p, fn)
		})
	}

	err := snapshotTx(func(a *liteorm.BoundTx) error {
		if n := queryInt(t, a, "SELECT n FROM snap_rows WHERE id = 1"); n != 0 {
			t.Fatalf("n = %d, want 0", n)
		}
		// A second snapshot transaction changes the row and commits while a's
		// snapshot still sees the old version.
		if err := snapshotTx(func(b *liteorm.BoundTx) error {
			_, err := b.ExecContext(ctx, "UPDATE snap_rows SET n = 2 WHERE id = 1")
			return err
		}); err != nil {
			t.Fatalf("concurrent update: %v", err)
		}
		_, err := a.ExecContext(ctx, "UPDATE snap_rows SET n = 1 WHERE id = 1")
		return err
	})
	switch {
	case err == nil:
		t.Fatal("conflicting snapshot update succeeded, want ErrSerialization")
	case !errors.Is(err, liteorm.ErrSerialization):
		t.Fatalf("err = %v, want ErrSerialization", err)
	case !liteorm.IsRetryable(err):
		t.Fatalf("ErrSerialization is not retryable: %v", err)
	}
}

type hlRow struct {
	K string `orm:"k,pk"`
	N int64  `orm:"n"`
}

func (hlRow) TableName() string { return "hl_rows" }

// TestMSSQLConcurrentUpsertOneKey: concurrent upserts of the same new key all
// succeed, whether they update on conflict or do nothing; none fails with a
// unique violation from two MERGEs both finding no row and both inserting.
func TestMSSQLConcurrentUpsertOneKey(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS hl_rows", "CREATE TABLE hl_rows (k NVARCHAR(64) PRIMARY KEY, n BIGINT NOT NULL)")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS hl_rows") })

	const workers, iterations = 8, 50
	repo := query.NewRepo[hlRow](db)
	for _, mode := range []struct {
		name string
		spec query.OnConflictSpec
	}{
		{"update", query.OnConflict("k").DoUpdate("n")},
		{"nothing", query.OnConflict("k").DoNothing()},
	} {
		var mu sync.Mutex
		var errs []error
		for i := range iterations {
			key := fmt.Sprintf("%s-%d", mode.name, i)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for w := range workers {
				wg.Go(func() {
					<-start
					if err := repo.Upsert(ctx, &hlRow{K: key, N: int64(w)}, mode.spec); err != nil {
						mu.Lock()
						errs = append(errs, err)
						mu.Unlock()
					}
				})
			}
			close(start)
			wg.Wait()
		}
		if len(errs) > 0 {
			t.Errorf("%s: %d of %d concurrent upserts failed; first: %v", mode.name, len(errs), workers*iterations, errs[0])
		}
		if n := queryInt(t, db, "SELECT COUNT(*) FROM hl_rows WHERE k LIKE '"+mode.name+"-%'"); n != iterations {
			t.Errorf("%s: %d rows, want %d", mode.name, n, iterations)
		}
	}
}

// queryInt runs q, which yields one integer, on sess.
func queryInt(t *testing.T, sess liteorm.Session, q string) int {
	t.Helper()
	rows, err := sess.QueryContext(context.Background(), q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		t.Fatalf("%s: no row (%v)", q, rows.Err())
	}
	var n int
	if err := rows.Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}
