package conformance_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/dialect/mssql"
	"liteorm.org/dialect/mysql"
	"liteorm.org/dialect/postgres"
	"liteorm.org/migrate"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type gmUser struct {
	ID   int64  `orm:"id,pk,noauto"`
	Name string `orm:"name,size:100"`
}

func (gmUser) TableName() string { return "gm_users" }

var gmTables = []string{"gm_users", "gm_others", "go_migrations", "gm_migrations"}

func gmClean(t *testing.T, db *liteorm.DB) {
	t.Helper()
	dropTables(t, db, gmTables...)
	t.Cleanup(func() { dropTables(t, db, gmTables...) })
}

// gmExec returns an Up that runs statements.
func gmExec(stmts ...string) func(context.Context, liteorm.Transactor) error {
	return func(ctx context.Context, db liteorm.Transactor) error {
		for _, s := range stmts {
			if _, err := db.ExecContext(ctx, s); err != nil {
				return err
			}
		}
		return nil
	}
}

func gmUsers(ctx context.Context, db liteorm.Transactor) error {
	return orm.AutoMigrate[gmUser](ctx, db)
}

func gmAddUser(id int64) func(context.Context, liteorm.Transactor) error {
	return func(ctx context.Context, db liteorm.Transactor) error {
		return orm.NewRepo[gmUser](db).Create(ctx, &gmUser{ID: id})
	}
}

func gmStates(t *testing.T, m *migrate.GoMigrator, migs []migrate.GoMigration) string {
	t.Helper()
	st, err := m.Status(context.Background(), migs)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range st {
		out = append(out, fmt.Sprintf("%s=%s", s.Name, s.State))
	}
	return strings.Join(out, " ")
}

func gmWant(t *testing.T, what string, got []string, err error, want ...string) {
	t.Helper()
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%s ran %q, %v; want %q", what, got, err, want)
	}
}

// TestGoMigrations: each migration runs once, in the order of the list, one added in the
// middle too, and Up gets a handle that everything works on.
func TestGoMigrations(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			gmClean(t, b.db)
			m := migrate.NewGoMigrator(b.db)
			everything := func(ctx context.Context, db liteorm.Transactor) error {
				if err := gmUsers(ctx, db); err != nil { // again, which changes nothing
					return err
				}
				var n int64
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM gm_users").Scan(&n); err != nil || n != 0 {
					return fmt.Errorf("%d users, %w", n, err)
				}
				users := orm.NewRepo[gmUser](db)
				if isNew, err := users.CreateIfAbsent(ctx, &gmUser{ID: 1, Name: "a"}, "id"); err != nil || !isNew {
					return fmt.Errorf("CreateIfAbsent = %v, %w", isNew, err)
				}
				undone := errors.New("undone")
				err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					if err := orm.NewRepo[gmUser](tx).Create(ctx, &gmUser{ID: 2, Name: "b"}); err != nil {
						return err
					}
					return undone
				})
				if !errors.Is(err, undone) {
					return err
				}
				if err := gmExec("CREATE TABLE gm_others (id INTEGER)")(ctx, db); err != nil {
					return err
				}
				return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
					return orm.NewRepo[gmUser](tx).Create(ctx, &gmUser{ID: 3, Name: "c"})
				})
			}
			migs := []migrate.GoMigration{{Name: "users", Up: gmUsers}, {Name: "everything", Up: everything}}
			if got := gmStates(t, m, migs); got != "users=pending everything=pending" {
				t.Errorf("Status before = %s", got)
			}
			if tables, err := orm.IntrospectTables(ctx, b.db); err != nil || slices.Contains(tables, "go_migrations") {
				t.Errorf("Status made the history table (%v)", err)
			}
			ran, err := m.Up(ctx, migs)
			gmWant(t, "Up", ran, err, "users", "everything")
			ran, err = m.Up(ctx, migs)
			gmWant(t, "a second Up", ran, err)
			migs = []migrate.GoMigration{migs[0], {Name: "between", Up: gmAddUser(4)}, migs[1], {Name: "last", Up: gmAddUser(5), NoTx: true}}
			ran, err = m.Up(ctx, migs)
			gmWant(t, "Up with one in the middle", ran, err, "between", "last")
			if got := gmStates(t, m, migs); got != "users=applied between=applied everything=applied last=applied" {
				t.Errorf("Status after = %s", got)
			}
			ids, err := query.Pluck(ctx, query.Select[gmUser](b.db).OrderBy(query.Asc(query.Col[int64]("id"))), query.Col[int64]("id"))
			if err != nil || !slices.Equal(ids, []int64{1, 3, 4, 5}) {
				t.Errorf("users = %v, %v", ids, err)
			}

			// The history has more than the list.
			if ran, err := m.Up(ctx, migs[2:]); err == nil || !strings.Contains(err.Error(), `"between", "users"`) || len(ran) > 0 {
				t.Errorf("unknown names: %q, %v", ran, err)
			}
			if got := gmStates(t, m, migs[2:]); got != "everything=applied last=applied between=unknown users=unknown" {
				t.Errorf("Status of a shorter list = %s", got)
			}
			ran, err = migrate.NewGoMigrator(b.db, migrate.WithUnknownNamesAllowed()).Up(ctx, append(migs[2:], migrate.GoMigration{Name: "newest", Up: gmAddUser(6)}))
			gmWant(t, "Up with unknown names", ran, err, "newest")
		})
	}
}

