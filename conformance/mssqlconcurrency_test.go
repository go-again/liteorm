package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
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

// openMSSQLSnapshot creates a database next to the one LITEORM_MSSQL_DSN names,
// which allows snapshot isolation or not as allow says, and opens it. The
// database is dropped when the test ends. It skips without a DSN.
func openMSSQLSnapshot(t *testing.T, allow bool, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	setting := "OFF"
	if allow {
		setting = "ON"
	}
	return openMSSQLScratch(t, "snapshot_"+strings.ToLower(setting), "", "SET ALLOW_SNAPSHOT_ISOLATION "+setting, opts...)
}

// openMSSQLScratch creates a database next to the one LITEORM_MSSQL_DSN names, as
// the clauses of its CREATE DATABASE and ALTER DATABASE say, and opens it. The
// database is dropped when the test ends. It skips without a DSN.
func openMSSQLScratch(t *testing.T, suffix, create, alter string, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	admin := openMSSQL(t)
	dsn, err := url.Parse(os.Getenv("LITEORM_MSSQL_DSN"))
	if err != nil || dsn.Scheme != "sqlserver" {
		t.Fatal("LITEORM_MSSQL_DSN must be a sqlserver:// URL to open a second database with it")
	}
	var name string
	if err := admin.QueryRowContext(t.Context(), "SELECT DB_NAME()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	name += "_" + suffix
	drop := "IF DB_ID('" + name + "') IS NOT NULL DROP DATABASE [" + name + "]"
	execAll(t, admin, drop, "CREATE DATABASE ["+name+"] "+create)
	if alter != "" {
		execAll(t, admin, "ALTER DATABASE ["+name+"] "+alter)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), drop); err != nil {
			t.Errorf("drop the scratch database: %v", err)
		}
	})

	q := dsn.Query()
	q.Set("database", name)
	dsn.RawQuery = q.Encode()
	db, err := mssql.Open(t.Context(), dsn.String(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) // before the drop, which needs the database unused
	return db
}

// TestMSSQLSnapshotUpdateConflict: under IsoSnapshot, a transaction that
// updates a row another transaction changed and committed after its snapshot
// began fails with ErrSerialization, which is retryable.
func TestMSSQLSnapshotUpdateConflict(t *testing.T) {
	ctx := context.Background()
	db := openMSSQLSnapshot(t, true)
	execAll(t, db, "CREATE TABLE snap_rows (id INT PRIMARY KEY, n INT NOT NULL)", "INSERT INTO snap_rows (id, n) VALUES (1, 0)")

	// snapshotTx runs fn in a transaction at SNAPSHOT isolation, committing
	// when fn succeeds.
	snapshotTx := func(fn func(tx *liteorm.BoundTx) error) error {
		tx, err := db.BeginTx(ctx, liteorm.TxOptions{IsoLevel: liteorm.IsoSnapshot})
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		return tx.Commit(ctx)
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

// TestMSSQLReadOnlyDatabase: SQL Server has no read-only transactions, but a
// write to a read-only database fails with ErrReadOnly, which is not
// retryable. The scenario creates a scratch database next to the test
// database, makes it read-only, writes to it by its three-part name, and drops
// it.
func TestMSSQLReadOnlyDatabase(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	rows, err := db.QueryContext(ctx, "SELECT DB_NAME() + '_ro'")
	if err != nil {
		t.Fatal(err)
	}
	var name string
	if !rows.Next() || rows.Scan(&name) != nil {
		_ = rows.Close()
		t.Fatalf("read the scratch database name: %v", rows.Err())
	}
	_ = rows.Close()
	q := "[" + name + "]"
	drop := "IF DB_ID('" + name + "') IS NOT NULL DROP DATABASE " + q
	execAll(t, db, drop, "CREATE DATABASE "+q, "CREATE TABLE "+q+".dbo.ro_rows (id INT PRIMARY KEY)", "ALTER DATABASE "+q+" SET READ_ONLY")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, drop) })

	_, err = db.ExecContext(ctx, "INSERT INTO "+q+".dbo.ro_rows (id) VALUES (1)")
	switch {
	case err == nil:
		t.Fatal("write to a read-only database succeeded, want ErrReadOnly")
	case !errors.Is(err, liteorm.ErrReadOnly):
		t.Fatalf("err = %v, want ErrReadOnly", err)
	case liteorm.IsRetryable(err):
		t.Fatalf("ErrReadOnly is retryable: %v", err)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM "+q+".dbo.ro_rows"); n != 0 {
		t.Errorf("read-only database has %d rows, want 0", n)
	}
}
