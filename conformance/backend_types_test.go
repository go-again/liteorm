package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mysql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// openMariaDB opens LITEORM_MARIADB_DSN, skipping the test when it is unset.
func openMariaDB(t *testing.T, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MARIADB_DSN to run the MariaDB scenario")
	}
	return openMySQLServer(t, dsn, opts...)
}

// openMySQLServer opens the MySQL or MariaDB server at dsn and closes it with
// the test.
func openMySQLServer(t *testing.T, dsn string, opts ...liteorm.Option) *liteorm.DB {
	t.Helper()
	db, err := mysql.Open(context.Background(), dsn, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// eachMySQLServer runs fn as a subtest with the DSN of the MySQL and of the
// MariaDB server, for what the mysql package's DSN or the information_schema of
// both decides. It skips the test when neither DSN is set.
func eachMySQLServer(t *testing.T, fn func(t *testing.T, dsn string)) {
	t.Helper()
	ran := false
	for _, s := range []struct {
		id  conformance.BackendID
		env string
	}{{conformance.BackendMySQL, "LITEORM_MYSQL_DSN"}, {conformance.BackendMariaDB, "LITEORM_MARIADB_DSN"}} {
		if dsn := os.Getenv(s.env); dsn != "" {
			ran = true
			t.Run(string(s.id), func(t *testing.T) { fn(t, dsn) })
		}
	}
	if !ran {
		t.Skip("set LITEORM_MYSQL_DSN or LITEORM_MARIADB_DSN to run the scenario")
	}
}

// withDSNOption adds a driver option (name=value) to a MySQL DSN.
func withDSNOption(dsn, option string) string {
	if strings.Contains(dsn, "?") {
		return dsn + "&" + option
	}
	return dsn + "?" + option
}

// mysqlColumnTypes returns column name → information_schema COLUMN_TYPE.
func mysqlColumnTypes(t *testing.T, db *liteorm.DB, table string) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT column_name, column_type FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ?", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		out[name] = typ
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type btEvent struct {
	ID int64     `orm:"id,pk"`
	At time.Time `orm:"at"`
}

func (btEvent) TableName() string { return "bt_events" }

// TestMySQLOpenForcesParseTime opens MySQL with parseTime=false in the DSN: a
// time.Time column still scans, because Open always enables parseTime.
func TestMySQLOpenForcesParseTime(t *testing.T) {
	eachMySQLServer(t, openForcesParseTime)
}

func openForcesParseTime(t *testing.T, dsn string) {
	ctx := context.Background()
	dsn = strings.ReplaceAll(dsn, "parseTime=true", "parseTime=false")
	if !strings.Contains(dsn, "parseTime=false") {
		dsn = withDSNOption(dsn, "parseTime=false")
	}
	db := openMySQLServer(t, dsn)
	execAll(t, db, "DROP TABLE IF EXISTS bt_events")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS bt_events") })
	if err := orm.AutoMigrate[btEvent](ctx, db); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	repo := orm.NewRepo[btEvent](db)
	if err := repo.Create(ctx, &btEvent{ID: 1, At: at}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, int64(1))
	if err != nil {
		t.Fatalf("read a time.Time with parseTime=false in the DSN: %v", err)
	}
	if !got.At.Equal(at) {
		t.Fatalf("At = %v, want %v", got.At, at)
	}
}

type btBlob struct {
	ID   int64     `orm:"id,pk"`
	At   time.Time `orm:"at"`
	Data []byte    `orm:"data"`
}

func (btBlob) TableName() string { return "bt_blobs" }

// TestMySQLTimeAndBytesColumnTypes: AutoMigrate gives time.Time a DATETIME(6)
// column (microseconds kept) and []byte a LONGBLOB (past BLOB's 64 KiB). On a
// table whose columns are the narrower DATETIME and BLOB, AutoMigrate leaves
// them as they are, and Diff reports each as a changed column.
func TestMySQLTimeAndBytesColumnTypes(t *testing.T) {
	eachMySQLServer(t, timeAndBytesColumnTypes)
}

func timeAndBytesColumnTypes(t *testing.T, dsn string) {
	ctx := context.Background()
	db := openMySQLServer(t, dsn)
	execAll(t, db, "DROP TABLE IF EXISTS bt_blobs")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS bt_blobs") })

	if err := orm.AutoMigrate[btBlob](ctx, db); err != nil {
		t.Fatal(err)
	}
	if got := mysqlColumnTypes(t, db, "bt_blobs"); got["at"] != "datetime(6)" || got["data"] != "longblob" {
		t.Fatalf("column types = %v, want at datetime(6), data longblob", got)
	}
	if ch, err := orm.Diff[btBlob](ctx, db); err != nil || !ch.Empty() {
		t.Fatalf("Diff of a freshly migrated table = %+v, %v; want empty", ch, err)
	}
	at := time.Date(2026, 3, 4, 5, 6, 7, 654321000, time.UTC)
	data := bytes.Repeat([]byte{0xAB}, 70_000)
	repo := orm.NewRepo[btBlob](db)
	if err := repo.Create(ctx, &btBlob{ID: 1, At: at, Data: data}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, int64(1))
	if err != nil {
		t.Fatal(err)
	}
	if !got.At.Equal(at) || !bytes.Equal(got.Data, data) {
		t.Fatalf("read back At=%v len(Data)=%d, want %v and %d bytes", got.At, len(got.Data), at, len(data))
	}

	// A table with the narrower column types.
	execAll(t, db, "DROP TABLE bt_blobs",
		"CREATE TABLE bt_blobs (id BIGINT NOT NULL PRIMARY KEY, at DATETIME NOT NULL, data BLOB)")
	for range 2 {
		if err := orm.AutoMigrate[btBlob](ctx, db); err != nil {
			t.Fatalf("AutoMigrate on DATETIME/BLOB columns: %v", err)
		}
	}
	if got := mysqlColumnTypes(t, db, "bt_blobs"); got["at"] != "datetime" || got["data"] != "blob" {
		t.Fatalf("AutoMigrate retyped the columns: %v", got)
	}
	ch, err := orm.Diff[btBlob](ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want := []orm.ColumnChange{{Column: "at", From: "datetime", To: "DATETIME(6)"}, {Column: "data", From: "blob", To: "LONGBLOB"}}
	if !slices.Equal(ch.Changed, want) || len(ch.Added) != 0 || len(ch.Removed) != 0 {
		t.Fatalf("Diff = %+v, want Changed %+v only", ch, want)
	}
}

type btStamp struct {
	ID   int64        `orm:"id,pk"`
	At   time.Time    `orm:"at"`
	Ptr  *time.Time   `orm:"ptr"`
	Null sql.NullTime `orm:"null_at"`
}

func (btStamp) TableName() string { return "bt_stamps" }

// TestTimeKeepsInstantAllBackends writes a time.Time in a named non-UTC zone
// and reads it back: each backend keeps the instant, and a filter on the same
// instant expressed in UTC, or in yet another zone, matches the row.
func TestTimeKeepsInstantAllBackends(t *testing.T) {
	ctx := context.Background()
	plus2 := time.FixedZone("plus2", 2*60*60)
	minus5 := time.FixedZone("minus5", -5*60*60)
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, plus2)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS bt_stamps")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS bt_stamps") })
			if err := orm.AutoMigrate[btStamp](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[btStamp](b.db)
			if err := repo.Create(ctx, &btStamp{ID: 1, At: at, Ptr: &at, Null: sql.NullTime{Time: at, Valid: true}}); err != nil {
				t.Fatal(err)
			}
			got, err := repo.Get(ctx, int64(1))
			if err != nil {
				t.Fatal(err)
			}
			if !got.At.Equal(at) {
				t.Errorf("read back %v, want the instant %v (%v)", got.At, at, at.UTC())
			}
			if got.Ptr == nil || !got.Ptr.Equal(at) || !got.Null.Valid || !got.Null.Time.Equal(at) {
				t.Errorf("read back Ptr=%v Null=%v, want the instant %v", got.Ptr, got.Null, at.UTC())
			}
			for _, v := range []time.Time{at, at.UTC(), at.In(minus5)} {
				n, err := query.Select[btStamp](b.db).Filter(query.Col[time.Time]("at").Eq(v)).Count(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if n != 1 {
					t.Errorf("filter at = %v matched %d rows, want 1", v, n)
				}
			}
		})
	}
}

