package scan

import (
	"sync"
	"sync/atomic"
)

// GenCache is a concurrent cache of values derived from the naming
// configuration (column lists, schemas, scan plans). Each value is stamped with
// the Generation read before it was derived, and only a value of the current
// generation is served. A value derived while the configuration changed is
// therefore never served afterwards, even if it is stored after the change.
// The first access under a new generation drops every older entry, so a switch
// doesn't leave stale entries behind. The zero value is ready to use.
type GenCache[K comparable, V any] struct {
	gen atomic.Uint64 // the newest generation this cache has seen
	m   sync.Map      // K -> *genEntry[V]
}

type genEntry[V any] struct {
	gen uint64
	v   V
}

// Get returns the value for k under the current generation, calling derive to
// build it when none is cached. Concurrent callers may both derive; one value
// wins and the others are discarded.
func (c *GenCache[K, V]) Get(k K, derive func() V) V {
	g := Generation()
	c.advance(g)
	if e, ok := c.m.Load(k); ok && e.(*genEntry[V]).gen == g {
		return e.(*genEntry[V]).v
	}
	fresh := &genEntry[V]{gen: g, v: derive()}
	for {
		e, loaded := c.m.LoadOrStore(k, fresh)
		if !loaded {
			return fresh.v
		}
		old := e.(*genEntry[V])
		switch {
		case old.gen == g:
			return old.v // another caller derived it first
		case old.gen > g:
			return fresh.v // a newer generation's entry: keep it, use ours once
		}
		if c.m.CompareAndSwap(k, old, fresh) {
			return fresh.v
		}
	}
}

// advance records generation g and, the first time a newer one is seen, drops
// every cached entry.
func (c *GenCache[K, V]) advance(g uint64) {
	for {
		cur := c.gen.Load()
		if cur >= g {
			return
		}
		if c.gen.CompareAndSwap(cur, g) {
			c.m.Clear()
			return
		}
	}
}
