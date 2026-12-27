package conformance_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type frReading struct {
	ID   int64    `orm:"id,pk,noauto"`
	F    float64  `orm:"f,type:float"`
	Null *float32 `orm:"n,type:float"`
}

func (frReading) TableName() string { return "fr_readings" }

// TestFloatReads reads a FLOAT column of MySQL and MariaDB as the number it holds, also in a
// query without arguments, whose result the server writes with six digits. Saving what was
// read therefore changes nothing.
func TestFloatReads(t *testing.T) {
	want := []float64{16777216, 123456.79, 3.1234567e38, 0.1, -1.1754944e-38}
	eachMySQLServer(t, func(t *testing.T, dsn string) {
		ctx := t.Context()
		db := openMySQLServer(t, dsn)
		exec := func(text string, args ...any) {
			t.Helper()
			if _, err := db.Exec(ctx, text, args...); err != nil {
				t.Fatal(err)
			}
		}
		exec("DROP TABLE IF EXISTS fr_readings")
		exec("CREATE TABLE fr_readings (id BIGINT PRIMARY KEY, f FLOAT NOT NULL, n FLOAT)")
		t.Cleanup(func() {
			if _, err := db.Exec(context.Background(), "DROP TABLE fr_readings"); err != nil {
				t.Error(err)
			}
		})
		for i, f := range want {
			exec("INSERT INTO fr_readings (id, f, n) VALUES (?, ?, ?)", i+1, float32(f), float32(f))
		}
		stored := func() []string {
			t.Helper()
			// A DOUBLE has the digits to tell one FLOAT from the next.
			out, err := query.Raw[string](ctx, db, "SELECT CONCAT(CAST(f AS DECIMAL(65,30)), ' ', f * 1e0, ' ', n * 1e0) FROM fr_readings ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		before := stored()

		check := func(what string, rows []frReading, err error) {
			t.Helper()
			if err != nil || len(rows) != len(want) {
				t.Errorf("%s: %d rows, %v", what, len(rows), err)
				return
			}
			for i, r := range rows {
				if float32(r.F) != float32(want[i]) || r.Null == nil || *r.Null != float32(want[i]) {
					t.Errorf("%s: row %d is %v and %v, want %v", what, i, r.F, r.Null, want[i])
				}
			}
		}
		read := func(what string, s liteorm.Session) {
			t.Helper()
			for range 2 {
				rows, err := orm.NewRepo[frReading](s).OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
				check(what+", orm", rows, err)
				rows2, err := query.Raw[frReading](ctx, s, "/* all */ SELECT * FROM fr_readings ORDER BY id")
				check(what+", Raw", rows2, err)
			}
		}
		read("the pool", db)
		if err := liteorm.Transaction(ctx, db, func(tx *liteorm.Tx) error {
			read("a transaction", tx)
			return liteorm.Transaction(ctx, tx, func(tx *liteorm.Tx) error { read("a savepoint", tx); return nil })
		}); err != nil {
			t.Error(err)
		}
		if err := db.RunPinned(ctx, func(c *liteorm.DB) error {
			read("a pinned connection", c)
			// Rows that aren't read to their end leave a connection that works.
			for r, err := range query.Select[frReading](c).Iter(ctx) {
				if err != nil {
					return err
				}
				if r.F != 0 {
					break
				}
			}
			read("a pinned connection after a partial read", c)
			return nil
		}); err != nil {
			t.Error(err)
		}

		all, err := orm.NewRepo[frReading](db).Find(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			if err := errors.Join(orm.NewRepo[frReading](db).Save(ctx, &r), query.NewRepo[frReading](db).Update(ctx, &r)); err != nil {
				t.Error(err)
			}
		}
		if after := stored(); !slices.Equal(after, before) {
			t.Errorf("saving what was read changed the rows:\n got %q\nwant %q", after, before)
		}
	})
}
