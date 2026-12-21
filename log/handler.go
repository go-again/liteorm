// Package log provides a colored, human-readable slog.Handler tuned for
// liteorm's statement logs: one line per executed statement with timing, the
// SQL, its bind arguments, the rows affected, and the Go source location that
// issued it — so you can watch every query during development and trace it back
// to the line of code. Wire it in with liteorm.WithLogger(log.New(os.Stderr,
// nil)). It also renders ordinary (non-statement) slog records as a plain line,
// so it can serve as a development logger for the whole program.
//
// For structured/production logging use a standard slog handler instead
// (slog.NewJSONHandler / slog.NewTextHandler) — liteorm logs the same statement
// events through whichever handler is configured.
package log

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	liteorm "liteorm.org"
)

// Options configures the handler. A nil *Options and a zero Options both use
// the defaults; each zero field takes its own default.
type Options struct {
	// Level is the minimum level logged. Nil means slog.LevelDebug, the level
	// statement logs are emitted at; slog.LevelInfo or higher hides them. A
	// *slog.LevelVar changes the level at run time.
	Level slog.Leveler
	// NoColor turns off ANSI color. Color is also off when the NO_COLOR
	// environment variable is set.
	NoColor bool
	// SlowThreshold highlights statements that take at least this long. Zero
	// means 200ms; a negative value turns highlighting off.
	SlowThreshold time.Duration
	// AbsPath prints the absolute caller path; by default it is shown relative
	// to the working directory.
	AbsPath bool
}

// defaultSlowThreshold is the SlowThreshold a zero Options uses.
const defaultSlowThreshold = 200 * time.Millisecond

// timeLayout is the time of day that starts every line.
const timeLayout = "15:04:05.000"

// New returns an *slog.Logger backed by the colored statement handler.
func New(w io.Writer, opts *Options) *slog.Logger { return slog.New(NewHandler(w, opts)) }

// NewHandler returns the colored statement handler writing to w.
//
// Attributes added with WithAttrs (slog.Logger.With), and record attributes
// other than the statement attributes the handler renders itself, are appended
// to each line as key=value. WithGroup qualifies the keys of later attributes
// with the group name ("db.pool=main").
func NewHandler(w io.Writer, opts *Options) slog.Handler {
	var o Options
	if opts != nil {
		o = *opts
	}
	if o.Level == nil {
		o.Level = slog.LevelDebug
	}
	if o.SlowThreshold == 0 {
		o.SlowThreshold = defaultSlowThreshold
	}
	if _, noColor := os.LookupEnv("NO_COLOR"); noColor {
		o.NoColor = true
	}
	cwd, _ := os.Getwd()
	return &handler{w: w, mu: &sync.Mutex{}, opt: o, cwd: cwd}
}

type handler struct {
	w      io.Writer
	mu     *sync.Mutex
	opt    Options
	cwd    string      // working directory, for relativizing the caller path
	attrs  []slog.Attr // WithAttrs attributes, keys already qualified by their groups
	prefix string      // the open groups as a key prefix, "g1.g2."
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.opt.Level.Level() }

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	if len(as) == 0 {
		return h
	}
	c := *h
	c.attrs = slices.Clip(h.attrs)
	for _, a := range as {
		c.attrs = appendFlat(c.attrs, h.prefix, a)
	}
	return &c
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.prefix = h.prefix + name + "."
	return &c
}

// appendFlat appends a to dst with its key qualified by prefix, flattening a
// group attribute into one attribute per member ("g.k"). Empty attributes and
// empty groups are dropped, and a group with an empty key is inlined, as
// slog.Handler requires.
func appendFlat(dst []slog.Attr, prefix string, a slog.Attr) []slog.Attr {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return dst
	}
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p += a.Key + "."
		}
		for _, m := range a.Value.Group() {
			dst = appendFlat(dst, p, m)
		}
		return dst
	}
	a.Key = prefix + a.Key
	return append(dst, a)
}

// writeAttrs writes the handler's attributes, then extra, as dim " key=value"
// pairs.
func (h *handler) writeAttrs(b *strings.Builder, c colors, extra []slog.Attr) {
	for _, a := range slices.Concat(h.attrs, extra) {
		b.WriteByte(' ')
		b.WriteString(c.dim(a.Key + "=" + a.Value.String()))
	}
}

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == liteorm.MsgQuery || r.Message == liteorm.MsgExec {
		return h.writeLine(h.statementLine(r))
	}
	return h.writeLine(h.plainLine(r))
}

// statement is one liteorm.query or liteorm.exec event, read from its record.
type statement struct {
	sql, caller, err string
	dur              time.Duration
	rows             int64 // -1 when not reported
	args             []any // the bind values, nil when redacted
	hidden           int   // the number of redacted bind values
	extra            []slog.Attr
}

// parseStatement reads the statement attributes of r; any other attribute goes
// to extra.
func (h *handler) parseStatement(r slog.Record) statement {
	st := statement{rows: -1}
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case liteorm.AttrSQL:
			st.sql = a.Value.String()
		case liteorm.AttrDur:
			st.dur = a.Value.Duration()
		case liteorm.AttrCaller:
			st.caller = a.Value.String()
		case liteorm.AttrError:
			st.err = a.Value.String()
		case liteorm.AttrRows:
			st.rows = a.Value.Int64()
		case liteorm.AttrArgs:
			// args are the bind values ([]any) or, when redacted, their count (int).
			if a.Value.Kind() == slog.KindInt64 {
				st.hidden = int(a.Value.Int64())
			} else if as, ok := a.Value.Any().([]any); ok {
				st.args = as
			}
		default:
			st.extra = appendFlat(st.extra, h.prefix, a)
		}
		return true
	})
	return st
}