// TestGoMigrationFails: what a failed migration leaves. In a transaction that is nothing,
// and the next Up runs it again. Elsewhere its work stays and Up refuses to go on until
// Record or Forget.
func TestGoMigrationFails(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		for _, noTx := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noTx=%v", b.id, noTx), func(t *testing.T) {
				gmClean(t, b.db)
				m := migrate.NewGoMigrator(b.db)
				boom := errors.New("boom")
				failing := func(ctx context.Context, db liteorm.Transactor) error {
					if err := gmExec("CREATE TABLE gm_others (id INTEGER)")(ctx, db); err != nil {
						return err
					}
					return boom
				}
				migs := []migrate.GoMigration{{Name: "users", Up: gmUsers}, {Name: "others", Up: failing, NoTx: noTx}, {Name: "add", Up: gmAddUser(1)}}
				ran, err := m.Up(ctx, migs)
				if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), `migrate: Go migration "others": boom`) || !slices.Equal(ran, []string{"users"}) {
					t.Fatalf("Up = %q, %v; want users and boom", ran, err)
				}
				tables, err := orm.IntrospectTables(ctx, b.db)
				if err != nil {
					t.Fatal(err)
				}
				inTx := !noTx && b.db.Dialect().Features().Has(dialect.FeatTransactionalDDL)
				if left := slices.Contains(tables, "gm_others"); left == inTx {
					t.Errorf("the table is there: %v, in a transaction: %v", left, inTx)
				}
				if inTx {
					migs[1].Up = gmExec("CREATE TABLE gm_others (id INTEGER)")
					ran, err := m.Up(ctx, migs)
					gmWant(t, "the next Up", ran, err, "others", "add")
					return
				}
				if got := gmStates(t, m, migs); got != "users=applied others=unfinished add=pending" {
					t.Errorf("Status = %s", got)
				}
				for range 2 {
					ran, err = m.Up(ctx, migs)
					if un, ok := errors.AsType[*migrate.UnfinishedError](err); !ok || un.Name != "others" || len(ran) > 0 {
						t.Fatalf("the next Up = %q, %v; want an UnfinishedError", ran, err)
					}
				}
				// Undo and run again, then finish by hand.
				dropTables(t, b.db, "gm_others")
				if err := m.Forget(ctx, "others"); err != nil {
					t.Fatal(err)
				}
				if ran, err = m.Up(ctx, migs); !errors.Is(err, boom) || len(ran) > 0 {
					t.Errorf("Up after Forget = %q, %v; want boom", ran, err)
				}
				if err := m.Record(ctx, "others", "users"); err != nil {
					t.Fatal(err)
				}
				ran, err = m.Up(ctx, migs)
				gmWant(t, "Up after Record", ran, err, "add")
				if err := m.Forget(ctx, "nothing"); err == nil {
					t.Error("Forget of a name that isn't there succeeded")
				}
			})
		}
	}
}

