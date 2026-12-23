package conformance_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type dbEvent struct {
	ID    int64     `orm:"id,pk,noauto"`
	At    time.Time `orm:"at,type:datetime"`
	Small time.Time `orm:"small,type:smalldatetime"`
}

func (dbEvent) TableName() string { return "db_events" }

// dbPlainEvent maps the same table without declaring the column types.
type dbPlainEvent struct {
	ID int64     `orm:"id,pk,noauto"`
	At time.Time `orm:"at"`
}

func (dbPlainEvent) TableName() string { return "db_events" }

const dbEventsDDL = "CREATE TABLE db_events (id BIGINT PRIMARY KEY, at DATETIME NOT NULL UNIQUE, small SMALLDATETIME NOT NULL DEFAULT '2026-01-01')"

// TestMSSQLDatetimeReadBackMatches: a value read from a DATETIME column, whose
// precision is 1/300 s, equals the column again in every comparison when the
// field declares the type.
func TestMSSQLDatetimeReadBackMatches(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS db_events", dbEventsDDL,
		"INSERT INTO db_events (id, at, small) VALUES (1, '2026-12-22T10:00:00.120', '2026-12-22T10:00:00'), (2, '2026-12-22T10:00:00.123', '2026-12-22T10:01:00'), (3, '2026-12-22T10:00:00.127', '2026-12-22T10:02:00')")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS db_events") })
	id, at, small := query.Col[int64]("id"), query.Col[time.Time]("at"), query.Col[time.Time]("small")
	rows, err := query.Select[dbEvent](db).OrderBy(query.Asc(id)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(p query.Predicate) string {
		t.Helper()
		got, err := query.Pluck(ctx, query.Select[dbEvent](db).Filter(p).OrderBy(query.Asc(id)), id)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(got)
	}
	want := []struct{ eq, ne, gt, ge, lt, le string }{
		{"[1]", "[2 3]", "[2 3]", "[1 2 3]", "[]", "[1]"},
		{"[2]", "[1 3]", "[3]", "[2 3]", "[1]", "[1 2]"},
		{"[3]", "[1 2]", "[]", "[3]", "[1 2]", "[1 2 3]"},
	}
	for i, r := range rows {
		for name, col := range map[string]struct {
			c query.Column[time.Time]
			v time.Time
		}{"datetime": {at, r.At}, "smalldatetime": {small, r.Small}} {
			for op, c := range map[string]struct {
				p    query.Predicate
				want string
			}{
				"Eq": {col.c.Eq(col.v), want[i].eq}, "Ne": {col.c.Ne(col.v), want[i].ne}, "Gt": {col.c.Gt(col.v), want[i].gt},
				"Ge": {col.c.Ge(col.v), want[i].ge}, "Lt": {col.c.Lt(col.v), want[i].lt}, "Le": {col.c.Le(col.v), want[i].le},
				"In": {col.c.In(col.v), want[i].eq}, "in another zone": {col.c.Eq(col.v.In(time.FixedZone("plus2", 7200))), want[i].eq},
			} {
				if got := ids(c.p); got != c.want {
					t.Errorf("%s row %d (%s): %s = %s, want %s", name, r.ID, col.v.Format("15:04:05.000"), op, got, c.want)
				}
			}
		}
	}

	// Paging after the last value seen returns each row once.
	var seen []int64
	last := time.Time{} // before every row, though DATETIME starts at 1753
	for len(seen) < 6 {
		r, err := query.Select[dbEvent](db).Filter(at.Gt(last)).OrderBy(query.Asc(at)).Limit(1).All(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(r) == 0 {
			break
		}
		seen, last = append(seen, r[0].ID), r[0].At
	}
	if !slices.Equal(seen, []int64{1, 2, 3}) {
		t.Errorf("paging visits %v, want each row once", seen)
	}

	// A raw fragment does not know the column, so it takes the driver's type.
	if n, err := query.Select[dbEvent](db).Where("at = ?", mssqldriver.DateTime1(rows[1].At)).Count(ctx); err != nil || n != 1 {
		t.Errorf("raw fragment with DateTime1 = %d, %v; want 1", n, err)
	}
	if n, err := query.Select[dbPlainEvent](db).Filter(query.Col[mssqldriver.DateTime1]("at").Eq(mssqldriver.DateTime1(rows[1].At))).Count(ctx); err != nil || n != 1 {
		t.Errorf("an undeclared column with DateTime1 = %d, %v; want 1", n, err)
	}
}

// TestMSSQLDatetimeWrites: what each write path stores in a DATETIME column
// equals the Go value it was given, and an upsert finds its conflicting row by
// one.
func TestMSSQLDatetimeWrites(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS db_events", dbEventsDDL)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS db_events") })
	at := func(i int) time.Time { return time.Date(2026, 5, 6, 7, 8, i, 123456789, time.UTC) }
	ev := func(i int) dbEvent { return dbEvent{ID: int64(i), At: at(i), Small: at(i)} }
	repo, q := orm.NewRepo[dbEvent](db), query.NewRepo[dbEvent](db)
	e1, e2, e3, e4, e5 := ev(1), ev(2), ev(3), ev(4), ev(5)
	for name, err := range map[string]error{
		"orm Create":          repo.Create(ctx, &e1),
		"orm CreateInBatches": repo.CreateInBatches(ctx, []*dbEvent{&e2}, 0),
		"query Insert":        q.Insert(ctx, &e3),
		"query InsertMany":    q.InsertMany(ctx, []dbEvent{e4}),
		"orm Save":            repo.Save(ctx, &e5),
	} {
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	col := query.Col[time.Time]("at")
	for i := 1; i <= 5; i++ {
		if got, err := query.Select[dbEvent](db).Filter(col.Eq(at(i))).All(ctx); err != nil || len(got) != 1 || got[0].ID != int64(i) {
			t.Errorf("row %d by the time it was written with = %+v, %v", i, got, err)
		}
	}

	// The conflict target is the DATETIME column: the row read back meets itself.
	stored, err := q.Get(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	again := dbEvent{ID: 2, At: stored.At, Small: at(0).Add(time.Hour)}
	if err := q.Upsert(ctx, &again, query.OnConflict("at").DoUpdate("small")); err != nil {
		t.Errorf("upsert on the stored time: %v", err)
	}
	if err := repo.Upsert(ctx, &again, query.OnConflict("at").DoUpdate("small")); err != nil {
		t.Errorf("orm upsert on the stored time: %v", err)
	}

	// An optimistic delete by the time read.
	if n, err := query.Delete[dbEvent](db).Filter(query.Col[int64]("id").Eq(2), col.Eq(stored.At)).Exec(ctx); err != nil || n != 1 {
		t.Errorf("DELETE by the time read = %d, %v; want 1", n, err)
	}

	// A time DATETIME can't hold is refused, not moved to the nearest one.
	if err := q.Insert(ctx, &dbEvent{ID: 9, Small: at(0)}); err == nil {
		got, _ := q.Get(ctx, 9)
		t.Errorf("the zero time was stored as %v, want an error", got.At)
	}
}

type dbCode struct {
	Code  string `orm:"code,pk,type:varchar(20)"`
	Fixed string `orm:"fixed,type:char(6)"`
	Cyr   string `orm:"cyr,type:varchar(20)"`
	Body  string `gorm:"column:body;type:varchar(max)"`
	Wide  string `orm:"wide,type:nvarchar(20)"`
	Old   string `orm:"old,type:text"`
}

func (dbCode) TableName() string { return "db_codes" }

// TestMSSQLVarcharColumns: strings round-trip through single-byte columns, those
// outside ASCII included, and compare equal to what is stored, whatever the
// column's collation.
func TestMSSQLVarcharColumns(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS db_codes",
		"CREATE TABLE db_codes (code VARCHAR(20) COLLATE SQL_Latin1_General_CP1_CI_AS PRIMARY KEY, fixed CHAR(6) NOT NULL, cyr VARCHAR(20) COLLATE Cyrillic_General_CI_AS NOT NULL, body VARCHAR(MAX) NOT NULL, wide NVARCHAR(20) NOT NULL, old TEXT NOT NULL)")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS db_codes") })
	rows := []dbCode{
		{"a-1", "ab", "plain", strings.Repeat("x", 9000), "Ünï", "old"},
		{"café", "é", "Привет", strings.Repeat("é", 5000), "日本", "é"},
		{"", "", "", "", "", ""},
	}
	repo := query.NewRepo[dbCode](db)
	if err := repo.InsertMany(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for _, want := range rows {
		got, err := repo.Get(ctx, want.Code)
		if err != nil {
			t.Fatalf("Get(%q): %v", want.Code, err)
		}
		got.Fixed = strings.TrimRight(got.Fixed, " ")
		if got != want {
			t.Errorf("read %.80q, want %.80q", fmt.Sprint(got), fmt.Sprint(want))
		}
		for name, p := range map[string]query.Predicate{
			"code Eq":        query.Col[string]("code").Eq(want.Code),
			"code In":        query.Col[string]("code").In(want.Code, "zzz"),
			"char Eq":        query.Col[string]("fixed").Eq(want.Fixed),
			"other codepage": query.Col[string]("cyr").Eq(want.Cyr),
			"long Eq":        query.Col[string]("body").Eq(want.Body),
			"nvarchar Eq":    query.Col[string]("wide").Eq(want.Wide),
		} {
			if n, err := query.Select[dbCode](db).Filter(p).Count(ctx); err != nil || n != 1 {
				t.Errorf("%s of %q = %d, %v; want 1", name, want.Code, n, err)
			}
		}
	}
	for name, p := range map[string]query.Predicate{
		"HasPrefix":       query.Col[string]("code").HasPrefix("caf"),
		"HasPrefix é":     query.Col[string]("code").HasPrefix("café"),
		"Contains":        query.Col[string]("code").Contains("-"),
		"Contains cyr":    query.Col[string]("cyr").Contains("рив"),
		"HasSuffix":       query.Col[string]("code").HasSuffix("1"),
		"Like, text type": query.Col[string]("old").Like("ol%"),
	} {
		if n, err := query.Select[dbCode](db).Filter(p).Count(ctx); err != nil || n != 1 {
			t.Errorf("%s = %d, %v; want 1", name, n, err)
		}
	}
	orows, err := orm.NewRepo[dbCode](db).GetByKeys(ctx, "a-1", "café", "none")
	if err != nil || len(orows) != 2 {
		t.Errorf("GetByKeys = %d rows, %v; want 2", len(orows), err)
	}
}

// TestMSSQLDeclaredParameterTypes reads back, from the server's own statement
// text, the parameter types a declared column's values are sent with.
func TestMSSQLDeclaredParameterTypes(t *testing.T) {
	ctx := context.Background()
	db := openMSSQL(t)
	execAll(t, db, "DROP TABLE IF EXISTS db_codes", "CREATE TABLE db_codes (code VARCHAR(20) PRIMARY KEY, fixed CHAR(6) NOT NULL, cyr VARCHAR(20) NOT NULL, body VARCHAR(MAX) NOT NULL, wide NVARCHAR(20) NOT NULL, old TEXT NOT NULL)")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS db_codes") })
	sent := func(p query.Predicate) string {
		t.Helper()
		if _, err := query.Select[dbCode](db).Project("(SELECT TOP (1) t.text FROM sys.dm_exec_requests r CROSS APPLY sys.dm_exec_sql_text(r.sql_handle) t WHERE r.session_id = @@SPID) AS code").Filter(p).All(ctx); err != nil {
			t.Fatal(err)
		}
		var text string
		err := db.QueryRowContext(ctx, "SELECT TOP (1) t.text FROM sys.dm_exec_query_stats s CROSS APPLY sys.dm_exec_sql_text(s.sql_handle) t WHERE t.text LIKE '(@p1%db_codes%' ORDER BY s.last_execution_time DESC").Scan(&text)
		if err != nil {
			t.Fatal(err)
		}
		decl, _, _ := strings.Cut(text, "SELECT")
		return decl
	}
	for _, c := range []struct {
		p    query.Predicate
		want string
	}{
		{query.Col[string]("code").Eq("abc"), "(@p1 varchar(3))"},
		{query.Col[string]("code").Eq("é"), "(@p1 nvarchar(1))"},
		{query.Col[string]("wide").Eq("abc"), "(@p1 nvarchar(3))"},
	} {
		if got := sent(c.p); got != c.want {
			t.Errorf("sent as %s, want %s", got, c.want)
		}
	}
}
