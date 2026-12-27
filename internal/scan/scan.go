// Package scan maps result rows to typed Go values. It caches a per-T scan plan
// (computed once by reflection, then reused) and adds the two things generics
// make possible: typed results instead of an any destination, and
// iter.Seq2[T, error] streaming.
//
// Each column scans directly into the address of its struct field
// (rows.Scan into &struct.Field), through the field's codec when it has one.
package scan

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"liteorm.org/codec"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// Rows is the minimal row cursor scan needs. liteorm.Rows satisfies it.
type Rows interface {
	Next() bool
	Scan(dest ...any) error
	Columns() ([]string, error)
	Close() error
	Err() error
}

type field struct {
	index []int
	typ   reflect.Type
	db    string
	pk    bool
	auto  bool
	asked bool        // auto is set by an option of the tag
	codec codec.Codec // a field codec, or nil for a plain column
	// notNull: the column is NOT NULL, as one of the primary key or by the field's tag. A
	// soft-delete column never is.
	notNull bool
	// nullDefault: the tag has default:null, by which an insert stores NULL for a field of
	// any type.
	nullDefault bool
	// computed: reads fill the field, no write names it, and the table is known to have its
	// column, so an insert can read it back (see ComputedOf).
	computed bool
	// sqlType is the column type the field's tag declares, "" for none.
	sqlType string
	precise *dialect.ColumnTypes // the column types of a gorm precision:, or nil
	named   bool                 // the field's type names the column type (see NamedColumnType), and the tag has neither type: nor codec:
	// goType is the canonical Go type name of what the column stores, when the field
	// declares no SQL type; "" when that is for the codec to say.
	goType string
	// textBytes: the column stores text, which the Value method of the field's type
	// returns as bytes, such as the output of json.Marshal.
	textBytes bool
	zone      *time.Location // the zone a time column's wall clocks are in, or nil
	// access is the field's read and write permissions. A field reads never fill
	// (orm writeonly, gorm ->:false) is left out of ReadColumnsOf, and a value
	// arriving for it is discarded; it stays filterable.
	access Access
	// created: the field holds the time its row was created (see keepsCreateTime).
	created bool
	zero    zeroDefault // what an insert stores for the zero value
	// untagged: the field has no db, orm or gorm tag.
	untagged bool
}

type plan struct {
	typ    reflect.Type
	fields []field
	byDB   map[string]int // db column name -> index into fields
	err    error          // the first misshaped column tag, reported by every read and write
	// tagErr is the first error of the tags' options, without the prefix of a front-end (see
	// TagErrorOf). It makes the type unusable as a model, but not as the shape of a result.
	tagErr error
	// unstorable are the fields whose type not every backend stores, in field
	// order. One the backend doesn't store makes the type unusable as a model there,
	// but not as the shape of a result, whose driver may scan the field itself.
	unstorable []*UnstorableError
	marks      bool  // some field has marks
	counters   []int // the indexes in fields of the counters (see CountersOf)
	zeroRules  []int // the indexes in fields of those with a rule for the zero value (see resolveZeroDefaults)
	zoned      bool  // a field has a zone
}

// modelErr is the error that makes p's type unusable as a model on d, or nil. A
// nil d is a backend with no column types of its own.
func (p *plan) modelErr(d dialect.Dialect) error {
	if p.err != nil {
		return p.err
	}
	if p.tagErr != nil {
		return fmt.Errorf("liteorm: %w", p.tagErr)
	}
	for _, ue := range p.unstorable {
		if !ue.StoredOn(d) {
			return fmt.Errorf("liteorm: model %s: %w", p.typ.Name(), ue)
		}
	}
	return nil
}

// cache holds one scan plan per type, derived under the current naming
// configuration.
var cache GenCache[reflect.Type, *plan]

// planForType returns the cached scan plan for a struct type known only at
// runtime. It backs the reflection-based loaders (nested eager load) that cannot
// name the target as a type parameter.
func planForType(t reflect.Type) *plan {
	// Every bound value looks its column up here, so a hit makes no closure.
	if p, ok := cache.Lookup(t); ok {
		return p
	}
	return cache.Get(t, func() *plan { return buildPlan(t) })
}

