package conformance_test

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/gen"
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
	want := []float64{16777216, 123456.79, 3.4028235e38, 0.1, -1.1754944e-38}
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

		f, null, id := query.Col[float64]("f"), query.Col[float32]("n"), query.Col[int64]("id")
		for i, v := range want {
			for what, p := range map[string]query.Predicate{"Eq": f.Eq(v), "In": f.In(v, 5), "Eq of a float32": null.Eq(float32(v))} {
				ids, err := query.Pluck(ctx, query.Select[frReading](db).Filter(p), id)
				if err != nil || !slices.Equal(ids, []int64{int64(i + 1)}) {
					t.Errorf("%s of %v finds %v, %v; want row %d", what, v, ids, err, i+1)
				}
			}
		}
		if n, err := query.Select[frReading](db).Filter(f.Gt(0.1), f.Lt(1)).Count(ctx); err != nil || n != 0 {
			t.Errorf("%d rows are above 0.1, %v", n, err)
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

// TestGeneratedFloat: the model of a table with a FLOAT column says so, and its numbers
// compare equal to what is stored.
func TestGeneratedFloat(t *testing.T) {
	type row struct {
		ID int64   `orm:"id,pk,noauto"`
		A  float64 `orm:"a,type:float,notnull"`
		B  float64 `db:"b" gorm:"type:float(7,2);not null"`
		C  float64 `orm:"c,type:float unsigned,notnull"`
		D  float64 `orm:"d,notnull"`
	}
	eachMySQLServer(t, func(t *testing.T, dsn string) {
		ctx := t.Context()
		db := openMySQLServer(t, dsn)
		dropTables(t, db, "fr_gen")
		t.Cleanup(func() { dropTables(t, db, "fr_gen") })
		execAll(t, db, "CREATE TABLE fr_gen (id BIGINT PRIMARY KEY, a FLOAT NOT NULL, b FLOAT(7,2) NOT NULL, c FLOAT UNSIGNED NOT NULL, d FLOAT(53) NOT NULL)")
		models, err := gen.FromDB(ctx, db, "fr_gen")
		if err != nil {
			t.Fatal(err)
		}
		var src bytes.Buffer
		if err := gen.WriteModels(&src, "models", models...); err != nil {
			t.Fatal(err)
		}
		for f := range reflect.TypeFor[row]().Fields() {
			if f.Name == "ID" {
				continue
			}
			if want := f.Name + " float64 `" + string(f.Tag) + "`"; !strings.Contains(strings.Join(strings.Fields(src.String()), " "), want) {
				t.Errorf("the model has no %s:\n%s", want, src.String())
			}
		}
		execAll(t, db, "INSERT INTO fr_gen (id, a, b, c, d) VALUES (1, 0.1, 12345.67, 0.7, 0.1)")
		read, err := query.Select[row](db).From("fr_gen").First(ctx)
		if err != nil || read != (row{1, 0.1, 12345.67, 0.7, 0.1}) {
			t.Fatalf("read %+v, %v", read, err)
		}
		for name, v := range map[string]float64{"a": read.A, "b": read.B, "c": read.C, "d": read.D} {
			if n, err := query.Select[row](db).From("fr_gen").Filter(query.Col[float64](name).Eq(v)).Count(ctx); err != nil || n != 1 {
				t.Errorf("%s = %v finds %d rows, %v", name, v, n, err)
			}
		}
	})
}
