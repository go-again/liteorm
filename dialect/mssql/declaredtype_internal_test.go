package mssql

import (
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/internal/typedarg"
)

// TestBindDeclared: a marked argument takes the driver type of its column when
// that type carries it unchanged, and binds as if unmarked otherwise.
func TestBindDeclared(t *testing.T) {
	at := time.Date(2026, 12, 22, 10, 0, 0, 123e6, time.UTC)
	early := time.Date(1752, 12, 31, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct{ in, want any }{
		"datetime":           {typedarg.Arg{Kind: typedarg.DateTime, V: at}, mssqldriver.DateTime1(at)},
		"before DATETIME":    {typedarg.Arg{Kind: typedarg.DateTime, V: early}, early},
		"zero time":          {typedarg.Arg{Kind: typedarg.DateTime, V: time.Time{}}, time.Time{}},
		"varchar":            {typedarg.Arg{Kind: typedarg.VarChar, V: "abc"}, mssqldriver.VarChar("abc")},
		"empty varchar":      {typedarg.Arg{Kind: typedarg.VarChar, V: ""}, mssqldriver.VarChar("")},
		"beyond ASCII":       {typedarg.Arg{Kind: typedarg.VarChar, V: "é"}, "é"},
		"invalid UTF-8":      {typedarg.Arg{Kind: typedarg.VarChar, V: "a\xff"}, "a\xff"},
		"an unmarked time":   {at, at},
		"an unmarked string": {"abc", "abc"},
	} {
		in := []any{int64(1), c.in}
		got := bindDeclared(in)
		if got[1] != c.want || got[0] != int64(1) {
			t.Errorf("%s: bound %#v, want %#v", name, got[1], c.want)
		}
		if in[1] != c.in {
			t.Errorf("%s: bindDeclared modified its input", name)
		}
	}
	plain := []any{at, "x"}
	if out := bindDeclared(plain); &out[0] != &plain[0] {
		t.Error("bindDeclared copied args without a mark")
	}
}