func buildPlan(t reflect.Type) *plan {
	p := &plan{typ: t, byDB: map[string]int{}}
	if t.Kind() != reflect.Struct {
		p.err = fmt.Errorf("liteorm: model type %s is not a struct", t)
		return p
	}
	hidden, hiddenSoft := ShadowedIn(t), HiddenSoftDeletes(t)
	gormModel := false // a column has a gorm tag
	var walk func(rt reflect.Type, prefix []int, colPrefix string)
	walk = func(rt reflect.Type, prefix []int, colPrefix string) {
		for i := range rt.NumField() {
			sf := rt.Field(i)
			if !Flattened(sf) {
				continue
			}
			ft := sf.Type
			idx := append(slices.Clone(prefix), i)
			// Flatten embedded structs (anonymous, or named+`embedded`) with prefix.
			if ep, emb := EmbeddedInfo(sf); emb {
				p.refuse(UnknownOption(sf, false))
				walk(derefType(ft), idx, colPrefix+ep)
				continue
			}
			// Association fields are not scalar columns; the orm handles them.
			if hidden.Has(idx) {
				continue
			}
			if IsRelationField(sf) {
				if _, decided := RelationFromTags(sf.Tag); !decided {
					p.refuse(UnknownOption(sf, false))
				}
				continue
			}
			ci, err := ResolveModelColumn(t, sf, colPrefix)
			if ue, ok := errors.AsType[*UnstorableError](err); ok {
				p.unstorable = append(p.unstorable, ue)
				err = nil
			}
			if err != nil {
				if p.err == nil {
					p.err = fmt.Errorf("liteorm: model %s: %w", t.Name(), err)
				}
				continue
			}
			if ci.Skip {
				continue
			}
			name := colPrefix + ci.Name
			p.refuse(p.checkColumn(name, idx))
			p.byDB[name] = len(p.fields)
			p.zoned = p.zoned || ci.Zone != nil
			f := field{index: idx, typ: ft, db: name, pk: ci.PK, auto: ci.Auto, asked: ci.Asked, codec: codecFor(ci.Codec), sqlType: declaredType(sf), zone: ci.Zone, access: FieldAccess(sf), created: keepsCreateTime(sf)}
			opts := schemaOptions(sf)
			p.refuse(checkColumnTag(sf, ci, colPrefix, opts))
			f.notNull = (ci.PK || opts.on(OptNotNull)) && !softDeletes(sf, name, hiddenSoft)
			f.nullDefault = IsNullDefault(opts.value(OptDefault))
			f.computed = f.access == Access{Read: true} && (!unmigrated(opts) || opts.value(OptDefault) != "")
			f.named = typeOption(sf) == "" && f.codec == nil && NamesColumnType(ft)
			stored := ColumnGoType(ft)
			f.textBytes = f.codec == nil && goclass.Of(stored) == goclass.Text && returnsBytes(ft)
			if g, ok := GenericTypeName(typeOption(sf), stored); ok {
				f.goType = g
			} else if f.codec == nil {
				f.goType = stored
			}
			if !f.named {
				f.precise = GormPrecision(sf, f.goType, ci.Zone != nil)
			}
			_, db := TagDB.Lookup(sf)
			f.untagged = !db && opts.kind == ""
			gormModel = gormModel || opts.kind == TagGorm
			f.zero = zeroDefaultOf(&f, sf, opts)
			p.fields = append(p.fields, f)
		}
	}
	walk(t, nil, "")
	p.resolveCounters()
	p.resolveZeroDefaults(gormModel)
	p.marks = slices.ContainsFunc(p.fields, func(f field) bool { return f.marks() })
	return p
}

// resolveCounters clears the auto-increment mark of the columns of a primary key with more
// than one, which are caller-assigned, so inserts write them and read none back. One whose
// tag asks for it keeps the mark. It then lists p's counters.
func (p *plan) resolveCounters() {
	keys := 0
	for i := range p.fields {
		if p.fields[i].pk {
			keys++
		}
	}
	for i := range p.fields {
		f := &p.fields[i]
		if f.pk && keys > 1 && !f.asked {
			p.refuse(p.checkPart(f))
			f.auto, f.zero = false, zeroDefault{}
		}
		if f.auto && (!f.pk || keys > 1) {
			p.counters = append(p.counters, i)
		}
	}
}

// CountersOf returns the counters of the model t in field order: the auto-increment columns
// that are only a part of the primary key, or outside it. An insert writes a counter when
// its field is set, and leaves it to the database otherwise.
func CountersOf(t reflect.Type) []string {
	p := planForType(t)
	var cols []string
	for _, i := range p.counters {
		cols = append(cols, p.fields[i].db)
	}
	return cols
}

// ComputedOf returns the columns of the model t that the database computes, in field order:
// those of the fields that are read and never written (orm readonly, gorm -> or <-:false).
// A field that is also left out of migrations is one only when it has a default:, since
// otherwise it can be a value that a query of the program computes, which the table doesn't
// have.
func ComputedOf(t reflect.Type) []string {
	return planForType(t).columns(func(f *field) bool { return f.computed })
}

// unmigrated reports whether a field with the options opts is left out of migrations.
func unmigrated(opts tagOptions) bool {
	ignore, _ := ParseGormIgnore(opts.value(OptIgnore))
	return opts.on(OptNoMigrate) || ignore == GormIgnoreMigration
}

// GeneratedPartOf returns the first column of the composite primary key of the model t that
// is a counter, or "" when it has none.
func GeneratedPartOf(t reflect.Type) string {
	if f := planForType(t).generatedPart(); f != nil {
		return f.db
	}
	return ""
}

