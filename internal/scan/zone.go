package scan

import (
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"liteorm.org/internal/typedarg"
)

// columnZone returns the zone the tz: option of sf's orm tag, or, when it has no
// orm tag, of its gorm tag gives the wall clocks of its column; nil without the
// option. It is an error on a field that does not hold a time or has a codec, on
// a column declared with a type that has a zone, and for a name that is not a
// zone's.
func columnZone(sf reflect.StructField) (*time.Location, error) {
	name, ok := zoneOption(sf)
	if !ok {
		return nil, nil
	}
	if hasCodec(sf) {
		return nil, fmt.Errorf("field %s: tz: and a codec both say how the time is stored; keep one", sf.Name)
	}
	if familyOf(sf.Type) != familyTime {
		return nil, fmt.Errorf("field %s: tz: is for a time field, not a %s", sf.Name, sf.Type)
	}
	if t := declaredType(sf); typeHasZone(t) {
		return nil, fmt.Errorf("field %s: tz: is for a column without a zone, and %s has one", sf.Name, t)
	}
	loc, err := loadZone(name)
	if err != nil {
		return nil, fmt.Errorf("field %s: tz: %w", sf.Name, err)
	}
	return loc, nil
}

// zoneOption returns the value of sf's tz: option and whether it has one.
func zoneOption(sf reflect.StructField) (name string, ok bool) {
	var opts tagOptions
	kind, tag := LookupTag(sf)
	switch kind {
	case TagORM:
		_, rest := ParseList(tag)
		opts = lastOptions(kind, rest)
	case TagGorm:
		opts = gormOptions(tag)
	}
	return opts.value(OptTZ), opts.has(OptTZ)
}

// typeHasZone reports whether values of the column type sqlType carry a zone or
// an offset: datetimeoffset, timestamptz, timetz and the WITH TIME ZONE types.
func typeHasZone(sqlType string) bool {
	t := strings.ToLower(sqlType)
	return strings.Contains(t, "with time zone") || strings.HasPrefix(t, "datetimeoffset") ||
		strings.HasPrefix(t, "timestamptz") || strings.HasPrefix(t, "timetz")
}

// zones holds the zones loadZone has loaded, by name.
var zones sync.Map

// loadZone returns the zone of an IANA name, loading each one once. Local, which
// names whatever zone the process runs in, is refused, as is an empty name.
func loadZone(name string) (*time.Location, error) {
	if loc, ok := zones.Load(name); ok {
		return loc.(*time.Location), nil
	}
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("%q is not the name of a time zone, such as Europe/Berlin", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	kept, _ := zones.LoadOrStore(name, loc)
	return kept.(*time.Location), nil
}

// InColumnZone returns rows, a single-column result whose values are to be read
// as V, with T's column col read in the zone of its tz: option. It returns rows
// itself for a column without the option, and for a V that holds no time.
func InColumnZone[T, V any](rows Rows, col string) Rows {
	p := planFor[T]()
	i, ok := p.byDB[col]
	if !ok || p.fields[i].zone == nil {
		return rows
	}
	if f := familyOf(reflect.TypeFor[V]()); f != familyTime && f != familyUnknown {
		return rows
	}
	return zoneRows{Rows: rows, zone: p.fields[i].zone}
}

// zoneRows reads every column in zone.
type zoneRows struct {
	Rows
	zone *time.Location
}

func (r zoneRows) Scan(dest ...any) error {
	out := make([]any, len(dest))
	for i, d := range dest {
		out[i] = zoneScanner{zone: r.zone, dst: reflect.ValueOf(d).Elem()}
	}
	return r.Rows.Scan(out...)
}

// zoneScanner reads a time as its wall clock in zone, whatever zone the driver
// gives it, into a field that holds a time: itself, through pointers or in a
// sql.Null wrapper.
type zoneScanner struct {
	zone  *time.Location
	dst   reflect.Value
	nulls nullRule // settles a NULL
}

var _ typedarg.WallClockScanner = zoneScanner{}

// ScansWallClock marks the scanner for the backends.
func (zoneScanner) ScansWallClock() {}

func (s zoneScanner) Scan(src any) error {
	if src == nil {
		if s.nulls.take(s.dst) {
			return nil
		}
		if k := s.dst.Kind(); k != reflect.Pointer && k != reflect.Interface && !isNullWrapper(s.dst.Type()) {
			return fmt.Errorf("liteorm: converting NULL to %s is unsupported; use a pointer or a sql.NullTime", s.dst.Type())
		}
		s.dst.SetZero()
		return nil
	}
	t, ok := src.(time.Time)
	if !ok {
		return fmt.Errorf("liteorm: cannot read a %T as a time", src)
	}
	if t = typedarg.Reinterpret(t, time.UTC); !t.IsZero() { // the zero time is stored as itself
		t = typedarg.Reinterpret(t, s.zone)
	} else {
		t = time.Time{}
	}
	return convertInto(s.dst, reflect.ValueOf(t))
}
