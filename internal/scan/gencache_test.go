package scan

import (
	"reflect"
	"testing"
)

// TestGenCacheNeverServesValueDerivedAcrossSwitch: a value derived while the
// naming changed is stamped with the generation read before deriving, so it is
// not served after the switch even though it was stored after it.
func TestGenCacheNeverServesValueDerivedAcrossSwitch(t *testing.T) {
	defer SetNaming(NativeNaming)
	var c GenCache[string, string]
	got := c.Get("k", func() string {
		SetNaming(GormNaming) // the switch lands mid-derivation
		return "old"
	})
	if got != "old" {
		t.Fatalf("first Get = %q, want the value it derived", got)
	}
	if got := c.Get("k", func() string { return "new" }); got != "new" {
		t.Errorf("Get after the switch = %q, want a fresh value", got)
	}
	if got := c.Get("k", func() string { return "unused" }); got != "new" {
		t.Errorf("cached Get = %q, want new", got)
	}
}

// TestGenCacheDropsOlderGenerations: entries of an older generation don't pile
// up across switches.
func TestGenCacheDropsOlderGenerations(t *testing.T) {
	defer SetNaming(NativeNaming)
	var c GenCache[int, int]
	for i := range 5 {
		c.Get(i, func() int { return i })
	}
	SetNaming(GormNaming)
	c.Get(99, func() int { return 99 })
	n := 0
	c.m.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Errorf("cache holds %d entries after a switch, want only the new one", n)
	}
}

// TestPlanCacheFollowsSwitch: scan plans are re-derived under the new naming.
func TestPlanCacheFollowsSwitch(t *testing.T) {
	defer SetNaming(NativeNaming)
	type m struct{ TLSMode string }
	rt := reflect.TypeFor[m]()
	if got := planForType(rt).fields[0].db; got != "tlsmode" {
		t.Fatalf("native plan column = %q", got)
	}
	SetNaming(GormNaming)
	if got := planForType(rt).fields[0].db; got != "tls_mode" {
		t.Errorf("plan column after switch = %q, want tls_mode", got)
	}
}
