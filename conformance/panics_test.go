package conformance_test

import (
	"context"
	"database/sql/driver"
	"fmt"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/codec"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// pnText panics when it reads "boom".
type pnText string

func (v *pnText) Scan(src any) error {
	s, ok := src.(string)
	if b, isBytes := src.([]byte); isBytes {
		s, ok = string(b), true
	}
	if s == "boom" {
		panic("scan boom")
	}
	if !ok {
		return fmt.Errorf("a %T", src)
	}
	*v = pnText(s)
	return nil
}

// pnCoded's codec does.
type pnCoded struct{ S string }

func init() {
	codec.Register("pn_coded", codec.Func(
		func(v pnCoded) (string, error) { return v.S, nil },
		func(s string) (pnCoded, error) {
			if s == "boom" {
				panic("decode boom")
			}
			return pnCoded{s}, nil
		}))
}

type pnRow struct {
	ID    int64
	Plain pnText  `orm:"plain,size:20"`
	Ptr   *pnText `orm:"ptr,size:20"`
	Coded pnCoded `orm:"coded,codec:pn_coded,size:20"`
}

func (pnRow) TableName() string { return "pn_rows" }

// recovered runs f and returns what it panicked with, or fails the test when it neither
// returns nor panics in time.
func recovered(t *testing.T, f func()) (v any) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		f()
	}()
	select {
	case v = <-done:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("it hangs")
		return nil
	}
}

// usable checks that db has every connection back and takes a write.
func usable(t *testing.T, db *liteorm.DB, table string) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	for stats, ok := db.Stats(); ok && stats.InUse != 0; stats, _ = db.Stats() {
		if ctx.Err() != nil {
			t.Fatalf("%d connections in use", stats.InUse)
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM "+table+" WHERE id = 0"); err != nil {
		t.Fatalf("a write afterwards: %v", err)
	}
}

// TestScanPanics: a Scanner or a codec that panics on a value ends the read with its panic
// and leaves nothing open.
func TestScanPanics(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "pn_rows")
			t.Cleanup(func() { dropTables(t, b.db, "pn_rows") })
			if err := orm.AutoMigrate[pnRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for _, column := range []string{"plain", "ptr", "coded"} {
				if _, err := b.db.ExecContext(ctx, "DELETE FROM pn_rows"); err != nil {
					t.Fatal(err)
				}
				ok := pnText("ok")
				rows := []*pnRow{{Plain: ok, Ptr: &ok, Coded: pnCoded{"ok"}}, {Plain: ok, Coded: pnCoded{"ok"}}}
				if err := orm.NewRepo[pnRow](b.db).CreateInBatches(ctx, rows, 0); err != nil {
					t.Fatal(err)
				}
				if got, err := orm.NewRepo[pnRow](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx); err != nil ||
					len(got) != 2 || got[0].Plain != ok || got[0].Ptr == nil || *got[0].Ptr != ok || got[1].Ptr != nil || got[1].Coded.S != "ok" {
					t.Fatalf("read %+v, %v", got, err)
				}
				if _, err := b.db.ExecContext(ctx, "UPDATE pn_rows SET "+column+" = 'boom'"); err != nil {
					t.Fatal(err)
				}
				want := "scan boom"
				if column == "coded" {
					want = "decode boom"
				}
				reads := map[string]func(s liteorm.Transactor) error{
					"Find":  func(s liteorm.Transactor) error { _, err := orm.NewRepo[pnRow](s).Find(ctx); return err },
					"First": func(s liteorm.Transactor) error { _, err := orm.NewRepo[pnRow](s).First(ctx); return err },
					"Iter": func(s liteorm.Transactor) error {
						for _, err := range query.Select[pnRow](s).Iter(ctx) {
							return err
						}
						return nil
					},
				}
				if column == "plain" {
					reads["QueryRowContext"] = func(s liteorm.Transactor) error {
						return s.QueryRowContext(ctx, "SELECT plain FROM pn_rows").Scan(new(pnText))
					}
				}
				for name, read := range reads {
					t.Run(column+"/"+name, func(t *testing.T) {
						for where, run := range map[string]func() error{
							"the handle": func() error { return read(b.db) },
							"a transaction": func() error {
								return liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return read(tx) })
							},
							"a pinned one": func() error { return b.db.RunPinned(ctx, func(db *liteorm.DB) error { return read(db) }) },
						} {
							var err error
							if v := recovered(t, func() { err = run() }); v != any(want) {
								t.Errorf("on %s: panic %v, error %v; want the panic %q", where, v, err, want)
							}
							usable(t, b.db, "pn_rows")
						}
					})
				}
			}
		})
	}
}