// TestConstraintErrorsAllBackends: an INSERT that omits a NOT NULL column with
// no default is a not-null violation, and a foreign-key or check violation is
// classified by the constraint's kind, not by words in its name.
func TestConstraintErrorsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS bt_child")
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS bt_parent")
			}
			drop()
			t.Cleanup(drop)
			execAll(t, b.db,
				"CREATE TABLE bt_parent (id INTEGER NOT NULL PRIMARY KEY)",
				"CREATE TABLE bt_child (id INTEGER NOT NULL PRIMARY KEY, pid INTEGER, n INTEGER, req INTEGER NOT NULL,"+
					" CONSTRAINT fk_CHECK_parent FOREIGN KEY (pid) REFERENCES bt_parent (id),"+
					" CONSTRAINT ck_REFERENCE_n CHECK (n > 0))",
				"INSERT INTO bt_parent (id) VALUES (1)",
				"INSERT INTO bt_child (id, pid, n, req) VALUES (1, 1, 1, 1)",
			)
			_, err := b.db.ExecContext(ctx, "INSERT INTO bt_child (id, pid, n) VALUES (2, 1, 1)")
			if !liteorm.IsNotNullViolation(err) {
				t.Errorf("omitted NOT NULL column: %v, want a not-null violation", err)
			}
			_, err = b.db.ExecContext(ctx, "INSERT INTO bt_child (id, pid, n, req) VALUES (3, 9, 1, 1)")
			if !liteorm.IsForeignKeyViolation(err) || liteorm.IsCheckViolation(err) {
				t.Errorf("missing parent: %v, want only a foreign-key violation", err)
			}
			_, err = b.db.ExecContext(ctx, "INSERT INTO bt_child (id, pid, n, req) VALUES (4, 1, -1, 1)")
			if !liteorm.IsCheckViolation(err) || liteorm.IsForeignKeyViolation(err) {
				t.Errorf("failed check: %v, want only a check violation", err)
			}
		})
	}
}