// statementLine renders a statement event as one colored line, with an error on
// a second.
func (h *handler) statementLine(r slog.Record) string {
	st := h.parseStatement(r)
	c := colors{enabled: !h.opt.NoColor}
	var b strings.Builder
	b.WriteString(c.dim(r.Time.Format(timeLayout)))
	b.WriteByte(' ')
	b.WriteString(c.cyan("[liteorm]"))
	b.WriteByte(' ')

	durFn := c.green
	switch {
	case st.err != "":
		durFn = c.red
	case h.opt.SlowThreshold > 0 && st.dur >= h.opt.SlowThreshold:
		durFn = c.yellow
	}
	b.WriteString(durFn(fmtDur(st.dur)))
	b.WriteString("  ")
	b.WriteString(collapseWS(st.sql))

	detail := func(s string) {
		b.WriteByte(' ')
		b.WriteString(c.dim(s))
	}
	switch {
	case st.hidden > 0:
		detail("args=<" + strconv.Itoa(st.hidden) + " hidden>")
	case len(st.args) > 0:
		detail("args=" + formatArgs(st.args))
	}
	if st.rows >= 0 {
		detail("rows=" + strconv.FormatInt(st.rows, 10))
	}
	h.writeAttrs(&b, c, st.extra)
	if st.caller != "" {
		detail("(" + h.callerPath(st.caller) + ")")
	}
	if st.err != "" {
		b.WriteString("\n  ")
		b.WriteString(c.red("ERROR: " + st.err))
	}
	return b.String()
}

func (h *handler) plainLine(r slog.Record) string {
	c := colors{enabled: !h.opt.NoColor}
	var b strings.Builder
	b.WriteString(c.dim(r.Time.Format(timeLayout)))
	b.WriteByte(' ')
	b.WriteString(levelTag(c, r.Level))
	b.WriteByte(' ')
	b.WriteString(r.Message)
	var extra []slog.Attr
	r.Attrs(func(a slog.Attr) bool {
		extra = appendFlat(extra, h.prefix, a)
		return true
	})
	h.writeAttrs(&b, c, extra)
	return b.String()
}

func (h *handler) writeLine(s string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := io.WriteString(h.w, s+"\n")
	return err
}

func levelTag(c colors, l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return c.red("ERROR")
	case l >= slog.LevelWarn:
		return c.yellow("WARN")
	case l >= slog.LevelInfo:
		return c.green("INFO")
	default:
		return c.dim("DEBUG")
	}
}

// callerPath shortens an absolute "file:line" to a path relative to the working
// directory — the default, so a statement traces to e.g. (examples/blog/main.go:42)
// rather than a long absolute path. AbsPath keeps it absolute. The structured
// caller attribute stays absolute for JSON/text handlers; this is purely the
// human handler's presentation.
func (h *handler) callerPath(s string) string {
	if h.opt.AbsPath || h.cwd == "" {
		return s
	}
	// Split a trailing ":<line>" — and only that, so a Windows drive colon
	// ("C:\x\main.go") is never mistaken for the line separator.
	i := strings.LastIndexByte(s, ':')
	if i <= 0 || !allDigits(s[i+1:]) {
		return s
	}
	rel, err := filepath.Rel(h.cwd, s[:i])
	// Fall back to the absolute path when the file is outside the working
	// directory (Rel yields a long "../../.." that is uglier, not shorter).
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return s
	}
	return rel + s[i:]
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// formatArgs renders bind args with each value delimited and strings quoted, so a
// value containing spaces is unambiguous: [42, "ada lovelace", NULL].
func formatArgs(args []any) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, a := range args {
		if i > 0 {
			b.WriteString(", ")
		}
		switch v := a.(type) {
		case nil:
			b.WriteString("NULL")
		case string:
			b.WriteString(strconv.Quote(v))
		case []byte:
			b.WriteString(strconv.Quote(string(v)))
		default:
			fmt.Fprintf(&b, "%v", v)
		}
	}
	b.WriteByte(']')
	return b.String()
}

// collapseWS squeezes runs of whitespace (including newlines from multi-line
// DDL) into single spaces so a statement renders on one line.
func collapseWS(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func fmtDur(d time.Duration) string {
	switch {
	case d >= time.Second:
		return strconv.FormatFloat(d.Seconds(), 'f', 2, 64) + "s"
	case d >= time.Millisecond:
		return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 2, 64) + "ms"
	case d >= time.Microsecond:
		return strconv.FormatFloat(float64(d)/float64(time.Microsecond), 'f', 0, 64) + "µs"
	default:
		return strconv.FormatInt(int64(d), 10) + "ns"
	}
}

// ANSI escape sequences (SGR).
const (
	ansiReset  = "\033[0m"
	ansiDim    = "\033[2m"
	ansiRed    = "\033[31m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiCyan   = "\033[36m"
)

// colors renders ANSI-colored text when enabled, plain text otherwise.
type colors struct{ enabled bool }

func (c colors) wrap(code, s string) string {
	if !c.enabled {
		return s
	}
	return code + s + ansiReset
}
func (c colors) dim(s string) string    { return c.wrap(ansiDim, s) }
func (c colors) red(s string) string    { return c.wrap(ansiRed, s) }
func (c colors) green(s string) string  { return c.wrap(ansiGreen, s) }
func (c colors) yellow(s string) string { return c.wrap(ansiYellow, s) }
func (c colors) cyan(s string) string   { return c.wrap(ansiCyan, s) }

var _ slog.Handler = (*handler)(nil)
