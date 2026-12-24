package liteorm

import (
	"context"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// TestWithClock: a DB reads the clock it was opened with, as it is, and so do a
// transaction, a savepoint nested in it and a pinned handle. Without one, or with
// a nil one, the time is the current one in UTC.
func TestWithClock(t *testing.T) {
	ctx := context.Background()
	want := time.Date(2024, 6, 1, 12, 0, 0, 0, time.FixedZone("CEST", 2*60*60))
	clock := WithClock(func() time.Time { return want })

	db := New(&recConn{}, sqlgen.SQLite, clock)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if db.Now() != want || tx.Now() != want || sp.Now() != want {
		t.Errorf("DB %v, transaction %v, savepoint %v, want %v", db.Now(), tx.Now(), sp.Now(), want)
	}
	if err := New(&pinConn{}, sqlgen.SQLite, clock).RunPinned(ctx, func(p *DB) error {
		if p.Now() != want {
			t.Errorf("pinned handle %v, want %v", p.Now(), want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for name, db := range map[string]*DB{
		"no clock":  New(&recConn{}, sqlgen.SQLite),
		"nil clock": New(&recConn{}, sqlgen.SQLite, clock, WithClock(nil)),
	} {
		if got := db.Now(); got.Location() != time.UTC || time.Since(got).Abs() > time.Minute {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestClockIsNotForTiming: an observer sees when a statement ran by the real clock.
func TestClockIsNotForTiming(t *testing.T) {
	var start time.Time
	db := New(&recConn{}, sqlgen.SQLite, WithClock(func() time.Time { return time.Time{} }),
		WithObserver(startObserver{&start}))
	if _, err := db.ExecContext(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start).Abs() > time.Minute {
		t.Errorf("the statement started at %v", start)
	}
}

type startObserver struct{ start *time.Time }

func (o startObserver) BeforeQuery(ctx context.Context, ev *QueryEvent) context.Context {
	*o.start = ev.Start
	return ctx
}

func (startObserver) AfterQuery(context.Context, *QueryEvent) {}
