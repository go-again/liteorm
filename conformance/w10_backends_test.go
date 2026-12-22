package conformance_test

import (
	"bytes"
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mysql"
	"liteorm.org/orm"
)

// openMySQL opens LITEORM_MYSQL_DSN, skipping the test when it is unset.
func openMySQL(t *testing.T) *liteorm.DB {
	t.Helper()
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL scenario")
	}
	db, err := mysql.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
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
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MYSQL_DSN to run the MySQL scenario")
	}
	ctx := context.Background()
	dsn = strings.NewReplacer("parseTime=true", "parseTime=false").Replace(dsn)
	if !strings.Contains(dsn, "parseTime=false") {
		if strings.Contains(dsn, "?") {
			dsn += "&parseTime=false"
		} else {
			dsn += "?parseTime=false"
		}
	}
	db, err := mysql.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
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
	ctx := context.Background()
	db := openMySQL(t)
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
