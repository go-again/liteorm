package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type textStamp struct {
	ID    int64        `orm:"id,pk"`
	At    time.Time    `orm:"at"`
	Ptr   *time.Time   `orm:"ptr"`
	Null  sql.NullTime `orm:"null_at"`
	Tokyo time.Time    `orm:"tokyo,tz:Asia/Tokyo"`
}

func (textStamp) TableName() string { return "text_stamps" }

// TestTextTime_Expressions: a time that an expression returns, whose declared type SQLite
// doesn't tell, is read as the time of the column is, whatever holds it and however the
// session writes and reads times.
func TestTextTime_Expressions(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 3, 4, 5, 6, 7, 800000000, time.UTC)
	for _, params := range []string{"", "?_timezone=Asia/Tokyo", "?_loc=America/New_York", "?_time_format=sqlite", "?_time_format=datetime", "?_time_format=datetime&_timezone=Asia/Tokyo"} {
		t.Run("parameters "+params, func(t *testing.T) {
			db, err := sqlite.Open(ctx, "file:"+filepath.Join(t.TempDir(), "a.db")+params)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := orm.AutoMigrate[textStamp](ctx, db); err != nil {
				t.Fatal(err)
			}
			for i := range 3 {
				v := at.Add(time.Duration(i) * time.Hour)
				row := textStamp{At: v, Ptr: &v, Null: sql.NullTime{Time: v, Valid: true}, Tokyo: v}
				if err := orm.NewRepo[textStamp](db).Create(ctx, &row); err != nil {
					t.Fatal(err)
				}
			}
			stored, err := orm.NewRepo[textStamp](db).Get(ctx, 3) // as the session keeps it, maybe without the fraction
			if err != nil {
				t.Fatal(err)
			}
			check := func(t *testing.T, sess liteorm.Session) {
				last, err := query.Max(ctx, query.Select[textStamp](sess), query.Col[time.Time]("at"))
				if err != nil || !last.Equal(stored.At) || last.Location().String() != stored.At.Location().String() {
					t.Errorf("Max(at) = %v, %v; want %v", last, err, stored.At)
				}
				ptr, err := query.Max(ctx, query.Select[textStamp](sess), query.Col[*time.Time]("ptr"))
				if err != nil || ptr == nil || !ptr.Equal(*stored.Ptr) {
					t.Errorf("Max(ptr) = %v, %v; want %v", ptr, err, stored.Ptr)
				}
				null, err := query.Max(ctx, query.Select[textStamp](sess), query.Col[sql.NullTime]("null_at"))
				if err != nil || !null.Valid || !null.Time.Equal(stored.Null.Time) {
					t.Errorf("Max(null_at) = %v, %v; want %v", null, err, stored.Null)
				}
				wall, err := query.Max(ctx, query.Select[textStamp](sess), query.Col[time.Time]("tokyo"))
				if err != nil || !wall.Equal(stored.Tokyo) {
					t.Errorf("Max(tokyo) = %v, %v; want %v", wall, err, stored.Tokyo)
				}
				none, err := query.Max(ctx, query.Select[textStamp](sess).Where("id > ?", 3), query.Col[*time.Time]("at"))
				if err != nil || none != nil {
					t.Errorf("Max(at) of no rows = %v, %v; want nil", none, err)
				}
				raw, err := query.Raw[struct {
					ID int64     `orm:"id"`
					At time.Time `orm:"at"`
				}](ctx, sess, "SELECT id, coalesce(at, ptr) AS at FROM text_stamps ORDER BY id")
				if err != nil || len(raw) != 3 || !raw[2].At.Equal(stored.At) {
					t.Errorf("Raw rows = %v, %v; want the last at %v", raw, err, stored.At)
				}
			}
			t.Run("pool", func(t *testing.T) { check(t, db) })
			t.Run("transaction", func(t *testing.T) {
				if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { check(t, tx); return nil }); err != nil {
					t.Fatal(err)
				}
			})
			t.Run("pinned", func(t *testing.T) {
				bound, _, release, err := sqlite.PinConn(ctx, db)
				if err != nil {
					t.Fatal(err)
				}
				check(t, bound)
				if err := release(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

// TestTextTime_NotATime: text that holds no time stays an error for a time.Time, and text
// for a string.
func TestTextTime_NotATime(t *testing.T) {
	ctx := context.Background()
	db := openMemory(t)
	if v, err := query.Raw[time.Time](ctx, db, "SELECT 'four o''clock'"); err == nil {
		t.Errorf("a text that is no time = %v, want an error", v)
	}
	v, err := query.Raw[string](ctx, db, "SELECT '2026-03-04 05:06:07'")
	if err != nil || len(v) != 1 || v[0] != "2026-03-04 05:06:07" {
		t.Errorf("a string = %v, %v", v, err)
	}
	at, err := query.Raw[time.Time](ctx, db, "SELECT CURRENT_TIMESTAMP UNION ALL SELECT '2026-03-04 05:06:07 +0200 CEST'")
	if err != nil || len(at) != 2 || time.Since(at[0]).Abs() > time.Hour || !at[1].Equal(time.Date(2026, 3, 4, 3, 6, 7, 0, time.UTC)) {
		t.Errorf("times in text = %v, %v", at, err)
	}
}

// endsContext is a scan destination that ends the context of the rows it is read from.
type endsContext struct{ cancel context.CancelFunc }

func (e endsContext) Scan(any) error {
	e.cancel()
	time.Sleep(20 * time.Millisecond) // database/sql waits for the scan to close the rows
	return nil
}

// TestTextTime_ContextEnds: the context's error is what a read returns that ends between
// the first look at a time in text and the second.
func TestTextTime_ContextEnds(t *testing.T) {
	db, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows, err := db.QueryContext(ctx, "SELECT 1, COALESCE('2024-01-02 03:04:05', NULL)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	var at time.Time
	if err := rows.Scan(endsContext{cancel}, &at); !errors.Is(err, context.Canceled) {
		t.Errorf("Scan = %v; want the context's error", err)
	}
}
