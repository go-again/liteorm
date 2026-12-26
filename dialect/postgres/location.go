package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	liteorm "liteorm.org"
	"liteorm.org/internal/typedarg"
)

// WithTimestampLocation says which time zone the TIMESTAMP columns of the database hold
// their times in, for a database that keeps local time in them, such as one another
// application fills. Without the option, and with a nil loc, it is UTC. It covers arrays
// and ranges of TIMESTAMP too, and no other type: a TIMESTAMPTZ column stores the instant
// itself.
//
// It works both ways. A time.Time is written to such a column, or compared with it, as its
// wall clock in loc, and a value read from one is that wall clock in loc, so the instant is
// kept whatever zone the time has in Go. The zero time.Time stays 0001-01-01 00:00:00 in
// the column, whatever loc is.
//
// A pgtype.Timestamp is an instant like a time.Time. A string isn't changed, and neither is
// what the server computes: now() in a TIMESTAMP column, in a default or an UPDATE, is
// local time of the session's TimeZone, which the DSN can set (timezone=Europe/Berlin).
//
// An hour that a clock change repeats is ambiguous in a TIMESTAMP column: both passes of it
// are stored alike, and read back as one of the two.
//
// The server tells the type of each parameter, except in pgx's query modes exec and
// simple_protocol. A time.Time is sent there as its wall clock in loc with its offset,
// which a TIMESTAMP and a TIMESTAMPTZ column both read right. A DATE column takes the date
// of it, and in the other modes that of the zone the time has in Go.
//
// It holds for the connections of the pool, and so for what other code does on that pool
// (see Pool) too. An AfterConnect hook of the configuration runs after it, and can
// register other codecs.
//
// The option is for Open and OpenConfig: on a handle of another backend it logs a warning
// and has no effect.
func WithTimestampLocation(loc *time.Location) liteorm.Option {
	if loc == nil {
		loc = time.UTC
	}
	return func(db *liteorm.DB) {
		c, ok := db.Querier().(*conn)
		if !ok {
			db.Logger().Warn("postgres: WithTimestampLocation has no effect on a database this package did not open")
			return
		}
		c.loc = loc
	}
}

// applyLocation makes each connection of a pool built from cfg treat TIMESTAMP values as
// wall clocks in loc, before the hook that cfg has.
func applyLocation(cfg *pgxpool.Config, loc *time.Location) {
	next := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, pc *pgx.Conn) error {
		setTimestampLocation(pc.TypeMap(), loc)
		if next == nil {
			return nil
		}
		return next(ctx, pc)
	}
}

// setTimestampLocation makes m read and write TIMESTAMP values as wall clocks in loc.
func setTimestampLocation(m *pgtype.Map, loc *time.Location) {
	m.RegisterType(&pgtype.Type{Name: "timestamp", OID: pgtype.TimestampOID, Codec: &timestampCodec{loc: loc}})
	m.RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &timestamptzCodec{loc: loc}})
	// Where the server doesn't tell the type of a parameter, pgx goes by the Go type.
	for _, v := range []any{pgtype.Timestamp{}, &pgtype.Timestamp{}} {
		m.RegisterDefaultPgType(v, "timestamp")
	}
	for _, v := range []any{pgtype.Timestamptz{}, &pgtype.Timestamptz{}} {
		m.RegisterDefaultPgType(v, "timestamptz")
	}
	// These hold on to the type of their elements, so each is made again after it.
	for _, oid := range []uint32{pgtype.TsrangeOID, pgtype.TsmultirangeOID, pgtype.TimestampArrayOID, pgtype.TsrangeArrayOID, pgtype.TsmultirangeArrayOID} {
		t, ok := m.TypeForOID(oid)
		if !ok {
			continue
		}
		var codec pgtype.Codec
		switch c := t.Codec.(type) {
		case *pgtype.RangeCodec:
			codec = &pgtype.RangeCodec{ElementType: typeOf(m, c.ElementType)}
		case *pgtype.MultirangeCodec:
			codec = &pgtype.MultirangeCodec{ElementType: typeOf(m, c.ElementType)}
		case *pgtype.ArrayCodec:
			codec = &pgtype.ArrayCodec{ElementType: typeOf(m, c.ElementType)}
		default:
			continue
		}
		m.RegisterType(&pgtype.Type{Name: t.Name, OID: t.OID, Codec: codec})
	}
}

// typeOf returns what m has now for t.
func typeOf(m *pgtype.Map, t *pgtype.Type) *pgtype.Type {
	if now, ok := m.TypeForOID(t.OID); ok {
		return now
	}
	return t
}

// inLocation returns t as its wall clock in loc. The zero time stays as it is, since its
// wall clock in a zone west of UTC would be in the year before.
func inLocation(t time.Time, loc *time.Location) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.In(loc)
}

// timestampCodec is pgtype.TimestampCodec for columns that hold the wall clock of loc.
type timestampCodec struct {
	pgtype.TimestampCodec
	loc *time.Location
}

func (c *timestampCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	wall, isWall := value.(wallClock)
	if isWall {
		value = wall.timestamp()
	}
	next := c.TimestampCodec.PlanEncode(m, oid, format, value)
	switch {
	case next == nil:
		return nil
	case isWall:
		return encodeWallClock{next}
	}
	return encodeInLocation{next, c.loc}
}

