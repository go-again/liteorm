package typedarg

import (
	"database/sql"
	"testing"
	"time"
)

func TestMarkWallClock(t *testing.T) {
	ny := time.FixedZone("EST", -5*3600)
	at := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	wall := time.Date(2026, 1, 1, 22, 4, 5, 6, time.UTC)
	for name, v := range map[string]any{"time": at, "pointer": &at, "NullTime": sql.NullTime{Time: at, Valid: true}} {
		got := MarkWallClock(DateTime, ny, v)
		m, ok := got.(Arg)
		if !ok || m.Kind != DateTime || !m.V.(time.Time).Equal(at) {
			t.Errorf("%s: %#v, want the same instant, marked", name, got)
		}
		if w, ok := WallClockOf(got); !ok || !w.Equal(wall) {
			t.Errorf("%s: wall clock %v, %v; want %v", name, w, ok, wall)
		}
	}
	if w, ok := WallClockOf(MarkWallClock(None, ny, time.Time{})); !ok || !w.IsZero() {
		t.Errorf("zero time: wall clock %v, %v; want it unchanged", w, ok)
	}
	for name, v := range map[string]any{"NULL": nil, "invalid Null": sql.NullTime{}, "nil pointer": (*time.Time)(nil), "string": "x"} {
		if got := MarkWallClock(None, ny, v); got != v {
			t.Errorf("%s: %#v, want it unchanged", name, got)
		}
	}
	if got := MarkWallClock(VarChar, ny, "x"); got != (Arg{Kind: VarChar, V: "x"}) {
		t.Errorf("a string of a marked column: %#v", got)
	}
	for _, a := range []any{at, Arg{Kind: DateTime, V: at}} {
		if _, ok := WallClockOf(a); ok {
			t.Errorf("%#v counts as a wall clock", a)
		}
	}
}