// TestGoMigrationOutsideTransaction: a migration with NoTx can do what a transaction
// refuses, on one connection.
func TestGoMigrationOutsideTransaction(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		var up func(context.Context, liteorm.Transactor) error
		switch b.id {
		case "postgres":
			up = gmExec("CREATE INDEX CONCURRENTLY gm_users_name ON gm_users (name)")
		case "sqlite":
			up = func(ctx context.Context, db liteorm.Transactor) error {
				on, err := query.Raw[int64](ctx, db, "PRAGMA foreign_keys")
				if err != nil {
					return err
				}
				if err := gmExec("PRAGMA foreign_keys=OFF")(ctx, db); err != nil {
					return err
				}
				if off, err := query.Raw[int64](ctx, db, "PRAGMA foreign_keys"); err != nil || off[0] != 0 {
					return fmt.Errorf("foreign_keys = %v, %w", off, err)
				}
				return gmExec(fmt.Sprintf("PRAGMA foreign_keys=%d", on[0]))(ctx, db)
			}
		default:
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			gmClean(t, b.db)
			ran, err := migrate.NewGoMigrator(b.db).Up(ctx, []migrate.GoMigration{{Name: "users", Up: gmUsers}, {Name: "outside", Up: up, NoTx: true}})
			gmWant(t, "Up", ran, err, "users", "outside")
		})
	}
}

// TestGoMigrationHistory: the runner goes on where gormigrate stopped, in its table.
func TestGoMigrationHistory(t *testing.T) {
	ctx := context.Background()
	never := func(context.Context, liteorm.Transactor) error { return errors.New("ran") }
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			gmClean(t, b.db)
			if err := gmExec("CREATE TABLE gm_migrations (id varchar(255), PRIMARY KEY (id))", "INSERT INTO gm_migrations (id) VALUES ('SCHEMA_INIT'), ('1'), ('3')")(ctx, b.db); err != nil {
				t.Fatal(err)
			}
			m := migrate.NewGoMigrator(b.db, migrate.WithHistoryTable("gm_migrations", "id"), migrate.WithInitialSchema(migrate.GoMigration{Name: "SCHEMA_INIT", Up: never}))
			migs := []migrate.GoMigration{{Name: "1", Up: never}, {Name: "2", Up: gmUsers}, {Name: "3", Up: never}}
			if got := gmStates(t, m, migs); got != "1=applied 2=pending 3=applied SCHEMA_INIT=applied" {
				t.Errorf("Status = %s", got)
			}
			ran, err := m.Up(ctx, migs)
			gmWant(t, "Up", ran, err, "2")
			if n, err := query.Raw[int64](ctx, b.db, "SELECT COUNT(*) FROM gm_migrations WHERE id IN ('SCHEMA_INIT', '1', '2', '3')"); err != nil || n[0] != 4 {
				t.Errorf("%v rows, %v; want 4", n, err)
			}
		})
	}
}

// TestGoMigrationInitialSchema: the initial schema is for a database without tables, and
// stands for the whole list there. One with tables and no history runs the list.
func TestGoMigrationInitialSchema(t *testing.T) {
	ctx := context.Background()
	for _, b := range freshBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			gmClean(t, b.db)
			initial := migrate.WithInitialSchema(migrate.GoMigration{Name: "schema", Up: gmUsers})
			migs := []migrate.GoMigration{{Name: "1", Up: gmExec("CREATE TABLE gm_others (id INTEGER)")}, {Name: "2", Up: gmAddUser(1)}}
			m := migrate.NewGoMigrator(b.db, initial)
			ran, err := m.Up(ctx, migs)
			gmWant(t, "Up of an empty database", ran, err, "schema")
			if got := gmStates(t, m, migs); got != "1=applied 2=applied schema=applied" {
				t.Errorf("Status = %s", got)
			}

			dropTables(t, b.db, gmTables...)
			var total atomic.Int64
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					ran, err := m.Up(ctx, migs)
					if err != nil {
						t.Errorf("one of four at once: %v", err)
					}
					total.Add(int64(len(ran)))
				})
			}
			wg.Wait()
			if total.Load() != 1 {
				t.Errorf("four at once ran %d, want the initial schema alone", total.Load())
			}

			dropTables(t, b.db, "go_migrations") // now the database has a table and no history
			ran, err = m.Up(ctx, migs)
			gmWant(t, "Up of a database without history", ran, err, "1", "2")
			ran, err = m.Up(ctx, migs)
			gmWant(t, "a further Up", ran, err)

			dropTables(t, b.db, "go_migrations", "gm_others")
			if err := m.Record(ctx, "1"); err != nil {
				t.Fatal(err)
			}
			migs[1].Up = gmAddUser(2)
			ran, err = m.Up(ctx, migs)
			gmWant(t, "Up after Record", ran, err, "2")
		})
	}
}

