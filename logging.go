package liteorm

import (
	"context"
	"fmt"
	"log/slog"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Statement logging. liteorm logs every executed SQL statement, and every begin,
// commit and rollback of a transaction, through the configured *slog.Logger at
// debug level, so logging is off unless the logger is enabled for slog.LevelDebug. Each event carries the SQL, the bind args (or
// their count), the elapsed time, rows affected (for Exec), the originating Go
// source location, and the error if any — enough to trace any statement back to
// the line of Go that issued it. Pair it with the colored/plain handler in
// liteorm.org/log for human-readable development output, or any slog handler
// (JSON, text, OpenTelemetry bridge) for structured logs.

// Statement-event message strings and attribute keys. A custom slog.Handler can
// match on these to format liteorm's statement logs specially. QueryOp.Message
// maps an observer event's Op to its message string.
const (
	MsgQuery = "liteorm.query" // a Query (SELECT / RETURNING) event
	MsgExec  = "liteorm.exec"  // an Exec (INSERT/UPDATE/DELETE/DDL) event

	MsgBegin    = "liteorm.begin"    // the start of a transaction or savepoint
	MsgCommit   = "liteorm.commit"   // the commit of a transaction or release of a savepoint
	MsgRollback = "liteorm.rollback" // the rollback of a transaction or to a savepoint

	AttrSQL      = "sql"    // the SQL text, with the dialect's placeholders
	AttrArgs     = "args"   // the bind args ([]any) or, when redacted, their count (int)
	AttrDuration = "dur"    // time.Duration the statement took
	AttrRows     = "rows"   // int64 rows affected (Exec only; absent for queries)
	AttrCaller   = "caller" // "file:line" of the Go code that issued the statement
	AttrError    = "err"    // the error, if the statement failed
)

// logStmt emits a statement event. The caller has already confirmed the logger
// is debug-enabled, so the source-location walk only runs when something will
// consume it. dur is the already-measured statement duration (the observer layer
// times it once and passes it here, so it is not recomputed).
func logStmt(ctx context.Context, log *slog.Logger, msg, query string, args []any, logArgs bool, dur time.Duration, rows int64, err error) {
	attrs := make([]slog.Attr, 0, 6)
	attrs = append(attrs, slog.String(AttrSQL, query), slog.Duration(AttrDuration, dur))
	if logArgs {
		attrs = append(attrs, slog.Any(AttrArgs, capArgs(args)))
	} else {
		attrs = append(attrs, slog.Int(AttrArgs, len(args)))
	}
	if rows >= 0 {
		attrs = append(attrs, slog.Int64(AttrRows, rows))
	}
	if c := caller(); c != "" {
		attrs = append(attrs, slog.String(AttrCaller, c))
	}
	if err != nil {
		attrs = append(attrs, slog.Any(AttrError, err))
	}
	log.LogAttrs(ctx, slog.LevelDebug, msg, attrs...)
}

// maxLoggedArg bounds how much of a single bind argument is rendered in a
// statement log. A []byte longer than this is replaced with a "<N bytes>"
// summary and a string longer than this is truncated with a "…(N bytes)" marker,
// so logging a statement that binds a multi-megabyte blob or text never dumps the
// whole payload into the log (or renders binary as escaped text). Large-object
// content is never affected — an orm.LOB binds an id, not bytes. Note an over-cap
// []byte becomes the summary string in the logged args, so a handler that
// type-switches on AttrArgs should not assume blob elements stay []byte.
const maxLoggedArg = 256

// capArgs returns args with any oversized []byte/string bounded for logging,
// allocating a new slice only when something was actually capped (the common case
// — small args — is returned unchanged with no allocation).
func capArgs(args []any) []any {
	var out []any
	for i, v := range args {
		if c, capped := capArg(v); capped {
			if out == nil {
				out = make([]any, len(args))
				copy(out, args)
			}
			out[i] = c
		}
	}
	if out == nil {
		return args
	}
	return out
}

// capArg bounds one bind argument for logging, returning the value unchanged when
// it is small. Only []byte and string can be unbounded; every other type is left
// as-is. A string is truncated on a UTF-8 rune boundary so the preview stays valid.
func capArg(v any) (any, bool) {
	switch a := v.(type) {
	case string:
		if len(a) > maxLoggedArg {
			cut := maxLoggedArg
			for cut > 0 && !utf8.RuneStart(a[cut]) {
				cut--
			}
			return a[:cut] + fmt.Sprintf("…(%d bytes)", len(a)), true
		}
	case []byte:
		if len(a) > maxLoggedArg {
			return fmt.Sprintf("<%d bytes>", len(a)), true
		}
	}
	return v, false
}

// sourceDir is the directory of liteorm's own source tree (the dir of this
// file), used to recognize and skip liteorm's own stack frames. The runtime
// embeds source paths with forward slashes on every OS (including Windows), so
// this uses path, not filepath — filepath.Dir would yield backslashes on Windows
// and the HasPrefix checks below would never match.
var sourceDir = func() string {
	_, file, _, _ := runtime.Caller(0)
	return path.Dir(file) + "/"
}()

// caller returns the "file:line" of the first stack frame outside liteorm's own
// source — the user code that issued the statement. A frame counts as the
// caller when it lives outside liteorm's source dir, or is a test file, or is
// an example program (so liteorm's own tests/examples report their own line
// rather than being skipped).
func caller() string {
	var pcs [20]uintptr
	n := runtime.Callers(2, pcs[:]) // skip runtime.Callers and caller itself
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if f.File != "" && isUserFrame(f.File) {
			return f.File + ":" + strconv.Itoa(f.Line)
		}
		if !more {
			break
		}
	}
	return ""
}

func isUserFrame(file string) bool {
	if !strings.HasPrefix(file, sourceDir) {
		return true // outside the liteorm source tree
	}
	if strings.HasSuffix(file, "_test.go") {
		return true // liteorm's own tests are the "user" of the API
	}
	return strings.HasPrefix(file, sourceDir+"examples/")
}
