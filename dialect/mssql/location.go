package mssql

import (
	"time"

	liteorm "liteorm.org"
)

// WithLocation says which time zone the zone-less columns of the database hold
// their times in: datetime, datetime2, smalldatetime, date and time. Without it
// they hold UTC. It is for a database that another application fills with local
// time, and does for SQL Server what the loc parameter of a DSN does for MySQL.
//
// It works both ways. A time.Time is written to such a column as its wall clock in
// loc, and a value read from one is that wall clock in loc, so the instant is kept.
// The zero time.Time stays 0001-01-01 00:00:00 in the column, whatever loc is. A
// datetimeoffset column has a zone of its own: it stores the instant of the
// time.Time it is given, and what it returns is not changed.
//
// SQL Server compares a zone-less column with a value that has an offset as if the
// column were in UTC. A time.Time is therefore sent with its offset only where the
// statement stores it: an insert, or an assignment of an update, one with ToExpr
// included. Where the statement reads it (a filter, a join, a select list) it is
// sent as its wall clock in loc, a datetime2 with no offset, which is right for
// every zone-less column and wrong for a datetimeoffset one. Declare such a column
// on its field, orm:"sent_at,type:datetimeoffset", and its values are always sent
// as instants. A raw fragment doesn't know its column: pass the driver's own type
// there, which always is an instant:
//
//	Where("sent_at >= ?", mssqldb.DateTimeOffset(t))
//
// The builders know which of the two each value is. In SQL that is run as written
// (query.Raw, ExecContext, QueryContext) the clause a parameter is in tells, going
// by its keywords. Where that can't tell, such as a comparison inside an
// assignment, name the type: DateTimeOffset, or the driver's DateTime1, a datetime,
// which is always sent as its wall clock in loc. A ToExpr that compares its argument
// needs the same.
//
// An hour that a clock change repeats is ambiguous in a zone-less column: both
// passes of it are stored alike, and read back as one of the two.
//
// The timezone parameter of a SQL Server DSN is the driver's. It applies to reading
// only, and WithLocation overrides it.
//
// A nil loc is UTC. The option is for Open and OpenConnector: on a handle of
// another backend it logs a warning and has no effect.
func WithLocation(loc *time.Location) liteorm.Option {
	return func(db *liteorm.DB) {
		p, ok := db.Querier().(*pool)
		if !ok {
			db.Logger().Warn("mssql: WithLocation has no effect on a database this package did not open")
			return
		}
		p.zone.loc = loc
	}
}

// zone is where the zone-less columns of a database are. It is set before the
// first statement runs, and not changed after.
type zone struct{ loc *time.Location } // nil: UTC, the default

// in returns t in the zone, as a time whose offset is whole minutes, the most a
// datetimeoffset holds: the offset of a local mean time is cut to them, keeping the
// wall clock. The zero time stays as it is, since its wall clock in a zone west of
// UTC would be before the first day a column can hold.
func (z *zone) in(t time.Time) time.Time {
	if z.loc == nil {
		return t.UTC()
	}
	if t.IsZero() {
		return time.Time{}
	}
	t = t.In(z.loc)
	if _, offset := t.Zone(); offset%60 != 0 {
		return withWallClock(t, time.FixedZone("", offset/60*60))
	}
	return t
}

// readTime is the sqladapter.Config.ReadTime function: it reads a zone-less column
// as its wall clock in the zone.
func (z *zone) readTime(databaseType string) func(time.Time) time.Time {
	if z.loc == nil {
		return nil
	}
	switch databaseType {
	case "DATETIME", "DATETIME2", "SMALLDATETIME", "DATE", "TIME":
		return func(t time.Time) time.Time {
			if withWallClock(t, time.UTC).IsZero() {
				return time.Time{}
			}
			return withWallClock(t, z.loc)
		}
	}
	return nil
}

// withWallClock returns the time that shows t's date and time of day in loc.
func withWallClock(t time.Time, loc *time.Location) time.Time {
	year, month, day := t.Date()
	hour, minute, sec := t.Clock()
	return time.Date(year, month, day, hour, minute, sec, t.Nanosecond(), loc)
}
