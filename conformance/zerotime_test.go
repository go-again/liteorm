package conformance_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect/mysql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type appointment struct {
	ID    int64 `orm:"id,pk,autoincrement"`
	At    time.Time
	Maybe sql.NullTime
	Ptr   *time.Time
}

func (appointment) TableName() string { return "zero_appointments" }

// TestZeroTimeAllBackends: the zero time.Time is stored and reads back as the
// zero time on every backend, through a plain field, a sql.NullTime and a
// pointer, and a filter on it finds the row; NULL stays NULL.
func TestZeroTimeAllBackends(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) { zeroTimeRoundTrip(t, b.db) })
	}
}

// TestZeroTimeMySQLOptions: the round trip holds whatever zone the DSN's loc
// names, on either side of UTC, and with arguments interpolated by the driver.
func TestZeroTimeMySQLOptions(t *testing.T) {
	dsn := os.Getenv("LITEORM_MYSQL_DSN")
	if dsn == "" {
		t.Skipf("set LITEORM_MYSQL_DSN to run the %s zero-time scenario", conformance.BackendMySQL)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	for _, opt := range []string{"loc=Asia%2FTokyo", "loc=America%2FNew_York", "interpolateParams=true"} {
		t.Run(opt, func(t *testing.T) {
			db, err := mysql.Open(t.Context(), dsn+sep+opt)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			zeroTimeRoundTrip(t, db)
		})
	}
}

func zeroTimeRoundTrip(t *testing.T, db *liteorm.DB) {
	t.Helper()
	ctx := context.Background()
	execAll(t, db, "DROP TABLE IF EXISTS zero_appointments")
	if err := orm.AutoMigrate[appointment](ctx, db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS zero_appointments") })
	repo := orm.NewRepo[appointment](db)
	zero := appointment{Maybe: sql.NullTime{Valid: true}, Ptr: new(time.Time)}
	set := appointment{At: time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)}
	for _, a := range []*appointment{&zero, &set} {
		if err := repo.Create(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := query.NewRepo[appointment](db).InsertMany(ctx, []appointment{{}, {}}); err != nil {
		t.Fatalf("InsertMany: %v", err)
	}

	got, err := repo.Get(ctx, zero.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.At.IsZero() || !got.Maybe.Valid || !got.Maybe.Time.IsZero() || got.Ptr == nil || !got.Ptr.IsZero() {
		t.Errorf("read back At %v, Maybe %+v, Ptr %v; want the zero time in each", got.At, got.Maybe, got.Ptr)
	}
	if got, err = repo.Get(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	if !got.At.Equal(set.At) || got.Maybe.Valid || got.Ptr != nil {
		t.Errorf("read back %+v, want At %v and two NULLs", got, set.At)
	}
	n, err := query.Select[appointment](db).Filter(query.Col[time.Time]("at").Eq(time.Time{})).Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("a filter on the zero time matches %d rows, want 3", n)
	}
}
