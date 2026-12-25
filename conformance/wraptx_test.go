package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type wtUser struct {
	ID   int64  `orm:"id,pk"`
	Name string `orm:"name,unique,size:50"`
}

func (wtUser) TableName() string { return "wt_user" }

// sqlTxOf returns the *sql.Tx behind sess, which is a transaction of a database/sql backend.
func sqlTxOf(sess liteorm.Session) (*sql.Tx, bool) {
	for _, f := range []func(liteorm.Session) (*sql.Tx, bool){sqlite.SQLTx, mysql.SQLTx, mssql.SQLTx} {
		if tx, ok := f(sess); ok {
			return tx, true
		}
	}
	return nil, false
}

// otherTx is a transaction as code without LiteORM has it.
type otherTx struct {
	exec             func(q string) error
	commit, rollback func() error
	// wrap gives the transaction to LiteORM.
	wrap func() (*liteorm.BoundTx, error)
}

func sqlOtherTx(ctx context.Context, b liveDB, tx *sql.Tx) otherTx {
	wrap := map[conformance.BackendID]func(*liteorm.DB, *sql.Tx) (*liteorm.BoundTx, error){
		conformance.BackendSQLite: sqlite.WrapTx, conformance.BackendMySQL: mysql.WrapTx, conformance.BackendMariaDB: mysql.WrapTx, conformance.BackendMSSQL: mssql.WrapTx,
	}[b.id]
	return otherTx{
		exec:   func(q string) error { _, err := tx.ExecContext(ctx, q); return err },
		commit: tx.Commit, rollback: tx.Rollback,
		wrap: func() (*liteorm.BoundTx, error) { return wrap(b.db, tx) },
	}
}

// beginOther begins a transaction on the pool of b, without LiteORM.
func beginOther(ctx context.Context, t *testing.T, b liveDB) otherTx {
	t.Helper()
	if pool, ok := postgres.Pool(b.db); ok {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return otherTx{
			exec:     func(q string) error { _, err := tx.Exec(ctx, q); return err },
			commit:   func() error { return tx.Commit(ctx) },
			rollback: func() error { return tx.Rollback(ctx) },
			wrap:     func() (*liteorm.BoundTx, error) { return postgres.WrapTx(b.db, tx) },
		}
	}
	var pool *sql.DB
	for _, f := range []func(liteorm.Session) (*sql.DB, bool){sqlite.SQLDB, mysql.SQLDB, mssql.SQLDB} {
		if db, ok := f(b.db); ok {
			pool = db
		}
	}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sqlOtherTx(ctx, b, tx)
}

// lend takes the transaction of sess out of LiteORM, for code without it.
func lend(ctx context.Context, t *testing.T, b liveDB, sess liteorm.Session) otherTx {
	t.Helper()
	if tx, ok := postgres.Tx(sess); ok {
		return otherTx{
			exec:     func(q string) error { _, err := tx.Exec(ctx, q); return err },
			commit:   func() error { return tx.Commit(ctx) },
			rollback: func() error { return tx.Rollback(ctx) },
			wrap:     func() (*liteorm.BoundTx, error) { return postgres.WrapTx(b.db, tx) },
		}
	}
	tx, ok := sqlTxOf(sess)
	if !ok {
		t.Fatalf("no transaction behind %T", sess)
	}
	return sqlOtherTx(ctx, b, tx)
}

func mustWrap(t *testing.T, o otherTx) *liteorm.BoundTx {
	t.Helper()
	tx, err := o.wrap()
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// addUsers is a function that needs its statements to be one unit, and works in whatever
// its caller has.
func addUsers(ctx context.Context, db liteorm.Transactor, names ...string) error {
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		for _, name := range names {
			if err := orm.NewRepo[wtUser](tx).Create(ctx, &wtUser{Name: name}); err != nil {
				return err
			}
		}
		return nil
	})
}

const addRaw = "INSERT INTO wt_user (name) VALUES ('raw')"

// wrapBackends returns the live backends with an empty wt_user table, and a function that
// returns the names in it, in order.
func wrapBackends(t *testing.T, run func(t *testing.T, b liveDB, names func(liteorm.Session) []string), opts ...liteorm.Option) {
	ctx := t.Context()
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "wt.db"), opts...) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "wt_user")
			if err := orm.AutoMigrate[wtUser](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			run(t, b, func(sess liteorm.Session) []string {
				t.Helper()
				name := query.Col[string]("name")
				got, err := query.Pluck(ctx, query.Select[wtUser](sess).OrderBy(query.Asc(name)), name)
				if err != nil {
					t.Fatal(err)
				}
				return got
			})
		})
	}
}

type wtObserver struct{ n int }

