package scan

import (
	"fmt"
	"reflect"
)

// InColumn returns rows, a single-column result whose values are to be read as V, with
// each value read as T's column col is read into its field: decoded by the field's codec,
// or in the zone of its tz option. It returns rows itself for a column with neither, for a
// V that holds no time where there is a zone, and for one that can't hold what the codec
// decodes, such as a string for a field that is a netip.Addr: that V reads the stored form.
func InColumn[T, V any](rows Rows, col string) Rows {
	p, v := planFor[T](), reflect.TypeFor[V]()
	i, ok := p.byDB[col]
	if !ok {
		return rows
	}
	switch f := &p.fields[i]; {
	case f.codec != nil && holdsDecoded(v, f.typ):
		return codecRows{Rows: rows, p: p, f: f, v: v}
	case f.zone != nil:
		if fam := familyOf(v); fam == familyTime || fam == familyUnknown {
			return zoneRows{Rows: rows, zone: f.zone}
		}
	}
	return rows
}

// holdsDecoded reports whether a v can be set to any value of a field with a codec, NULL
// aside.
func holdsDecoded(v, field reflect.Type) bool {
	v, field = nullBase(v), nullBase(field)
	if field.Kind() == reflect.Interface && v.Kind() != reflect.Interface {
		return false
	}
	return converts(field, v)
}

// codecRows reads every column as a value of the field f of p, to be held by a v.
type codecRows struct {
	Rows
	p *plan
	f *field
	v reflect.Type
}

func (r codecRows) Scan(dest ...any) error {
	out := make([]any, len(dest))
	for i, d := range dest {
		out[i] = decodedScanner{rows: r, dst: reflect.ValueOf(d).Elem()}
	}
	return r.Rows.Scan(out...)
}

// decodedScanner sets dst, which may be another type than the field's, to a decoded value.
type decodedScanner struct {
	rows codecRows
	dst  reflect.Value
}

func (s decodedScanner) Scan(src any) error {
	r, null := s.rows, src == nil
	if null && s.dst.Type() == r.v { // a wrapped v is an aggregate's, whose NULL is no row's
		_, ok := nullDecoder(r.f.codec)
		null = !ok
	}
	if !null {
		v := reflect.New(r.f.typ).Elem()
		if err := (codecScanner{p: r.p, f: r.f, dst: v}).Scan(src); err != nil {
			return err
		}
		var err error
		if null, err = assign(s.dst, v.Interface()); err != nil {
			return fmt.Errorf("liteorm: column %q: %w", r.f.db, err)
		}
	}
	if !null {
		return nil
	}
	if !zeroIsNull(s.dst.Type()) {
		return fmt.Errorf("liteorm: column %q is NULL, which a %s cannot hold; read it as a *%[2]s", r.f.db, s.dst.Type())
	}
	s.dst.SetZero()
	return nil
}