// freshBackends returns the backends with a database that has no tables: a new file for
// SQLite, and a database made for the test, <name>_fresh, on the servers.
func freshBackends(t *testing.T) []liveDB {
	t.Helper()
	ctx := context.Background()
	out := liveBackends(t)
	for i, b := range out {
		var env, current string
		var open func(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error)
		switch b.id {
		case conformance.BackendPostgres:
			env, current, open = "LITEORM_PG_DSN", "SELECT current_database()", postgres.Open
		case conformance.BackendMySQL:
			env, current, open = "LITEORM_MYSQL_DSN", "SELECT DATABASE()", mysql.Open
		case conformance.BackendMariaDB:
			env, current, open = "LITEORM_MARIADB_DSN", "SELECT DATABASE()", mysql.Open
		case conformance.BackendMSSQL:
			env, current, open = "LITEORM_MSSQL_DSN", "SELECT DB_NAME()", mssql.Open
		default:
			continue
		}
		var name string
		if err := b.db.QueryRowContext(ctx, current).Scan(&name); err != nil {
			t.Fatal(err)
		}
		dsn, fresh := os.Getenv(env), name+"_fresh"
		at := max(strings.LastIndex(dsn, "/"+name), strings.LastIndex(dsn, "="+name))
		if at < 0 {
			t.Fatalf("%s doesn't name the database %s", env, name)
		}
		drop := "DROP DATABASE IF EXISTS " + fresh
		if env == "LITEORM_PG_DSN" {
			drop += " WITH (FORCE)" // a pooler keeps its connections to it
		}
		execAll(t, b.db, drop, "CREATE DATABASE "+fresh)
		t.Cleanup(func() { execAll(t, b.db, drop) })
		db, err := open(ctx, dsn[:at+1]+fresh+dsn[at+1+len(name):])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() }) // before the drop, which needs the database unused
		out[i].db = db
	}
	return out
}

// TestGoMigrationLists: a list that can't mean what it says is refused before anything
// runs.
func TestGoMigrationLists(t *testing.T) {
	db := liveBackends(t)[0].db
	ok := gmUsers
	for name, c := range map[string]struct {
		migs []migrate.GoMigration
		want string
	}{
		"twice":    {[]migrate.GoMigration{{Name: "a", Up: ok}, {Name: "b", Up: ok}, {Name: "a", Up: ok}}, `two Go migrations are named "a"`},
		"no name":  {[]migrate.GoMigration{{Name: "a", Up: ok}, {Up: ok}}, "has no name"},
		"no Up":    {[]migrate.GoMigration{{Name: "a"}}, "has no Up function"},
		"initial":  {[]migrate.GoMigration{{Name: "schema", Up: ok}}, `two Go migrations are named "schema"`},
		"the mark": {[]migrate.GoMigration{{Name: "unfinished: a", Up: ok}}, "marks an unfinished one"},
		"too long": {[]migrate.GoMigration{{Name: strings.Repeat("é", 244), Up: ok}}, "more than 243 characters"},
	} {
		m := migrate.NewGoMigrator(db, migrate.WithInitialSchema(migrate.GoMigration{Name: "schema", Up: ok}))
		if ran, err := m.Up(context.Background(), c.migs); err == nil || !strings.HasPrefix(err.Error(), "migrate: ") || !strings.Contains(err.Error(), c.want) || len(ran) > 0 {
			t.Errorf("%s: %q, %v; want an error with %q", name, ran, err, c.want)
		}
	}
}

// TestGoMigrationsConcurrently: of several runners that start together each migration is
// run by one, in a transaction or not, and all of them end without an error.
func TestGoMigrationsConcurrently(t *testing.T) {
	const runners = 8
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gm.db")
	var handles [][]liveDB
	for range runners {
		handles = append(handles, liveBackendsWith(t, path))
	}
	for i, b := range handles[0] {
		t.Run(string(b.id), func(t *testing.T) {
			index := "CREATE INDEX gm_users_name ON gm_users (name)"
			if b.id == "postgres" {
				index = "CREATE INDEX CONCURRENTLY gm_users_name ON gm_users (name)"
			}
			gmClean(t, b.db)
			for round := range 3 {
				dropTables(t, b.db, gmTables...)
				var count, busy atomic.Int64
				counted := func(up func(context.Context, liteorm.Transactor) error) func(context.Context, liteorm.Transactor) error {
					return func(ctx context.Context, db liteorm.Transactor) error {
						if busy.Add(1) != 1 {
							t.Error("two migrations at once")
						}
						defer busy.Add(-1)
						count.Add(1)
						time.Sleep(30 * time.Millisecond)
						return up(ctx, db)
					}
				}
				migs := []migrate.GoMigration{
					{Name: "users", Up: counted(gmUsers)},
					{Name: "add", Up: counted(gmAddUser(1))},
					{Name: "index", Up: counted(gmExec(index)), NoTx: true},
					{Name: "more", Up: counted(gmAddUser(2))},
				}
				var wg sync.WaitGroup
				var ran atomic.Int64
				start := make(chan struct{})
				for n := range runners {
					wg.Go(func() {
						<-start
						names, err := migrate.NewGoMigrator(handles[n][i].db).Up(ctx, migs)
						if err != nil {
							t.Errorf("round %d, runner %d: %v", round, n, err)
						}
						ran.Add(int64(len(names)))
					})
				}
				close(start)
				wg.Wait()
				if count.Load() != 4 || ran.Load() != 4 {
					t.Errorf("round %d: %d calls of Up functions, %d reported; want 4", round, count.Load(), ran.Load())
				}
			}
		})
	}
}

