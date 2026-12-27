package sqlite_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"testing"
	"time"

	gosqlite "gosqlite.org"
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// timeValuer is a program's own type that binds as a time.
type timeValuer struct{ t time.Time }

func (v timeValuer) Value() (driver.Value, error) { return v.t, nil }

type remoteStamped struct {
	ID        int64      `orm:"id,pk"`
	At        time.Time  `orm:"at"`
	Maybe     *time.Time `orm:"maybe"`
	Null      sql.NullTime
	Generic   sql.Null[time.Time]
	Wall      time.Time `orm:"wall,tz:Europe/Berlin"`
	Doc       time.Time `orm:"doc,codec:json"`
	Secs      time.Time `orm:"secs,codec:unixtime"`
	CreatedAt time.Time `orm:"created_at,autocreatetime"`
}

func (remoteStamped) TableName() string { return "remote_stamped" }

// openSameFile opens one database file locally and as a server's.
func openSameFile(t *testing.T) (local, remote *liteorm.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "same.db")
	local, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	sdb, _, err := remotefake.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	remote = sqlite.WrapDB(sdb)
	t.Cleanup(func() { _ = remote.Close() })
	return local, remote
}

// remoteTimes are times of every kind a program may bind, in ascending order.
var remoteTimes = []time.Time{
	{},
	time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC),
	time.Date(987, 6, 5, 4, 3, 2, 0, time.UTC),
	time.Date(1969, 12, 31, 23, 59, 59, 999999999, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 50_000_000, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 500_000_000, time.UTC),
	time.Date(2026, 1, 2, 3, 4, 5, 550_000_000, time.UTC),
	time.Date(2026, 1, 2, 5, 4, 6, 0, time.FixedZone("CEST", 2*3600)),
	time.Date(2026, 1, 1, 21, 34, 7, 123456789, time.FixedZone("", -(5*3600+30*60))),
	time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC),
}