func (p *plan) generatedPart() *field {
	for _, i := range p.counters {
		if p.fields[i].pk {
			return &p.fields[i]
		}
	}
	return nil
}

// WritesAutoIncrement reports whether an insert that writes the columns cols of the model t,
// and leaves the columns unset to the database, gives the auto-increment column of the table
// a value.
func WritesAutoIncrement(t reflect.Type, cols, unset []string) bool {
	in := func(cols []string) func(string) bool {
		return func(c string) bool { return slices.Contains(cols, c) }
	}
	counters := CountersOf(t)
	if pk, ok := AutoPrimaryKey(t); ok && !slices.Contains(counters, pk) {
		return slices.Contains(cols, pk)
	}
	return slices.ContainsFunc(counters, in(cols)) && !slices.ContainsFunc(counters, in(unset))
}

// isSet reports whether the field of the struct rv holds a value other than its zero value.
// A pointer to 0 is none for a column the database counts up, since MySQL generates a number
// for 0 where other servers store it.
func (f *field) isSet(rv reflect.Value) bool {
	fv, err := rv.FieldByIndexErr(f.index)
	return err == nil && !fv.IsZero() && (!f.auto || !reflect.Indirect(fv).IsZero())
}

// WithoutKeptCounters returns cols, the columns of an update, without the counters that it
// leaves as they are: the ones that the struct rv doesn't set, and all of them where the
// server refuses to change one. A counter for which named returns true stays.
func WithoutKeptCounters(d dialect.Dialect, rv reflect.Value, cols []string, named func(col string) bool) []string {
	p := planForType(rv.Type())
	fixed := d.Features().Has(dialect.FeatIdentityInsert)
	for _, i := range p.counters {
		f := &p.fields[i]
		if (fixed || !f.isSet(rv)) && slices.Contains(cols, f.db) && !named(f.db) {
			cols = slices.DeleteFunc(slices.Clone(cols), func(c string) bool { return c == f.db })
		}
	}
	return cols
}

// ModelErrorOf returns the error that makes t unusable as a model on d — a
// misshaped column tag, a wrong option in one (see TagErrorOf), or a field with no codec
// whose type d doesn't store (see UnstorableError) — or nil. Every encode of a t returns
// it, and every scan only the first of them, since a result type may have the others. The query
// front-end checks it before building SQL so nothing executes.
func ModelErrorOf(t reflect.Type, d dialect.Dialect) error { return planForType(t).modelErr(d) }

// codecFor resolves a codec name to its registered Codec. A named-but-
// unregistered codec resolves to a lateCodec, which looks the name up again at
// each use: until the codec is registered every read and write of the field
// fails loudly rather than being silently skipped, and once it is registered
// (the contract is to register codecs during init, before first use) the cached
// plan uses it.
func codecFor(name string) codec.Codec {
	if name == "" {
		return nil
	}
	if c, ok := codec.Get(name); ok {
		return c
	}
	return lateCodec{name: name}
}

// lateCodec is a codec name that was not registered when its plan was built.
type lateCodec struct{ name string }

func (l lateCodec) Encode(v any) (any, error) {
	c, ok := codec.Get(l.name)
	if !ok {
		return nil, unregisteredErr(l.name)
	}
	return c.Encode(v)
}

func (l lateCodec) Decode(src any, dst any) error {
	c, ok := codec.Get(l.name)
	if !ok {
		return fmt.Errorf("liteorm: decode: %w", unregisteredErr(l.name))
	}
	return c.Decode(src, dst)
}

// StorageKind is the registered codec's storage kind, or text while the codec
// is not registered.
func (l lateCodec) StorageKind() codec.StorageKind {
	if c, ok := codec.Get(l.name); ok {
		return codec.StorageKindOf(c)
	}
	return codec.StorageText
}

// Deterministic reports whether the registered codec says it is deterministic.
func (l lateCodec) Deterministic() bool {
	c, ok := codec.Get(l.name)
	return ok && codec.IsDeterministic(c)
}

// unregisteredErr is the unregistered-codec message without a prefix:
// EncodeValuesOf wraps an Encode error with the column, and lateCodec.Decode adds
// the prefix itself.
func unregisteredErr(name string) error {
	return fmt.Errorf("codec %q is not registered (register it during init, before first use)", name)
}

// cursor reads the rows of one result set into values of a plan's type:
//
//	for c.next() { … c.scan(rv) … }
//	if err := c.err(); err != nil { … }
//
// Its binding slice and its skip target are reused across rows, so a multi-row
// read allocates them once, not per row.
type cursor struct {
	p    *plan
	rows Rows
	cols []string
	dest []any // one scan target per column, rebound for each row
	skip any   // receives, and discards, the columns no readable field maps to

	nulls nullRule
	held  []heldField // the fields of the row that a NULL may be read for by nulls

	keyed  bool // the column keyCol goes to key instead of a field
	keyCol string
	key    any

	// mismatch is the error of the result's columns under the cursor's Check. It
	// ends the read after the first Next, so a failure the driver only reports
	// there comes first.
	mismatch error
}