// Table names that need quoting wherever they appear, including in the string
// literals of the introspection queries.
type (
	oddDot       struct{}
	oddHyphen    struct{}
	oddSpace     struct{}
	oddQuote     struct{}
	oddBackslash struct{}
)

func (oddDot) name() string       { return "bt_v1.items" }
func (oddHyphen) name() string    { return "bt-audit-log" }
func (oddSpace) name() string     { return "bt audit log" }
func (oddQuote) name() string     { return "bt_o'brien" }
func (oddBackslash) name() string { return `bt_back\slash\` }

type btOdd[N interface{ name() string }] struct {
	ID   int64  `orm:"id,pk"`
	Name string `orm:"name,index"`
}

func (btOdd[N]) TableName() string {
	var n N
	return n.name()
}

// TestOddTableNamesAllBackends: a table whose name holds a dot, a hyphen, a
// space, a quote or a backslash migrates, introspects and stays in sync: a
// second AutoMigrate is a no-op, Diff is empty, and its index is found.
func TestOddTableNamesAllBackends(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			oddTableScenario[oddDot](t, b.db)
			oddTableScenario[oddHyphen](t, b.db)
			oddTableScenario[oddSpace](t, b.db)
			oddTableScenario[oddQuote](t, b.db)
			oddTableScenario[oddBackslash](t, b.db)
		})
	}
}

func oddTableScenario[N interface{ name() string }](t *testing.T, db *liteorm.DB) {
	t.Helper()
	ctx := context.Background()
	table := btOdd[N]{}.TableName()
	drop := "DROP TABLE IF EXISTS " + string(db.Dialect().QuoteIdent(nil, table))
	execAll(t, db, drop)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, drop) })
	for i := range 2 {
		if err := orm.AutoMigrate[btOdd[N]](ctx, db); err != nil {
			t.Fatalf("%q: AutoMigrate #%d: %v", table, i+1, err)
		}
	}
	if ch, err := orm.Diff[btOdd[N]](ctx, db); err != nil || !ch.Empty() {
		t.Errorf("%q: Diff = %+v, %v; want empty", table, ch, err)
	}
	cols, err := orm.IntrospectColumnsFull(ctx, db, table)
	if err != nil || len(cols) != 2 {
		t.Errorf("%q: IntrospectColumnsFull = %+v, %v; want 2 columns", table, cols, err)
	}
	defs, err := orm.IntrospectIndexes(ctx, db, table)
	if err != nil || len(defs) != 1 {
		t.Errorf("%q: IntrospectIndexes = %+v, %v; want the name index", table, defs, err)
	}
	repo := orm.NewRepo[btOdd[N]](db)
	if err := repo.Create(ctx, &btOdd[N]{ID: 1, Name: "x"}); err != nil {
		t.Fatalf("%q: Create: %v", table, err)
	}
	if got, err := repo.Get(ctx, int64(1)); err != nil || got.Name != "x" {
		t.Errorf("%q: Get = %+v, %v", table, got, err)
	}
}
