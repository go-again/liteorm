// Package generation counts the changes to process-wide registrations that
// cached model metadata is derived from: the naming strategy, the irregular
// plurals and the field codecs. A cache stamps each value with the generation
// read before deriving it and serves only values of the current one (see
// scan.GenCache). It is a package of its own so that every registry can advance
// the count, whatever imports what.
package generation

import "sync/atomic"

var current atomic.Uint64

// Current returns the current generation. Read it before reading any
// registration.
func Current() uint64 { return current.Load() }

// Advance starts a new generation. Call it after storing the changed
// registration, so that a reader of the new generation also sees the change.
func Advance() { current.Add(1) }