// cursor returns a cursor that reads rows in mode, or the plan's own error, or the
// error of reading the columns.
func (p *plan) cursor(rows Rows, mode Mode) (*cursor, error) {
	if p.err != nil {
		return nil, p.err
	}
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	c := &cursor{p: p, rows: rows, cols: cols, dest: make([]any, len(cols)), mismatch: p.mismatch(cols, mode.Check)}
	if mode.NullAsZero {
		c.nulls = nullZeroes
	}
	return c, nil
}

// keyedCursor is cursor for rows whose column keyCol goes to the cursor's key
// instead of a field, and is exempt from the mode's check.
func (p *plan) keyedCursor(rows Rows, keyCol string, mode Mode) (*cursor, error) {
	c, err := p.cursor(rows, Mode{NullAsZero: mode.NullAsZero})
	if err != nil {
		return nil, err
	}
	c.keyed, c.keyCol = true, keyCol
	fields := slices.DeleteFunc(slices.Clone(c.cols), func(col string) bool { return col == keyCol })
	c.mismatch = p.mismatch(fields, mode.Check)
	return c, nil
}

// next advances to the next row; it reports false at the end of the rows and on
// an error, which err returns.
func (c *cursor) next() bool { return c.rows.Next() && c.mismatch == nil }

// err returns the error that ended the rows, or the mismatch of their columns.
func (c *cursor) err() error { return cmp.Or(c.rows.Err(), c.mismatch) }

// scan reads the current row into rv, a value of the plan's type.
func (c *cursor) scan(rv reflect.Value) error {
	for i, col := range c.cols {
		if c.keyed && col == c.keyCol {
			c.dest[i] = &c.key
		} else {
			c.bind(i, rv)
		}
	}
	return c.read()
}

// bind makes column i of the next read go to its field of rv.
func (c *cursor) bind(i int, rv reflect.Value) {
	c.dest[i] = c.p.dest(rv, c.cols[i], &c.skip, c.nulls)
	if c.nulls == nullFails {
		return
	}
	switch c.dest[i].(type) {
	case codecScanner, zoneScanner, boolScanner, *any:
		return
	}
	// The driver scans into the field, or the field scans itself. A pointer to its type
	// takes the NULL, and a value moves to the field after the read.
	fv := reflect.ValueOf(c.dest[i]).Elem()
	_, scans := c.dest[i].(sql.Scanner)
	if t := fv.Type(); c.nulls == nullZeroes && (isNullWrapper(t) || !scans && zeroIsNull(t)) {
		return
	}
	p := reflect.New(reflect.PointerTo(fv.Type()))
	c.dest[i] = p.Interface()
	c.held = append(c.held, heldField{ptr: p.Elem(), dst: fv, scans: scans})
}

// read scans the current row into what the columns are bound to.
func (c *cursor) read() error {
	err := c.rows.Scan(c.dest...)
	for _, h := range c.held {
		if err != nil {
			break
		}
		switch {
		case !h.ptr.IsNil():
			h.dst.Set(h.ptr.Elem())
		case c.nulls == nullZeroes && h.scans && h.dst.Addr().Interface().(sql.Scanner).Scan(nil) == nil:
			// The type has a value for NULL. One that refuses it can't hold it.
		default:
			c.nulls.take(h.dst)
		}
	}
	c.held = c.held[:0]
	return err
}

// heldField is a field whose value is read through ptr, a pointer to its type that
// is nil after a NULL. scans marks one whose type is a sql.Scanner.
type heldField struct {
	ptr, dst reflect.Value
	scans    bool
}

// nullRule is what a NULL does to a field that can't hold one.
type nullRule uint8

const (
	// nullFails makes it an error. It is the zero value.
	nullFails nullRule = iota
	// nullZeroes sets the field to its zero value.
	nullZeroes
	// nullKeeps leaves the field, whatever its type, as it is.
	nullKeeps
)

// take applies the rule to dst and reports whether it settles the NULL.
func (n nullRule) take(dst reflect.Value) bool {
	if n == nullZeroes {
		dst.SetZero()
	}
	return n != nullFails
}

// All collects every row of rows as a typed T, an empty slice when there is none, or returns
// nil and the error that stopped it part way. It reads the rows in mode, and closes them.
func All[T any](rows Rows, mode Mode) ([]T, error) {
	out := []T{}
	if err := AllInto(rows, &out, mode); err != nil {
		return nil, err
	}
	return out, nil
}

// MustBeModel panics unless t is model. The front-ends know the type of a model at runtime
// only, and take a pointer to one or more of its structs as an any. They check with this
// that it is one to the right type, which the methods of their generic types see to, unless
// a program converted one of those to another, as a *SelectBuilder[A] to a *SelectBuilder[B].
func MustBeModel(model, t reflect.Type) {
	if t != model {
		panic(fmt.Sprintf("liteorm: a value of type %v where the model is %v", t, model))
	}
}