func (c *wtObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	c.n++
	return ctx
}
func (*wtObserver) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// TestWrapTx: LiteORM works in a transaction that other code began, and leaves its end to
// that code.
func TestWrapTx(t *testing.T) {
	var seen wtObserver
	wrapBackends(t, func(t *testing.T, b liveDB, names func(liteorm.Session) []string) {
		ctx := t.Context()
		want := func(sess liteorm.Session, want ...string) {
			t.Helper()
			if got := names(sess); !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q", got, want)
			}
		}

		// Both sides see each other's work, and it is undone together.
		o := beginOther(ctx, t, b)
		tx := mustWrap(t, o)
		if err := o.exec(addRaw); err != nil {
			t.Fatal(err)
		}
		seen.n = 0
		if err := addUsers(ctx, tx, "ann"); err != nil {
			t.Fatal(err)
		}
		if seen.n == 0 {
			t.Error("the observer of the DB saw nothing")
		}
		want(tx, "ann", "raw")
		if err := o.rollback(); err != nil {
			t.Error(err)
		}
		want(b.db)

		// A part that fails is undone alone; the other side goes on and commits.
		o = beginOther(ctx, t, b)
		tx = mustWrap(t, o)
		if err := addUsers(ctx, tx, "bob", "bob"); !errors.Is(err, liteorm.ErrUnique) {
			t.Errorf("a name twice: %v", err)
		}
		if err := o.exec(addRaw); err != nil {
			t.Errorf("after the part that failed: %v", err)
		}
		for name, end := range map[string]func(context.Context) error{"Commit": tx.Commit, "Rollback": tx.Rollback} {
			if err := end(ctx); !errors.Is(err, liteorm.ErrManagedTransaction) || err.Error() != "liteorm: the transaction was begun by other code: end it there" {
				t.Errorf("%s: %v", name, err)
			}
		}
		if err := o.commit(); err != nil {
			t.Error(err)
		}
		want(b.db, "raw")

		// After its end nothing runs on it.
		if _, err := query.Select[wtUser](tx).Count(ctx); !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("a statement after the end: %v", err)
		}
		if err := addUsers(ctx, tx, "late"); !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("a transaction after the end: %v", err)
		}
		// The other side ends it in the middle of LiteORM's work.
		for name, end := range map[string]func(otherTx) error{"committed": func(o otherTx) error { return o.commit() }, "rolled back": func(o otherTx) error { return o.rollback() }} {
			o := beginOther(ctx, t, b)
			err := liteorm.Transaction(ctx, mustWrap(t, o), func(*liteorm.BoundTx) error { return end(o) })
			if !errors.Is(err, sql.ErrTxDone) || errors.Is(err, liteorm.ErrTransactionLost) {
				t.Errorf("%s in a nested transaction: %v", name, err)
			}
		}
	}, liteorm.WithObserver(&seen))
}

// TestLendTx: other code works in a transaction LiteORM began, of whatever kind.
func TestLendTx(t *testing.T) {
	wrapBackends(t, func(t *testing.T, b liveDB, names func(liteorm.Session) []string) {
		ctx := t.Context()
		if _, ok := postgres.Tx(b.db); ok {
			t.Error("a DB has a pgx.Tx")
		}
		if _, ok := sqlTxOf(b.db); ok {
			t.Error("a DB has a *sql.Tx")
		}
		add := func(tx *liteorm.BoundTx) error { return lend(ctx, t, b, tx).exec(addRaw) }
		inTx := func(db *liteorm.DB, opts ...liteorm.TxOptions) error {
			return liteorm.Transaction(ctx, db, add, opts...)
		}
		for kind, run := range map[string]func() error{
			"a transaction": func() error { return inTx(b.db) },
			"a savepoint": func() error {
				return liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return liteorm.Transaction(ctx, tx, add) })
			},
			"an isolation level": func() error { return inTx(b.db, liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}) },
			"a pinned connection": func() error {
				return b.db.RunPinned(ctx, func(p *liteorm.DB) error { return inTx(p) })
			},
		} {
			if err := run(); err != nil {
				t.Errorf("%s: %v", kind, err)
			}
			if got := names(b.db); !slices.Equal(got, []string{"raw"}) {
				t.Errorf("%s: rows %q", kind, got)
			}
			if _, err := query.Delete[wtUser](b.db).Where("1 = 1").Exec(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if b.id != conformance.BackendMSSQL { // which has no read-only transactions
			if err := inTx(b.db, liteorm.TxOptions{ReadOnly: true}); err == nil {
				t.Error("a write in a read-only transaction ran")
			}
		}

		// Each backend's function knows its own transactions only.
		err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
			_, pg := postgres.Tx(tx)
			_, lite := sqlite.SQLTx(tx)
			_, my := mysql.SQLTx(tx)
			_, ms := mssql.SQLTx(tx)
			want := [4]bool{b.id == conformance.BackendPostgres, b.id == conformance.BackendSQLite, onDuplicateKey(b.db), b.db.Dialect().Features().Has(dialect.FeatMerge)}
			if got := [4]bool{pg, lite, my, ms}; got != want {
				t.Errorf("postgres, sqlite, mysql, mssql: %v, want %v", got, want)
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
		// Code that ends a transaction it was lent is reported.
		err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return lend(ctx, t, b, tx).commit() })
		if !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("the other code committed: %v", err)
		}
		// The connection is free again, and without a transaction.
		if err := addUsers(ctx, b.db, "after"); err != nil {
			t.Error(err)
		}
	})
}

