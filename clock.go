package liteorm

import "time"

// WithClock sets the clock the orm package reads for the times it writes on its
// own: the autocreatetime and autoupdatetime fields, and the time of a soft
// delete. Without it, or with a nil now, that is the current time in UTC.
//
// A field holds the time as now returns it, cut to the precision of its column where the
// field declares a type that has less (type:datetime(3)), so a clock for ordinary use returns
// UTC, as the default does, unless the program works in another zone. now may be
// called from several goroutines at once.
//
// Transactions started from the DB and handles pinned to one of its connections
// carry the clock, and DB.Now and Tx.Now read it. The front-ends find it
// through the session's Now method, so a Session of your own that wraps a DB has to
// pass that method on. The timing of a statement in a log line or a QueryEvent is
// measured with the real clock.
func WithClock(now func() time.Time) Option { return func(db *DB) { db.clock = now } }

// Now returns the current time of the handle's clock, the one set by WithClock or
// else the real one, in UTC.
func (db *DB) Now() time.Time { return db.now() }

// Now returns the current time of the clock of the DB the transaction was started
// from.
func (t *Tx) Now() time.Time { return t.now() }

func (h *handle) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now().UTC()
}