// AllInto appends every row of rows to the slice of structs that out points to, up to the
// error that stops it. It reads the rows in mode, and closes them.
func AllInto(rows Rows, out any, mode Mode) error {
	defer func() { _ = rows.Close() }()
	v := reflect.ValueOf(out).Elem()
	c, err := planForType(v.Type().Elem()).cursor(rows, mode)
	if err != nil {
		return err
	}
	for n := v.Len(); c.next(); n++ {
		v.Grow(1)
		v.SetLen(n + 1)
		if err := c.scan(v.Index(n)); err != nil {
			return err
		}
	}
	return c.err()
}

// First reads the first row of rows into the struct that dst points to and reports whether
// there is one. With an error the struct is zero. It reads the rows in mode, and closes them.
func First(rows Rows, dst any, mode Mode) (found bool, err error) {
	defer func() { _ = rows.Close() }()
	v := reflect.ValueOf(dst).Elem()
	c, err := planForType(v.Type()).cursor(rows, mode)
	if err != nil {
		return false, err
	}
	for err == nil && c.next() {
		if !found {
			found, err = true, c.scan(v)
		}
	}
	if err = cmp.Or(err, c.err()); err != nil {
		v.SetZero()
		return false, err
	}
	return found, nil
}

// Each reads each row into the struct that dst points to and then calls yield, until that
// returns false. The struct is zero before each row, and when yield gets the error that ends
// the rows. A driver goes on handing out the rows it has buffered after ctx, the context the
// rows were queried with, is done; Each does not: it yields ctx's error in place of the next
// row and ends. It reads the rows in mode, and closes them.
func Each(ctx context.Context, rows Rows, dst any, mode Mode, yield func(error) bool) {
	defer func() { _ = rows.Close() }()
	v := reflect.ValueOf(dst).Elem()
	c, err := planForType(v.Type()).cursor(rows, mode)
	if err != nil {
		yield(err)
		return
	}
	for c.next() {
		v.SetZero()
		err := c.scan(v)
		if ctxErr := ctx.Err(); ctxErr != nil { // after the scan, which fails too once ctx is done
			v.SetZero()
			yield(ctxErr)
			return
		}
		if !yield(err) {
			return
		}
	}
	if err := c.err(); err != nil {
		v.SetZero()
		yield(err)
	}
}

