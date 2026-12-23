package query

import (
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestEscapeLike: every character LIKE reads specially on some backend, and the
// escape character itself, is escaped once, and nothing else is.
func TestEscapeLike(t *testing.T) {
	for in, want := range map[string]string{
		"":         "",
		"plain":    "plain",
		"100%":     "100~%",
		"a_b":      "a~_b",
		"[draft]":  "~[draft]",
		"~":        "~~",
		"~[":       "~~~[",
		"[a-c]%_~": "~[a-c]~%~_~~",
		`c:\x^y`:   `c:\x^y`,
	} {
		if got := escapeLike(in); got != want {
			t.Errorf("escapeLike(%q) = %q, want %q", in, got, want)
		}
	}
	for _, c := range []struct {
		p    Predicate
		want string
	}{
		{Col[string]("name").Contains("[x"), "%~[x%"},
		{Col[string]("name").HasPrefix("[x"), "~[x%"},
		{Col[string]("name").HasSuffix("[x"), "%~[x"},
	} {
		q, args := renderFor[tuser](t, c.p, sqlgen.MSSQL)
		if q != "[name] LIKE ? ESCAPE '~'" || len(args) != 1 || args[0] != c.want {
			t.Errorf("rendered %s %q, want the pattern %q", q, args, c.want)
		}
	}
}
