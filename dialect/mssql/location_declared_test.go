package mssql_test

import (
	"testing"
	"time"

	"liteorm.org/dialect/mssql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type localTick struct {
	ID int64     `orm:"id,pk,autoincrement:false"`
	At time.Time `orm:"at,type:datetime"`
}

func (localTick) TableName() string { return "local_ticks" }

// TestWithLocationDeclaredDatetime_Live: a field declared datetime, in a database
// whose zone-less columns hold New York time, stores the wall clock there, and the
// value read back equals the column in a filter.
func TestWithLocationDeclaredDatetime_Live(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	ctx := t.Context()
	db, err := mssql.Open(ctx, liveDSN(t), mssql.WithLocation(ny))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS local_ticks")
		_ = db.Close()
	})
	for _, stmt := range []string{"DROP TABLE IF EXISTS local_ticks", "CREATE TABLE local_ticks (id bigint PRIMARY KEY, at datetime NOT NULL)"} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 23, 2, 30, 0, 123_000_000, time.UTC) // .123 is not a 1/300 s tick
	if err := orm.NewRepo[localTick](db).Create(ctx, &localTick{ID: 1, At: at}); err != nil {
		t.Fatal(err)
	}
	var wall string
	if err := db.QueryRowContext(ctx, "SELECT CONVERT(varchar(23), at, 126) FROM local_ticks").Scan(&wall); err != nil {
		t.Fatal(err)
	}
	if wall != "2026-12-22T21:30:00.123" {
		t.Errorf("stored %q, want the New York wall clock 2026-12-22T21:30:00.123", wall)
	}
	got, err := query.Select[localTick](db).All(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("read %v, %v; want one row", got, err)
	}
	read := got[0].At
	if read.Location() != ny || read.Sub(at).Abs() > 2*time.Millisecond {
		t.Errorf("read %v, want %v in New York", read, at)
	}
	col := query.Col[time.Time]("at")
	for name, c := range map[string]struct {
		p    query.Predicate
		want int64
	}{
		"Eq": {col.Eq(read), 1}, "Ge": {col.Ge(read), 1}, "Le": {col.Le(read), 1}, "Gt": {col.Gt(read), 0}, "Lt": {col.Lt(read), 0},
		"Eq UTC": {col.Eq(read.UTC()), 1},
	} {
		if n, err := query.Select[localTick](db).Filter(c.p).Count(ctx); err != nil || n != c.want {
			t.Errorf("%s(%v) matches %d rows, %v; want %d", name, read, n, err, c.want)
		}
	}
	if n, err := query.Update[localTick](db).Set(col.To(read)).Filter(col.Eq(read)).Exec(ctx); err != nil || n != 1 {
		t.Errorf("update by the value read = %d rows, %v; want 1", n, err)
	}
}