// TestRemote_TimesAsLocal: whatever holds a time, a remote session writes the text that a
// local one writes, in and outside a transaction, so the order, a comparison and equality
// with the rows of either are right.
func TestRemote_TimesAsLocal(t *testing.T) {
	ctx := context.Background()
	local, remote := openSameFile(t)
	execAllSQLite(t, local, "CREATE TABLE bound (form TEXT, n INTEGER, via TEXT, v)", "CREATE TABLE moments (n INTEGER, via TEXT, at TIMESTAMP)")
	forms := map[string]func(time.Time) any{
		"time":             func(t time.Time) any { return t },
		"pointer":          func(t time.Time) any { return &t },
		"pointer, twice":   func(t time.Time) any { p := &t; return &p },
		"pointer to any":   func(t time.Time) any { var a any = t; return &a },
		"NullTime":         func(t time.Time) any { return sql.NullTime{Time: t, Valid: true} },
		"Null":             func(t time.Time) any { return sql.Null[time.Time]{V: t, Valid: true} },
		"pointer to Null":  func(t time.Time) any { return &sql.Null[time.Time]{V: t, Valid: true} },
		"Valuer":           func(t time.Time) any { return timeValuer{t} },
		"pointer Valuer":   func(t time.Time) any { return &timeValuer{t} },
		"nil":              func(time.Time) any { return (*time.Time)(nil) },
		"invalid NullTime": func(t time.Time) any { return sql.NullTime{Time: t} },
	}
	const insert = "INSERT INTO bound VALUES (?, ?, ?, ?)"
	each := func(t *testing.T, sess liteorm.Session, via string) {
		t.Helper()
		for i, at := range remoteTimes {
			for form, f := range forms {
				if _, err := sess.ExecContext(ctx, insert, form, i, via, f(at)); err != nil {
					t.Fatalf("%s, %s of %v: %v", via, form, at, err)
				}
			}
			if _, err := sess.ExecContext(ctx, "INSERT INTO bound VALUES ('named', :n, :via, :at)", sql.Named("n", i), sql.Named("via", via), sql.Named("at", &at)); err != nil {
				t.Fatal(err)
			}
			if _, err := sess.ExecContext(ctx, "INSERT INTO moments VALUES (?, ?, ?)", i, via, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	each(t, local, "local")
	each(t, remote, "remote")
	if err := liteorm.Transaction(ctx, remote, func(tx *liteorm.BoundTx) error {
		return liteorm.Transaction(ctx, tx, func(tx *liteorm.BoundTx) error { each(t, tx, "tx"); return nil })
	}); err != nil {
		t.Fatal(err)
	}
	if err := remote.RunPinned(ctx, func(p *liteorm.DB) error {
		return liteorm.Transaction(ctx, p, func(tx *liteorm.BoundTx) error { each(t, tx, "pinned"); return nil })
	}); err != nil {
		t.Fatal(err)
	}
	differ, err := query.Raw[string](ctx, local, `SELECT r.via || ', ' || r.form || ': ' || coalesce(r.v, 'NULL') || ' is not ' || coalesce(l.v, 'NULL')
		FROM bound r JOIN bound l ON l.via = 'local' AND l.form = r.form AND l.n = r.n WHERE r.v IS NOT l.v OR typeof(r.v) <> typeof(l.v)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range differ {
		t.Error(d)
	}
	if n, err := query.Raw[int64](ctx, local, "SELECT count(*) FROM bound"); err != nil || n[0] != int64(4*len(remoteTimes)*(len(forms)+1)) {
		t.Errorf("%v rows, %v", n, err)
	}

	for name, sess := range map[string]liteorm.Session{"local": local, "remote": remote} {
		if order, err := query.Raw[int64](ctx, sess, "SELECT n FROM moments ORDER BY at, n"); err != nil || len(order) != 4*len(remoteTimes) {
			t.Errorf("%s: %v, %v", name, order, err)
		} else {
			for i, n := range order {
				if n != int64(i/4) {
					t.Errorf("%s: the order is %v", name, order)
					break
				}
			}
		}
		for i, at := range remoteTimes {
			for op, want := range map[string]int{"=": 4, "<": 4 * i, "<=": 4 * (i + 1), "IN": 4} {
				got, err := query.Raw[int64](ctx, sess, "SELECT count(*) FROM moments WHERE at "+op+" (?)", at)
				if err != nil || got[0] != int64(want) {
					t.Errorf("%s: at %s %v: %v rows, %v; want %d", name, op, at, got, err, want)
				}
			}
			back, err := query.Raw[time.Time](ctx, sess, "SELECT at FROM moments WHERE n = ?", i)
			if err != nil || len(back) != 4 {
				t.Fatalf("%s: %v, %v", name, back, err)
			}
			for _, b := range back {
				if !b.Equal(at) || b.IsZero() != at.IsZero() {
					t.Errorf("%s: %v reads back as %v", name, at, b)
				}
			}
		}
	}
	for _, year := range []int{-1, 10000} {
		at := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
		for _, a := range []any{at, &at, forms["pointer, twice"](at)} {
			_, lerr := local.ExecContext(ctx, insert, "", 0, "", a)
			_, rerr := remote.ExecContext(ctx, insert, "", 0, "", a)
			if lerr == nil || rerr == nil || lerr.Error() != rerr.Error() {
				t.Errorf("a time in the year %d: %v locally, %v remotely", year, lerr, rerr)
			}
		}
	}
}

// TestRemote_ModelTimesAsLocal: the fields of a model with times, those of codecs included,
// are stored as a local session stores them, and a row of one is found through the other.
func TestRemote_ModelTimesAsLocal(t *testing.T) {
	ctx := context.Background()
	local, remote := openSameFile(t)
	if err := orm.AutoMigrate[remoteStamped](ctx, remote); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 5, 4, 5, 500_000_000, time.FixedZone("CEST", 2*3600))
	row := func(id int64) *remoteStamped {
		return &remoteStamped{ID: id, At: at, Maybe: &at, Null: sql.NullTime{Time: at, Valid: true}, Generic: sql.Null[time.Time]{V: at, Valid: true}, Wall: at, Doc: at, Secs: at, CreatedAt: at}
	}
	if err := orm.NewRepo[remoteStamped](local).Create(ctx, row(1)); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[remoteStamped](remote).Create(ctx, row(2)); err != nil {
		t.Fatal(err)
	}
	cols := []string{"at", "maybe", "null", "generic", "wall", "doc", "secs", "created_at"}
	for _, c := range cols {
		n, err := query.Raw[int64](ctx, local, `SELECT count(DISTINCT "`+c+`") FROM remote_stamped WHERE "`+c+`" IS NOT NULL`)
		if err != nil || n[0] != 1 {
			vals, _ := query.Raw[string](ctx, local, `SELECT "`+c+`" || '' FROM remote_stamped`)
			t.Errorf("%s: %v, %v", c, vals, err)
		}
	}
	for name, sess := range map[string]liteorm.Session{"local": local, "remote": remote} {
		got, err := query.Select[remoteStamped](sess).Filter(query.Col[time.Time]("at").In(at, time.Now()), query.Col[*time.Time]("maybe").Eq(&at)).All(ctx)
		if err != nil || len(got) != 2 {
			t.Errorf("%s: %d rows, %v; want both", name, len(got), err)
		}
		for _, g := range got {
			if !g.At.Equal(at) || !g.Maybe.Equal(at) || !g.Null.Time.Equal(at) || !g.Generic.V.Equal(at) || !g.Wall.Equal(at) || !g.Doc.Equal(at) || !g.CreatedAt.Equal(at) {
				t.Errorf("%s: read %+v", name, g)
			}
		}
	}
}

// TestRemote_LocalPoolKeepsItsTimes: a pool of a local driver wrapped as a remote session
// writes times as its own parameters say.
func TestRemote_LocalPoolKeepsItsTimes(t *testing.T) {
	ctx := context.Background()
	pool, err := sql.Open(gosqlite.DriverName, "file:"+filepath.Join(t.TempDir(), "own.db")+"?_time_integer_format=unix&_time_format=sqlite")
	if err != nil {
		t.Fatal(err)
	}
	db := sqlite.WrapDB(pool)
	defer func() { _ = db.Close() }()
	execAllSQLite(t, db, "CREATE TABLE own (at)")
	insert := func(s liteorm.Session) error {
		_, err := s.ExecContext(ctx, "INSERT INTO own VALUES (?)", time.Unix(1700000000, 0))
		return err
	}
	if err := insert(db); err != nil {
		t.Fatal(err)
	}
	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return insert(tx) }); err != nil {
		t.Fatal(err)
	}
	if n, err := query.Raw[int64](ctx, db, "SELECT count(*) FROM own WHERE at = 1700000000 AND typeof(at) = 'integer'"); err != nil || n[0] != 2 {
		t.Errorf("%v times as the pool writes them, %v; want 2", n, err)
	}
}

// TestRemote_TransactionFirst: the first use of a session may be a transaction, also on a
// pool of one connection.
func TestRemote_TransactionFirst(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "first.db")
	sdb, _, err := remotefake.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	sdb.SetMaxOpenConns(1)
	db := sqlite.WrapDB(sdb)
	defer func() { _ = db.Close() }()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		if got, err := query.Raw[string](ctx, tx, "SELECT ?", at); err != nil || got[0] != at.String() {
			t.Errorf("bound as %v, %v; want %s", got, err, at)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