// Scalars collects a single-column result as []V — the backing for query.Pluck
// and for query.Raw of a type read from one column (see OneColumn). It scans
// through scanDest, so a bool column from a driver that returns an integer
// (modernc SQLite) still lands in a bool V. It returns an empty slice for no rows, and nil with an error;
// a result of several columns is one, with rows or without. It closes rows.
func Scalars[V any](rows Rows) ([]V, error) {
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	if len(cols) > 1 {
		return nil, fmt.Errorf("liteorm: a %s is read from a single column, but the result has %d", reflect.TypeFor[V](), len(cols))
	}
	out := []V{}
	for rows.Next() {
		var v V
		if err := rows.Scan(scanDest(reflect.ValueOf(&v).Elem(), nullFails)); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Into scans the current row of rows into the struct rv. The caller controls
// Next/Close. Used to read the generated key an INSERT ... RETURNING returns back into
// the model, whose other fields it leaves alone.
func Into(rows Rows, rv reflect.Value) error {
	c, err := planForType(rv.Type()).cursor(rows, Mode{})
	if err != nil {
		return err
	}
	return c.scan(rv)
}

// IntoSkipNull is Into for the defaults of a row just inserted. The row is written by
// then, so a NULL is no error: it leaves the field as it is.
func IntoSkipNull(rows Rows, rv reflect.Value) error {
	c, err := planForType(rv.Type()).cursor(rows, Mode{})
	if err != nil {
		return err
	}
	c.nulls = nullKeeps
	return c.scan(rv)
}

// dest returns the scan target for column c of a row read into rv: the field's
// address (through its codec, if any), or skip for a column no readable field
// maps to. A target that is a sql.Scanner of this package settles a NULL by nulls.
func (p *plan) dest(rv reflect.Value, c string, skip *any, nulls nullRule) any {
	fi, ok := p.byDB[c]
	if !ok || !p.fields[fi].access.Read {
		return skip
	}
	f := &p.fields[fi]
	fv := fieldByIndexAlloc(rv, f.index)
	if f.codec != nil {
		return codecScanner{p: p, f: f, dst: fv, nulls: nulls}
	}
	if f.zone != nil {
		return zoneScanner{zone: f.zone, dst: fv, nulls: nulls}
	}
	return scanDest(fv, nulls)
}

// codecScanner decodes a column value into a codec'd field. It is the read twin
// of EncodeValuesOf, and rides the same sql.Scanner path the bool adapter proves
// works across every backend. NULL is the codec's to read when it is a
// codec.NullDecoder; otherwise it zeroes a field whose zero value stands for it
// and is for nulls to settle for any other, as it is for a field without a codec.
type codecScanner struct {
	p     *plan
	f     *field
	dst   reflect.Value
	nulls nullRule
}

func (s codecScanner) Scan(src any) error {
	if src != nil {
		return s.f.codec.Decode(src, s.dst.Addr().Interface())
	}
	if nd, ok := nullDecoder(s.f.codec); ok {
		err := nd.DecodeNull(s.dst.Addr().Interface())
		if err != nil && s.nulls == nullZeroes {
			s.dst.SetZero()
			return nil
		}
		return err
	}
	if s.nulls.take(s.dst) {
		return nil
	}
	if t := s.dst.Type(); !zeroIsNull(t) {
		return fmt.Errorf("liteorm: column %q is NULL, which field %s, a %s, cannot hold; make it a *%s", s.f.db, s.p.typ.FieldByIndex(s.f.index).Name, t, t)
	}
	s.dst.SetZero()
	return nil
}

// nullDecoder returns c as a codec.NullDecoder, if it is one.
func nullDecoder(c codec.Codec) (codec.NullDecoder, bool) {
	if l, ok := c.(lateCodec); ok {
		if c, ok = codec.Get(l.name); !ok {
			return nil, false
		}
	}
	nd, ok := c.(codec.NullDecoder)
	return nd, ok
}

// scanDest returns a scan target for a field, wrapping bool fields so a driver
// that returns an integer (e.g. SQLite over modernc, which has no bool type)
// still scans into them. nulls settles a NULL for a bool.
func scanDest(fv reflect.Value, nulls nullRule) any {
	if fv.Kind() == reflect.Bool || (fv.Kind() == reflect.Pointer && fv.Type().Elem().Kind() == reflect.Bool) {
		return boolScanner{v: fv, nulls: nulls}
	}
	return fv.Addr().Interface()
}

// boolScanner reads a driver value into a bool (or *bool) field, as toBool does. NULL
// sets a *bool to nil and is for nulls to settle for a bool, as it is for every other
// type that cannot hold it.
type boolScanner struct {
	v     reflect.Value
	nulls nullRule
}

// ScansItself marks b as a typedarg.OwnScanner.
func (boolScanner) ScansItself() {}

func (b boolScanner) Scan(src any) error {
	if src == nil {
		if b.nulls.take(b.v) {
			return nil
		}
		if b.v.Kind() != reflect.Pointer {
			return fmt.Errorf("liteorm: converting NULL to %s is unsupported; use a *bool or a sql.NullBool", b.v.Type())
		}
		b.v.SetZero()
		return nil
	}
	bv, err := toBool(src)
	if err != nil {
		return err
	}
	if b.v.Kind() == reflect.Pointer {
		nb := reflect.New(b.v.Type().Elem())
		nb.Elem().SetBool(bv)
		b.v.Set(nb)
	} else {
		b.v.SetBool(bv)
	}
	return nil
}

// AllReflect collects every row as a value of struct type elem, returning a
// reflect.Value of kind slice ([]elem). It is the reflection twin of All, used by
// the orm's nested loader where the target type is only known at runtime. With an
// error the slice is empty. It reads the rows in mode, and closes them.
func AllReflect(rows Rows, elem reflect.Type, mode Mode) (reflect.Value, error) {
	defer func() { _ = rows.Close() }()
	none := reflect.MakeSlice(reflect.SliceOf(elem), 0, 0)
	c, err := planForType(elem).cursor(rows, mode)
	if err != nil {
		return none, err
	}
	out := none
	for c.next() {
		v := reflect.New(elem).Elem()
		if err := c.scan(v); err != nil {
			return none, err
		}
		out = reflect.Append(out, v)
	}
	if err := c.err(); err != nil {
		return none, err
	}
	return out, nil
}

// AllKeyedReflect is AllReflect for rows that carry an association key in
// keyCol beside the columns of elem: it returns the keys aligned with the
// slice ([]elem) reflect.Value. Used by nested many-to-many eager loading. With
// an error both are empty. It reads the rows in mode, whose check leaves keyCol out,
// and closes them.
func AllKeyedReflect(rows Rows, keyCol string, elem reflect.Type, mode Mode) (keys []any, items reflect.Value, err error) {
	defer func() { _ = rows.Close() }()
	none := reflect.MakeSlice(reflect.SliceOf(elem), 0, 0)
	c, err := planForType(elem).keyedCursor(rows, keyCol, mode)
	if err != nil {
		return nil, none, err
	}
	items = none
	for c.next() {
		v := reflect.New(elem).Elem()
		if err := c.scan(v); err != nil {
			return nil, none, err
		}
		keys = append(keys, c.key) // append copies the interface value; c.key is reused next row
		items = reflect.Append(items, v)
	}
	if err := c.err(); err != nil {
		return nil, none, err
	}
	return keys, items, nil
}

// ColumnsOf returns the db column names of the model t in field order. When skipAuto is
// true, an auto-increment primary key is omitted (for INSERT). It is the
// full column set, whatever each field's permissions: the set filters and
// explicitly named columns are validated against.
func ColumnsOf(t reflect.Type, skipAuto bool) []string {
	p := planForType(t)
	return p.columns(func(f *field) bool { return !skipAuto || !p.isAutoKey(f) })
}

// CreateColumnsOf returns the columns an insert of a whole t writes, in field
// order: every column but the auto-increment key, unless the model has it written when it is
// set, and the fields that are not creatable (orm readonly, gorm -> or <-:false, update-only
// <-:update). A row leaves out those that it doesn't set and the server fills (see SettleZeros).
func CreateColumnsOf(t reflect.Type) []string {
	p := planForType(t)
	return p.columns(func(f *field) bool { return (!p.isAutoKey(f) || f.zero.rule != zeroStored) && f.access.Create })
}

// UpdateColumnsOf returns the columns an update of a whole t sets, in field
// order: every column but the auto-increment key and the fields that are not
// updatable (orm readonly, gorm -> or <-:false, create-only <-:create). The counters
// outside the key are among them; see WithoutKeptCounters for those a row leaves out.
func UpdateColumnsOf(t reflect.Type) []string {
	return planForType(t).columns(func(f *field) bool { return (!f.auto || !f.pk) && f.access.Update })
}

// CreateTimeColumnsOf returns the columns of t that hold the time their row was created (orm
// autocreatetime), but for one that holds the time of its last update as well. An upsert
// updates them only when it is told to.
func CreateTimeColumnsOf(t reflect.Type) []string {
	return planForType(t).columns(func(f *field) bool { return f.created })
}

// columns returns the db names of p's fields that keep accepts, in field order.
func (p *plan) columns(keep func(*field) bool) []string {
	cols := make([]string, 0, len(p.fields))
	for i := range p.fields {
		if keep(&p.fields[i]) {
			cols = append(cols, p.fields[i].db)
		}
	}
	return cols
}

// ValuesOf returns the field values of the struct rv for the given db columns, in order. It
// does NOT apply field codecs — it is for raw field reads (keyset cursors,
// zero-checks, the keys KeyRowOf takes). Use EncodeValuesOf for values bound into
// a column on the write path.
func ValuesOf(rv reflect.Value, cols []string) []any {
	p := planForType(rv.Type())
	out := make([]any, len(cols))
	for i, c := range cols {
		if fi, ok := p.byDB[c]; ok {
			out[i] = fieldByIndexAlloc(rv, p.fields[fi].index).Interface()
		}
	}
	return out
}

// EncodeValuesOf is the write-path twin of ValuesOf: it returns the field values of rv for
// the given columns, applying each codec'd field's Encode so the bound value is
// the stored representation. A nil pointer field stores NULL (it is not encoded), and so
// does a value the codec encodes as nothing (see stored).
// A value for a column whose field declares its type or zone is marked for d
// (MarkArgOf).
// A codec error — including a named-but-unregistered codec — is returned.
func EncodeValuesOf(d dialect.Dialect, rv reflect.Value, cols []string) ([]any, error) {
	return planForType(rv.Type()).encode(d, rv, cols)
}

func (p *plan) encode(d dialect.Dialect, rv reflect.Value, cols []string) ([]any, error) {
	if err := p.modelErr(d); err != nil {
		return nil, err
	}
	out := make([]any, len(cols))
	for i, c := range cols {
		fi, ok := p.byDB[c]
		if !ok {
			continue
		}
		f := &p.fields[fi]
		fv := fieldByIndexAlloc(rv, f.index)
		if f.codec == nil {
			out[i] = fv.Interface()
			continue
		}
		if fv.Kind() == reflect.Pointer && fv.IsNil() {
			continue // a nil pointer field stores NULL, not an encoded zero
		}
		enc, err := f.codec.Encode(fv.Interface())
		if err != nil {
			return nil, fmt.Errorf("liteorm: encode column %q: %w", c, err)
		}
		out[i] = f.stored(fv.Interface(), enc)
	}
	p.mark(d, cols, out)
	return out, nil
}

// nothingEncoder is a codec with an encoded form that says there is no value, such as the
// null of JSON.
type nothingEncoder interface {
	// EncodesNothing reports whether stored, what Encode returned for v, is that form.
	EncodesNothing(v, stored any) bool
}

// stored returns what a write stores for v, which the codec of f encodes as enc: NULL for
// the form that says there is none, when the column and the field can hold a NULL, else enc.
func (f *field) stored(v, enc any) any {
	if c, ok := f.codec.(nothingEncoder); ok && !f.notNull && zeroIsNull(f.typ) && c.EncodesNothing(v, enc) {
		return nil
	}
	return enc
}

// PrimaryKeysOf returns the db column names of the primary key of the model t in
// declaration order (one element for a simple key, more for a composite key).
func PrimaryKeysOf(t reflect.Type) []string {
	p := planForType(t)
	var out []string
	for _, f := range p.fields {
		if f.pk {
			out = append(out, f.db)
		}
	}
	return out
}

// AutoPrimaryKey returns the column name of the primary key of t that the database
// generates: a single auto-increment column, or the generated part of a composite key. These
// are the only cases where an INSERT has a database-generated key to read back.
func AutoPrimaryKey(t reflect.Type) (string, bool) {
	p := planForType(t)
	if f := p.keyField(); f != nil && f.auto {
		return f.db, true
	}
	return "", false
}

// isAutoKey reports whether f is a primary key of one column that the database generates.
func (p *plan) isAutoKey(f *field) bool {
	return f.auto && f.pk && p.generatedPart() == nil
}

// keyField returns the field that stands for the primary key of p: the generated part of a
// composite one, else the first, or nil when p has none.
func (p *plan) keyField() *field {
	if f := p.generatedPart(); f != nil {
		return f
	}
	if i := slices.IndexFunc(p.fields, func(f field) bool { return f.pk }); i >= 0 {
		return &p.fields[i]
	}
	return nil
}

// SetPrimaryKey assigns id into the integer (or pointer-to-integer) primary-key
// field of the struct rv, the generated one of a composite key, after an INSERT that
// reports generated keys as integers.
func SetPrimaryKey(rv reflect.Value, id int64) {
	if f := planForType(rv.Type()).keyField(); f != nil {
		f.setInteger(rv, id)
	}
}

// SetInteger assigns id into the integer (or pointer-to-integer) field of the struct rv for
// the column col.
func SetInteger(rv reflect.Value, col string, id int64) {
	p := planForType(rv.Type())
	if i, ok := p.byDB[col]; ok {
		p.fields[i].setInteger(rv, id)
	}
}

func (f *field) setInteger(rv reflect.Value, id int64) {
	fv := fieldByIndexAlloc(rv, f.index)
	if fv.Kind() == reflect.Pointer && isIntKind(fv.Type().Elem().Kind()) {
		fv.Set(reflect.New(fv.Type().Elem()))
		fv = fv.Elem()
	}
	switch {
	case fv.CanInt():
		fv.SetInt(id)
	case fv.CanUint():
		fv.SetUint(uint64(id))
	}
}

// PrimaryKeyValue returns v's primary-key field value (int64, string, …) as an any
// — the read counterpart of SetPrimaryKey. It reports false for a type with no
// primary key.
func PrimaryKeyValue[T any](v *T) (any, bool) { return PrimaryKeyValueOf(reflect.ValueOf(v).Elem()) }

// PrimaryKeyValueOf is PrimaryKeyValue for the struct rv, of a type known only at runtime.
func PrimaryKeyValueOf(rv reflect.Value) (any, bool) {
	f := planForType(rv.Type()).keyField()
	if f == nil {
		return nil, false
	}
	return fieldByIndexAlloc(rv, f.index).Interface(), true
}

// SortByPrimaryKey sorts vs, structs of one type, by their integer primary key, ascending.
func SortByPrimaryKey(vs []reflect.Value) {
	key := func(v reflect.Value) int64 {
		k, _ := PrimaryKeyValueOf(v)
		rv := reflect.Indirect(reflect.ValueOf(k))
		if rv.CanUint() {
			return int64(rv.Uint())
		}
		return rv.Int()
	}
	slices.SortFunc(vs, func(a, b reflect.Value) int { return cmp.Compare(key(a), key(b)) })
}

// CopyColumns sets the fields of the struct to that hold the columns cols to those of from,
// a struct of the same type.
func CopyColumns(to, from reflect.Value, cols []string) {
	p := planForType(to.Type())
	for _, c := range cols {
		if fi, ok := p.byDB[c]; ok {
			index := p.fields[fi].index
			fieldByIndexAlloc(to, index).Set(fieldByIndexAlloc(from, index))
		}
	}
}

// Clear sets the fields of the struct rv that hold the columns cols to their zero values.
func Clear(rv reflect.Value, cols []string) {
	p := planForType(rv.Type())
	for _, c := range cols {
		if fi, ok := p.byDB[c]; ok {
			fieldByIndexAlloc(rv, p.fields[fi].index).SetZero()
		}
	}
}

func fieldByIndexAlloc(v reflect.Value, index []int) reflect.Value {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v
}

func isIntKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// toSnake converts a Go field name to liteorm's native snake_case, treating a
// run of capitals as one word: "UserID" -> "user_id", "CreatedAt" ->
// "created_at", "TLSMode" -> "tlsmode". GormNaming splits such runs instead.
func toSnake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if r >= 'A' && r <= 'Z' {
			prevLower := i > 0 && rs[i-1] >= 'a' && rs[i-1] <= 'z'
			prevDigit := i > 0 && rs[i-1] >= '0' && rs[i-1] <= '9'
			if prevLower || prevDigit {
				b.WriteByte('_')
			}
			b.WriteRune(r - 'A' + 'a')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
