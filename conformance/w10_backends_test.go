package conformance_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect/mysql"
	"liteorm.org/orm"
)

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
