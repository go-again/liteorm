package log_test

import (
	"context"
	"log/slog"
	"os"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/log"
)

// NewHandler renders LiteORM's statement events as one readable line each.
// Install it with liteorm.WithLogger(slog.New(log.NewHandler(os.Stderr, nil)))
// on a backend's Open; here it renders one event, without color, to show the
// line.
func ExampleNewHandler() {
	h := log.NewHandler(os.Stdout, &log.Options{NoColor: true})

	r := slog.NewRecord(time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC), slog.LevelDebug, liteorm.MsgExec, 0)
	r.AddAttrs(
		slog.String(liteorm.AttrSQL, "UPDATE users SET name = ? WHERE id = ?"),
		slog.Any(liteorm.AttrArgs, []any{"Ada", 7}),
		slog.Duration(liteorm.AttrDuration, 1500*time.Microsecond),
		slog.Int64(liteorm.AttrRows, 1),
	)
	_ = h.Handle(context.Background(), r)
	// Output: 15:04:05.000 [liteorm] 1.50ms  UPDATE users SET name = ? WHERE id = ? args=["Ada", 7] rows=1
}