// pnObserver panics after a statement when it is told to.
type pnObserver struct{ on bool }

func (*pnObserver) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (o *pnObserver) AfterQuery(context.Context, *liteorm.QueryEvent) {
	if o.on {
		o.on = false
		panic("observer boom")
	}
}

// TestObserverPanics: an observer that panics after a query doesn't keep its connection.
func TestObserverPanics(t *testing.T) {
	ctx := context.Background()
	obs := &pnObserver{}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/panics.db", liteorm.WithObserver(obs)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "pn_rows")
			t.Cleanup(func() { dropTables(t, b.db, "pn_rows") })
			if err := orm.AutoMigrate[pnRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			r := orm.NewRepo[pnRow](b.db)
			for name, run := range map[string]func() error{
				"Create": func() error { return r.Create(ctx, &pnRow{Plain: "a", Coded: pnCoded{"a"}}) },
				"Find":   func() error { _, err := r.Find(ctx); return err },
				"Exec":   func() error { _, err := b.db.ExecContext(ctx, "DELETE FROM pn_rows"); return err },
			} {
				var err error
				obs.on = true
				if v := recovered(t, func() { err = run() }); v != any("observer boom") {
					t.Errorf("%s: panic %v, error %v", name, v, err)
				}
				usable(t, b.db, "pn_rows")
			}
		})
	}
}

// pnArg panics as an argument when it is told to.
type pnArg string

func (v pnArg) Value() (driver.Value, error) {
	if v == "boom" {
		panic("value boom")
	}
	return string(v), nil
}

func (v *pnArg) Scan(src any) error { *v = pnArg(fmt.Sprint(src)); return nil }

type pnArgRow struct {
	ID  int64
	Arg pnArg `orm:"arg,size:20"`
}

func (pnArgRow) TableName() string { return "pn_args" }

// TestValuerPanics: a Valuer that panics as an argument doesn't keep the connection.
func TestValuerPanics(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "pn_args")
			t.Cleanup(func() { dropTables(t, b.db, "pn_args") })
			if err := orm.AutoMigrate[pnArgRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			boom := query.Col[pnArg]("arg").Eq("boom")
			raw := "SELECT id FROM pn_args WHERE arg = " + string(b.db.Dialect().AppendPlaceholder(nil, 1))
			for name, run := range map[string]func(s liteorm.Session) error{
				"Create": func(s liteorm.Session) error { return orm.NewRepo[pnArgRow](s).Create(ctx, &pnArgRow{Arg: "boom"}) },
				"Find":   func(s liteorm.Session) error { _, err := orm.NewRepo[pnArgRow](s).Filter(boom).Find(ctx); return err },
				"raw": func(s liteorm.Session) error {
					rows, err := s.QueryContext(ctx, raw, pnArg("boom"))
					if err == nil {
						err = rows.Close()
					}
					return err
				},
				"Exec": func(s liteorm.Session) error { _, err := query.Delete[pnArgRow](s).Filter(boom).Exec(ctx); return err },
			} {
				t.Run(name, func(t *testing.T) {
					for where, on := range map[string]func() error{
						"the handle": func() error { return run(b.db) },
						"a transaction": func() error {
							return liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error { return run(tx) })
						},
						"a pinned one": func() error { return b.db.RunPinned(ctx, func(db *liteorm.DB) error { return run(db) }) },
					} {
						t.Run(where, func(t *testing.T) {
							var err error
							if v := recovered(t, func() { err = on() }); v != any("value boom") {
								t.Errorf("panic %v, error %v", v, err)
							}
							usable(t, b.db, "pn_args")
						})
					}
				})
			}
		})
	}
}
