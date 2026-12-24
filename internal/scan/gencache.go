package scan

import (
	"sync"
	"sync/atomic"
)

// GenCache is a concurrent cache of values derived from the naming
// configuration and the registered codecs (column lists, schemas, scan plans). Each value is stamped with
// the Generation read before it was derived, and only a value of the current
// generation is served. A value derived while a registration changed is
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

// Lookup returns the value cached for k under the current generation; ok is
// false when there is none.
func (c *GenCache[K, V]) Lookup(k K) (v V, ok bool) { return c.at(k, Generation()) }

func (c *GenCache[K, V]) at(k K, g uint64) (v V, ok bool) {
	if e, ok := c.m.Load(k); ok && e.(*genEntry[V]).gen == g {
		return e.(*genEntry[V]).v, true
	}
	return v, false
}

// Get returns the value for k under the current generation, calling derive to
// build it when none is cached. Concurrent callers may both derive; one value
// wins and the others are discarded.
func (c *GenCache[K, V]) Get(k K, derive func() V) V {
	return c.GetIf(k, func() (V, bool) { return derive(), true })
}

// GetIf is Get for a derivation that may decline to be cached: when derive
// reports keep false, its value is returned to this caller only and nothing is
// stored, so the next call derives again. It suits a result that depends on
// state outside the naming configuration, such as an error that a later
// registration resolves.
func (c *GenCache[K, V]) GetIf(k K, derive func() (V, bool)) V {
	g := Generation()
	c.advance(g)
	if v, ok := c.at(k, g); ok {
		return v
	}
	v, keep := derive()
	if !keep {
		return v
	}
	fresh := &genEntry[V]{gen: g, v: v}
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

// Len returns how many values the cache holds, those of an older generation not
// yet dropped included.
func (c *GenCache[K, V]) Len() int {
	n := 0
	c.m.Range(func(any, any) bool { n++; return true })
	return n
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
