package sqladapter

import (
	"database/sql"
	"testing"
	"time"

	"liteorm.org/internal/typedarg"
)

// WallClockText writes a marked time as it reads in its zone, and RewriteTimes
// leaves one alone.
func TestWallClockText(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 500, time.UTC)
	mark := typedarg.MarkWallClock(typedarg.None, time.FixedZone("", 2*3600), at)
	args := []any{1, mark, at}
	got := UTCTimes(WallClockText(args))
	if got[0] != 1 || got[1] != "2026-01-02 05:04:05.0000005" || got[2] != at {
		t.Errorf("args = %#v", got)
	}
	if args[1] != mark {
		t.Error("WallClockText modified its input")
	}
	plain := []any{1, at}
	if out := WallClockText(plain); &out[0] != &plain[0] {
		t.Error("WallClockText copied args without a mark")
	}
	if out := UTCTimes([]any{mark}); out[0] != mark {
		t.Errorf("UTCTimes changed a wall clock: %#v", out[0])
	}
	if !KeepMarks(mark.(typedarg.Arg)) || KeepMarks(sql.NullTime{}) {
		t.Error("KeepMarks keeps something else than a marked argument")
	}
}