func (c *timestampCodec) PlanScan(m *pgtype.Map, oid uint32, format int16, target any) pgtype.ScanPlan {
	_, isWall := target.(typedarg.WallClockScanner)
	if _, ok := target.(pgtype.TimestampScanner); !ok && !isWall {
		return nil
	}
	if c.loc == time.UTC && !isWall { // as pgx reads it
		return c.TimestampCodec.PlanScan(m, oid, format, target)
	}
	next := c.TimestampCodec.PlanScan(m, oid, format, new(pgtype.Timestamp))
	switch {
	case next == nil:
		return nil
	case isWall:
		return scanWallClock{next}
	}
	return scanInLocation{next, c.loc}
}

func (c *timestampCodec) DecodeDatabaseSQLValue(m *pgtype.Map, oid uint32, format int16, src []byte) (driver.Value, error) {
	ts, err := c.decode(m, oid, format, src)
	if err != nil {
		return nil, err
	}
	return ts.Value()
}

func (c *timestampCodec) DecodeValue(m *pgtype.Map, oid uint32, format int16, src []byte) (any, error) {
	ts, err := c.decode(m, oid, format, src)
	switch {
	case err != nil || !ts.Valid:
		return nil, err
	case ts.InfinityModifier != pgtype.Finite:
		return ts.InfinityModifier, nil
	}
	return ts.Time, nil
}

func (c *timestampCodec) decode(m *pgtype.Map, oid uint32, format int16, src []byte) (ts pgtype.Timestamp, err error) {
	return ts, c.PlanScan(m, oid, format, &ts).Scan(src, &ts)
}

// encodeInLocation encodes a value for a TIMESTAMP with next, moved to loc.
type encodeInLocation struct {
	next pgtype.EncodePlan
	loc  *time.Location
}

func (p encodeInLocation) Encode(value any, buf []byte) ([]byte, error) {
	ts, err := value.(pgtype.TimestampValuer).TimestampValue()
	if err != nil {
		return nil, err
	}
	if ts.Valid && ts.InfinityModifier == pgtype.Finite {
		ts.Time = inLocation(ts.Time, p.loc)
	}
	return p.next.Encode(ts, buf)
}

// scanInLocation puts what next reads from a TIMESTAMP in loc.
type scanInLocation struct {
	next pgtype.ScanPlan
	loc  *time.Location
}

func (p scanInLocation) Scan(src []byte, dst any) error {
	var ts pgtype.Timestamp
	if err := p.next.Scan(src, &ts); err != nil {
		return err
	}
	if ts.Valid && ts.InfinityModifier == pgtype.Finite && !ts.Time.IsZero() {
		ts.Time = typedarg.Reinterpret(ts.Time, p.loc)
	}
	return dst.(pgtype.TimestampScanner).ScanTimestamp(ts)
}

// scanWallClock hands what next reads from a TIMESTAMP to a typedarg.WallClockScanner.
type scanWallClock struct{ next pgtype.ScanPlan }

func (p scanWallClock) Scan(src []byte, dst any) error {
	var ts pgtype.Timestamp
	if err := p.next.Scan(src, &ts); err != nil {
		return err
	}
	v, err := ts.Value()
	if err != nil {
		return err
	}
	return dst.(sql.Scanner).Scan(v)
}

// timestamptzCodec is pgtype.TimestamptzCodec, but the text of a time shows its wall clock
// in loc and the offset. pgx sends text for a parameter whose type it doesn't know, and a
// TIMESTAMP column drops the offset.
type timestamptzCodec struct {
	pgtype.TimestamptzCodec
	loc *time.Location
}

func (c *timestamptzCodec) PlanEncode(m *pgtype.Map, oid uint32, format int16, value any) pgtype.EncodePlan {
	next := c.TimestamptzCodec.PlanEncode(m, oid, format, value)
	if next == nil || format != pgtype.TextFormatCode {
		return next
	}
	return encodeWithOffset{next, c.loc}
}

type encodeWithOffset struct {
	next pgtype.EncodePlan
	loc  *time.Location
}

func (p encodeWithOffset) Encode(value any, buf []byte) ([]byte, error) {
	ts, err := value.(pgtype.TimestamptzValuer).TimestamptzValue()
	if err != nil {
		return nil, err
	}
	if t := inLocation(ts.Time, p.loc); ts.Valid && ts.InfinityModifier == pgtype.Finite && t.Year() > 0 {
		return t.AppendFormat(buf, "2006-01-02 15:04:05.999999-07:00:00"), nil
	}
	return p.next.Encode(ts, buf)
}

// wallClock is an argument for a column that holds the wall clock of a zone of its own,
// which t shows, whatever zone WithTimestampLocation sets. Where a parameter isn't a
// TIMESTAMP it binds as the time.
type wallClock struct{ t time.Time }

func (w wallClock) Value() (driver.Value, error) { return w.t, nil }

// TextValue satisfies pgtype.TextValuer, which pgx asks when it sends a parameter as text.
func (w wallClock) TextValue() (pgtype.Text, error) {
	return pgtype.Text{String: w.t.Format(typedarg.WallClockLayout), Valid: true}, nil
}

func (w wallClock) timestamp() pgtype.Timestamp { return pgtype.Timestamp{Time: w.t, Valid: true} }

type encodeWallClock struct{ next pgtype.EncodePlan }

func (p encodeWallClock) Encode(value any, buf []byte) ([]byte, error) {
	return p.next.Encode(value.(wallClock).timestamp(), buf)
}

// wallClocks returns args with each one marked as a wall clock replaced by a wallClock. It
// returns args itself when none is, and never modifies it.
func wallClocks(args []any) []any {
	out := args
	for i, a := range args {
		if m, ok := a.(typedarg.Arg); ok && m.WallClock {
			if t, ok := m.V.(time.Time); ok {
				if &out[0] == &args[0] {
					out = slices.Clone(args)
				}
				out[i] = wallClock{t}
			}
		}
	}
	return out
}
