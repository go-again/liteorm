package log

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
)

// unsetNoColor clears NO_COLOR for the test, restoring it afterwards.
func unsetNoColor(t *testing.T) {
	t.Helper()
	t.Setenv("NO_COLOR", "")
	_ = os.Unsetenv("NO_COLOR")
}

// TestLevelInfoHidesStatements: statement logs are emitted at Debug, so an Info
// floor hides them, and an Info record still shows.
func TestLevelInfoHidesStatements(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(&buf, &Options{Level: slog.LevelInfo}))
	logger.Debug(liteorm.MsgQuery, liteorm.AttrSQL, "SELECT 1", liteorm.AttrDur, time.Millisecond)
	if buf.Len() != 0 {
		t.Errorf("Level: Info logged a Debug statement: %q", buf.String())
	}
	logger.Info("ready")
	if !strings.Contains(buf.String(), "ready") {
		t.Errorf("Level: Info dropped an Info record: %q", buf.String())
	}
}

// TestZeroOptionsKeepDefaults: a zero Options behaves like nil — color on and
// the 200ms slow threshold.
func TestZeroOptionsKeepDefaults(t *testing.T) {
	unsetNoColor(t)
	render := func(opts *Options, dur time.Duration) string {
		var buf bytes.Buffer
		_ = NewHandler(&buf, opts).Handle(context.Background(), record(liteorm.MsgQuery,
			slog.String(liteorm.AttrSQL, "SELECT 1"),
			slog.Duration(liteorm.AttrDur, dur),
		))
		return buf.String()
	}
	const yellow = "\033[33m"
	for name, opts := range map[string]*Options{"nil": nil, "zero": {}} {
		if out := render(opts, 300*time.Millisecond); !strings.Contains(out, yellow) {
			t.Errorf("%s options: a 300ms statement is not highlighted as slow: %q", name, out)
		}
		if out := render(opts, 100*time.Millisecond); strings.Contains(out, yellow) || !strings.Contains(out, "\033[") {
			t.Errorf("%s options: a 100ms statement should be colored but not slow: %q", name, out)
		}
	}
}

// TestStatementLineAttrs: attributes added with Logger.With, and record
// attributes the handler does not render itself, are appended to a statement
// line as key=value.
func TestStatementLineAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(&buf, nil)).With("req", "42")
	logger.Debug(liteorm.MsgQuery, liteorm.AttrSQL, "SELECT 1", liteorm.AttrDur, time.Millisecond, "tenant", "acme")
	out := buf.String()
	for _, want := range []string{"SELECT 1", "req=42", "tenant=acme"} {
		if !strings.Contains(out, want) {
			t.Errorf("statement line %q missing %q", out, want)
		}
	}
	if strings.Count(out, "\n") != 1 {
		t.Errorf("statement line should stay one line: %q", out)
	}
}

// TestGroupPrefixesKeys: WithGroup qualifies the keys of later attributes, on
// statement lines and plain lines alike; the statement attributes themselves
// are still recognised.
func TestGroupPrefixesKeys(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(&buf, nil)).With("app", "shop").WithGroup("db").With("pool", "main")
	logger.Debug(liteorm.MsgQuery, liteorm.AttrSQL, "SELECT 1", liteorm.AttrDur, time.Millisecond, "tenant", "acme")
	logger.Info("hello", "k", "v", slog.Group("g", "x", 1))
	out := buf.String()
	for _, want := range []string{"SELECT 1", "app=shop", "db.pool=main", "db.tenant=acme", "db.k=v", "db.g.x=1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
	for _, bad := range []string{"db.app=", "db.sql=", " sql="} {
		if strings.Contains(out, bad) {
			t.Errorf("output %q should not contain %q", out, bad)
		}
	}
	// An empty group name is ignored.
	buf.Reset()
	slog.New(NewHandler(&buf, nil)).WithGroup("").Info("hi", "k", "v")
	if out := buf.String(); !strings.Contains(out, "k=v") || strings.Contains(out, ".k=v") {
		t.Errorf("empty group should leave keys bare: %q", buf.String())
	}
}

// TestNegativeSlowThresholdDisables: a negative SlowThreshold turns the slow
// highlight off.
func TestNegativeSlowThresholdDisables(t *testing.T) {
	unsetNoColor(t)
	var buf bytes.Buffer
	_ = NewHandler(&buf, &Options{SlowThreshold: -1}).Handle(context.Background(), record(liteorm.MsgQuery,
		slog.String(liteorm.AttrSQL, "SELECT 1"),
		slog.Duration(liteorm.AttrDur, time.Hour),
	))
	if strings.Contains(buf.String(), "\033[33m") {
		t.Errorf("a negative SlowThreshold still highlighted a slow statement: %q", buf.String())
	}
}

// TestLevelVar: a *slog.LevelVar moves the floor at run time.
func TestLevelVar(t *testing.T) {
	var lv slog.LevelVar
	lv.Set(slog.LevelInfo)
	h := NewHandler(nil, &Options{Level: &lv})
	if h.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("LevelVar at Info enabled Debug")
	}
	lv.Set(slog.LevelDebug)
	if !h.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("LevelVar lowered to Debug did not enable Debug")
	}
}

func TestAttrsOutputShape(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(&buf, &Options{NoColor: true, AbsPath: true})).With("req", "42").WithGroup("db")
	logger.Debug(liteorm.MsgQuery, liteorm.AttrSQL, "SELECT 1", liteorm.AttrDur, time.Millisecond, liteorm.AttrCaller, "/app/main.go:9", "tenant", "acme")
	line := strings.TrimSuffix(buf.String(), "\n")
	if want := "1.00ms  SELECT 1 req=42 db.tenant=acme (/app/main.go:9)"; !strings.HasSuffix(line, want) {
		t.Errorf("line = %q, want suffix %q", line, want)
	}
}