// TestGoMigrationWaits: a runner waits for another until its context ends.
func TestGoMigrationWaits(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			gmClean(t, b.db)
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan error)
			go func() {
				_, err := migrate.NewGoMigrator(b.db).Up(context.Background(), []migrate.GoMigration{{Name: "slow", Up: func(context.Context, liteorm.Transactor) error {
					close(started)
					<-release
					return nil
				}}})
				done <- err
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("Up returned without running the migration: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, err := migrate.NewGoMigrator(b.db).Up(ctx, []migrate.GoMigration{{Name: "slow", Up: gmUsers}})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("waiting = %v, want the context's error", err)
			}
			close(release)
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

// TestGoMigrationKilled: a process that is killed in the middle of a migration leaves
// nothing of one in a transaction, and an unfinished one otherwise. Its lock is gone.
func TestGoMigrationKilled(t *testing.T) {
	ctx := context.Background()
	const env = "LITEORM_TEST_GO_MIGRATION" // backend, mode and SQLite file of the process to be killed
	migs := func(up func(context.Context, liteorm.Transactor) error, noTx bool) []migrate.GoMigration {
		return []migrate.GoMigration{{Name: "killed", NoTx: noTx, Up: func(ctx context.Context, db liteorm.Transactor) error {
			if err := gmExec("CREATE TABLE gm_others (id INTEGER)")(ctx, db); err != nil {
				return err
			}
			return up(ctx, db)
		}}}
	}
	if job := os.Getenv(env); job != "" {
		f := strings.SplitN(job, "|", 3)
		for _, b := range liveBackendsWith(t, f[2]) {
			if string(b.id) == f[0] {
				_, err := migrate.NewGoMigrator(b.db).Up(ctx, migs(func(context.Context, liteorm.Transactor) error {
					fmt.Println("in the migration")
					time.Sleep(time.Minute)
					return nil
				}, f[1] == "noTx"))
				t.Fatal("not killed", err)
			}
		}
	}
	path := filepath.Join(t.TempDir(), "gm.db")
	for _, b := range liveBackendsWith(t, path) {
		for _, mode := range []string{"tx", "noTx"} {
			t.Run(string(b.id)+"/"+mode, func(t *testing.T) {
				gmClean(t, b.db)
				cmd := exec.Command(os.Args[0], "-test.run=^TestGoMigrationKilled$", "-test.v")
				cmd.Env = append(os.Environ(), env+"="+string(b.id)+"|"+mode+"|"+path)
				out, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				var said strings.Builder
				lines := bufio.NewScanner(io.TeeReader(out, &said))
				in := false
				for !in && lines.Scan() {
					in = strings.Contains(lines.Text(), "in the migration")
				}
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				if !in {
					t.Fatalf("the process ended first: %s", said.String())
				}
				list := migs(func(context.Context, liteorm.Transactor) error { return nil }, mode == "noTx")
				m := migrate.NewGoMigrator(b.db)
				ran, err := m.Up(ctx, list)
				if mode == "tx" && b.db.Dialect().Features().Has(dialect.FeatTransactionalDDL) {
					gmWant(t, "Up after the kill", ran, err, "killed")
					return
				}
				if _, ok := errors.AsType[*migrate.UnfinishedError](err); !ok {
					t.Fatalf("Up after the kill = %q, %v; want an UnfinishedError", ran, err)
				}
				dropTables(t, b.db, "gm_others")
				if err := m.Forget(ctx, "killed"); err != nil {
					t.Fatal(err)
				}
				ran, err = m.Up(ctx, list)
				gmWant(t, "Up after Forget", ran, err, "killed")
			})
		}
	}
}