// TestLendAndWrapAgain: a transaction that goes out of LiteORM and comes back, or is
// wrapped twice, has savepoints on both sides, open at the same time. Each undoes its own
// part.
func TestLendAndWrapAgain(t *testing.T) {
	undo := errors.New("undo")
	wrapBackends(t, func(t *testing.T, b liveDB, names func(liteorm.Session) []string) {
		ctx := t.Context()
		// again calls inner with a second handle on the transaction of tx, as code between
		// the two does that knows only the driver's.
		again := func(tx *liteorm.BoundTx, inner func(*liteorm.BoundTx) error) error {
			return liteorm.Transaction(ctx, mustWrap(t, lend(ctx, t, b, tx)), inner)
		}
		create := func(tx *liteorm.BoundTx, name string) error {
			return orm.NewRepo[wtUser](tx).Create(ctx, &wtUser{Name: name})
		}
		for _, c := range []struct {
			name         string
			outer, inner error
			want         []string
		}{
			{"both stay", nil, nil, []string{"first", "inner", "last", "outer"}},
			{"the inner one is undone", nil, undo, []string{"first", "last", "outer"}},
			{"the outer one is undone", undo, nil, []string{"first", "last"}},
			{"both are undone", undo, undo, []string{"first", "last"}},
		} {
			work := func(tx *liteorm.BoundTx) error {
				if err := create(tx, "first"); err != nil {
					return err
				}
				err := liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error {
					if err := create(tx, "outer"); err != nil {
						return err
					}
					if err := again(tx, func(tx *liteorm.BoundTx) error { return errors.Join(create(tx, "inner"), c.inner) }); !sameError(err, c.inner) {
						t.Errorf("%s: the inner one: %v, want %v", c.name, err, c.inner)
					}
					return c.outer
				})
				if !sameError(err, c.outer) {
					t.Errorf("%s: the outer one: %v, want %v", c.name, err, c.outer)
				}
				return create(tx, "last")
			}
			check := func(began string) {
				t.Helper()
				if got := names(b.db); !slices.Equal(got, c.want) {
					t.Errorf("%s, begun by %s: rows %q, want %q", c.name, began, got, c.want)
				}
				if _, err := query.Delete[wtUser](b.db).Where("1 = 1").Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := liteorm.Transaction(ctx, b.db, work); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			check("LiteORM")
			o := beginOther(ctx, t, b)
			if err := errors.Join(work(mustWrap(t, o)), o.commit()); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			check("other code")
		}
	})
}

// sameError reports whether err is want alone, without an error of its own beside it.
func sameError(err, want error) bool {
	if want == nil {
		return err == nil
	}
	return err != nil && err.Error() == want.Error()
}

// TestWrapTxRefuses: a WrapTx function takes a database of its own backend.
func TestWrapTxRefuses(t *testing.T) {
	ctx := t.Context()
	wrapBackends(t, func(t *testing.T, b liveDB, _ func(liteorm.Session) []string) {
		o := beginOther(ctx, t, b)
		defer func() { _ = o.rollback() }()
		for name, wrap := range map[string]func(*liteorm.DB, *sql.Tx) (*liteorm.BoundTx, error){
			"sqlite": sqlite.WrapTx, "mysql": mysql.WrapTx, "mssql": mssql.WrapTx,
			"postgres": func(db *liteorm.DB, _ *sql.Tx) (*liteorm.BoundTx, error) { return postgres.WrapTx(db, nil) },
		} {
			if _, err := wrap(b.db, nil); err == nil {
				t.Errorf("%s takes no transaction", name)
			}
			if _, err := wrap(nil, &sql.Tx{}); err == nil {
				t.Errorf("%s takes no database", name)
			}
			if name != b.db.Dialect().Name() {
				if _, err := wrap(b.db, &sql.Tx{}); err == nil {
					t.Errorf("%s takes a database of %s", name, b.id)
				}
			}
		}
		if b.id == conformance.BackendSQLite {
			return // the write transaction above holds the database
		}
		err := b.db.RunPinned(ctx, func(p *liteorm.DB) error {
			pinned := b
			pinned.db = p
			if _, err := lend(ctx, t, pinned, mustWrap(t, o)).wrap(); err == nil {
				t.Error("a pinned connection is taken for the database")
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	})
}
