package changeset_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/query"
)

type User struct {
	ID   int64
	Name string
}

func (User) TableName() string { return "users" }

func openUsers(t *testing.T) *liteorm.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "u.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.ExecContext(context.Background(), `CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func count(t *testing.T, db *liteorm.DB) int {
	t.Helper()
	n, err := query.NewRepo[User](db).Find(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(n)
}

// TestCaptureAndApply records two inserts on a source database into a changeset,
// then replays that changeset onto an independent destination — one-way
// replication of liteorm-issued writes.
func TestCaptureAndApply(t *testing.T) {
	ctx := context.Background()
	src := openUsers(t)
	dst := openUsers(t)

	cs, err := changeset.Capture(ctx, src, nil, func(ctx context.Context, s liteorm.Session) error {
		repo := query.NewRepo[User](s)
		if err := repo.Insert(ctx, &User{Name: "alice"}); err != nil {
			return err
		}
		return repo.Insert(ctx, &User{Name: "bob"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) == 0 {
		t.Fatal("empty changeset")
	}
	if got := count(t, src); got != 2 {
		t.Fatalf("source has %d users after capture, want 2", got)
	}
	if got := count(t, dst); got != 0 {
		t.Fatalf("destination has %d users before apply, want 0", got)
	}

	if err := changeset.Apply(ctx, dst, cs); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := count(t, dst); got != 2 {
		t.Fatalf("destination has %d users after apply, want 2", got)
	}

	// Invert + apply on the source undoes the captured inserts (an undo log).
	inv, err := changeset.Invert(ctx, src, cs)
	if err != nil {
		t.Fatal(err)
	}
	if err := changeset.Apply(ctx, src, inv); err != nil {
		t.Fatalf("apply inverse: %v", err)
	}
	if got := count(t, src); got != 0 {
		t.Fatalf("source has %d users after applying inverse, want 0", got)
	}
}

// TestApplyConflict exercises the conflict handler: replaying an insert onto a
// row that already exists conflicts; without a handler it aborts, with Replace
// it overwrites.
func TestApplyConflict(t *testing.T) {
	ctx := context.Background()
	src := openUsers(t)
	dst := openUsers(t)

	// Destination already holds id=1.
	if _, err := dst.ExecContext(ctx, `INSERT INTO users (id, name) VALUES (1, 'zoe')`); err != nil {
		t.Fatal(err)
	}
	// Source records an insert of id=1 'alice' (first row → rowid 1).
	cs, err := changeset.Capture(ctx, src, nil, func(ctx context.Context, s liteorm.Session) error {
		return query.NewRepo[User](s).Insert(ctx, &User{Name: "alice"})
	})
	if err != nil {
		t.Fatal(err)
	}

	// No handler: the PK collision aborts the apply.
	if err := changeset.Apply(ctx, dst, cs); err == nil {
		t.Fatal("apply with no conflict handler should fail on the id=1 collision")
	}

	// Replace: the conflicting destination row is overwritten.
	err = changeset.Apply(ctx, dst, cs, changeset.WithConflictHandler(
		func(changeset.ConflictType) changeset.ConflictAction { return changeset.ActionReplace },
	))
	if err != nil {
		t.Fatalf("apply with Replace handler: %v", err)
	}
	var name string
	row := query.NewRepo[User](dst)
	u, err := row.Get(ctx, int64(1))
	if err != nil {
		t.Fatal(err)
	}
	name = u.Name
	if name != "alice" {
		t.Fatalf("id=1 name = %q after Replace, want alice", name)
	}
}

// TestConcat joins two changesets into one that replays both.
func TestConcat(t *testing.T) {
	ctx := context.Background()
	src := openUsers(t)
	dst := openUsers(t)
	capture := func(name string) []byte {
		t.Helper()
		cs, err := changeset.Capture(ctx, src, []string{"users"}, func(ctx context.Context, s liteorm.Session) error {
			return query.NewRepo[User](s).Insert(ctx, &User{Name: name})
		})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	both, err := changeset.Concat(ctx, src, capture("alice"), capture("bob"))
	if err != nil {
		t.Fatal(err)
	}
	if err := changeset.Apply(ctx, dst, both); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := count(t, dst); got != 2 {
		t.Fatalf("destination has %d users after applying the concatenation, want 2", got)
	}
}

// TestCapture_EndsWhatIsLeftOpen: Capture returns whatever its function left
// open on the connection, on a local and on a remote session. It closes rows and
// returns the changeset; it rolls back a transaction, whose changes are lost, and
// returns an error and no changeset. The function's own error comes first. A
// one-connection pool is usable afterwards, with no capture left on it.
func TestCapture_EndsWhatIsLeftOpen(t *testing.T) {
	ctx := context.Background()
	errOwn := errors.New("the function's own error")
	insert := func(ctx context.Context, s liteorm.Session) error {
		_, err := s.ExecContext(ctx, "INSERT INTO t (v) VALUES ('captured')")
		return err
	}
	begin := func(ctx context.Context, s liteorm.Session) error {
		tx, err := s.(*liteorm.DB).Begin(ctx)
		if err != nil {
			return err
		}
		return insert(ctx, tx)
	}
	sessions := map[string]func(t *testing.T) (*liteorm.DB, *remotefake.Server){
		"local": func(t *testing.T) (*liteorm.DB, *remotefake.Server) {
			db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "open.db"), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1}))
			if err != nil {
				t.Fatal(err)
			}
			return db, nil
		},
		"remote": func(t *testing.T) (*liteorm.DB, *remotefake.Server) {
			sdb, srv, err := remotefake.Open(filepath.Join(t.TempDir(), "open.db"))
			if err != nil {
				t.Fatal(err)
			}
			return sqlite.WrapDB(sdb, liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1, MaxIdle: 1})), srv
		},
	}
	for name, tc := range map[string]struct {
		fn      func(ctx context.Context, s liteorm.Session) error
		wantErr bool
		wantIs  error
		rows    int64 // in t afterwards, which starts with one
	}{
		"nothing": {fn: insert, rows: 2},
		"rows": {fn: func(ctx context.Context, s liteorm.Session) error {
			if err := insert(ctx, s); err != nil {
				return err
			}
			rows, err := s.QueryContext(ctx, "SELECT v FROM t")
			if err == nil && !rows.Next() {
				err = errors.New("no row to hold open")
			}
			return err
		}, rows: 2},
		"transaction": {fn: begin, wantErr: true, rows: 1},
		"transaction and an error": {fn: func(ctx context.Context, s liteorm.Session) error {
			return errors.Join(begin(ctx, s), errOwn)
		}, wantErr: true, wantIs: errOwn, rows: 1},
	} {
		for kind, open := range sessions {
			t.Run(kind+"/"+name, func(t *testing.T) {
				db, srv := open(t)
				for _, q := range []string{"CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)", "INSERT INTO t (v) VALUES ('seed')"} {
					if _, err := db.ExecContext(ctx, q); err != nil {
						t.Fatal(err)
					}
				}
				type result struct {
					cs  []byte
					err error
				}
				done := make(chan result, 1)
				var used liteorm.Session
				go func() {
					cs, err := changeset.Capture(ctx, db, nil, func(ctx context.Context, s liteorm.Session) error {
						used = s
						return tc.fn(ctx, s)
					})
					done <- result{cs, err}
				}()
				select {
				case r := <-done:
					if (r.err != nil) != tc.wantErr || (len(r.cs) == 0) != tc.wantErr || !errors.Is(r.err, tc.wantIs) && tc.wantIs != nil {
						t.Errorf("Capture = %d bytes, %v; want an error: %v (matching %v), and a changeset only without one", len(r.cs), r.err, tc.wantErr, tc.wantIs)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("Capture did not return")
				}
				if _, err := used.ExecContext(ctx, "DELETE FROM t"); !errors.Is(err, sql.ErrConnDone) {
					t.Errorf("the session after Capture: %v, want sql.ErrConnDone", err)
				}
				if srv != nil && srv.Capturing() != 0 {
					t.Errorf("%d connections left capturing", srv.Capturing())
				}
				if _, err := db.ExecContext(ctx, "UPDATE t SET v = v"); err != nil {
					t.Errorf("write on the pool after Capture: %v", err)
				}
				if n := countRows(t, db); n != tc.rows {
					t.Errorf("%d rows after Capture, want %d", n, tc.rows)
				}
				_ = db.Close()
			})
		}
	}
}

func countRows(t *testing.T, db *liteorm.DB) int64 {
	t.Helper()
	n, err := query.Select[leftRow](db).Count(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

type leftRow struct{ ID int64 }

func (leftRow) TableName() string { return "t" }
