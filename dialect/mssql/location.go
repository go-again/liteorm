package mssql

import (
	"database/sql"
	"strconv"
	"strings"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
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
// column were in UTC. A time.Time that a statement compares, or passes to a
// function in a SELECT, is therefore bound as its wall clock in loc, a datetime2
// with no offset, which is right for every zone-less column and wrong for a
// datetimeoffset one. Compare that with a value of the driver's own type, which is
// always bound as an instant:
//
//	query.Col[mssqldb.DateTimeOffset]("sent_at").Ge(mssqldb.DateTimeOffset(t))
//
// The driver's DateTime1 is a datetime, so it too is bound as its wall clock in
// loc. An hour that a clock change repeats is ambiguous in a zone-less column: both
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

// args is the sqladapter.Config.Args function: it puts every time.Time in the
// zone. The driver sends one as a datetimeoffset, of which a zone-less column
// stores the wall clock and a datetimeoffset column the instant.
func (z *zone) args(args []any) []any {
	if z.loc == nil {
		return sqladapter.UTCTimes(args)
	}
	args = rewriteDateTime1(args, z.in)
	return sqladapter.RewriteTimes(args, func(t time.Time) (any, bool) { return z.in(t), true })
}

// in returns t in the zone, as a time whose offset is whole minutes, the most a
// datetimeoffset holds: the offset of a local mean time is cut to them, keeping the
// wall clock. The zero time stays as it is, since its wall clock in a zone west of
// UTC would be before the first day a column can hold.
func (z *zone) in(t time.Time) time.Time {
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

// rewriteDateTime1 returns args with each DateTime1, alone or in a sql.NamedArg,
// replaced by what in returns for its time. It never modifies args.
func rewriteDateTime1(args []any, in func(time.Time) time.Time) []any {
	out := make([]any, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case mssqldriver.DateTime1:
			a = mssqldriver.DateTime1(in(time.Time(v)))
		case sql.NamedArg:
			if d, ok := v.Value.(mssqldriver.DateTime1); ok {
				v.Value = mssqldriver.DateTime1(in(time.Time(d)))
				a = v
			}
		}
		out[i] = a
	}
	return out
}

// wallClocks is the sqladapter.Config.ArgsFor function: with a zone set, it binds
// each time.Time that query compares as a datetime2, its wall clock. A zone-less
// column compared with a datetimeoffset is taken to be in UTC, so there the offset
// that args keeps for a column to store would shift the comparison.
func (z *zone) wallClocks(query string, args []any) []any {
	if z.loc == nil {
		return args
	}
	var compared map[string]bool // read from query once a time needs it
	out := make([]any, 0, len(args))
	for i, a := range args {
		out = append(out, sqladapter.RewriteTimes(args[i:i+1], func(t time.Time) (any, bool) {
			if compared == nil {
				compared = comparedParams(query)
			}
			return wallClock(t), compared[paramName(a, i)]
		})...)
	}
	return out
}

// wallClock is t's date and time of day as a datetime2 argument.
func wallClock(t time.Time) mssqldriver.NullDateTime {
	var wall mssqldriver.NullDateTime
	_ = wall.Scan(t) // fails on no time.Time
	return wall
}

// paramName is the name, in lower case, a statement refers to args[i] by.
func paramName(arg any, i int) string {
	if n, ok := arg.(sql.NamedArg); ok && n.Name != "" {
		return strings.ToLower(n.Name)
	}
	return "p" + strconv.Itoa(i+1)
}
