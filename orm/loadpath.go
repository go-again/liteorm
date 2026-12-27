package orm

import (
	"context"
	"database/sql/driver"
	"encoding"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

// LoadPath eager-loads a dotted relation path off roots, running ONE batched
// query per path segment (one per chunk of keys past the bind-argument cap, as
// in Load) — N+1-safe at every level, with no lazy loading. Each segment
// replaces its field on every parent, as Load does.
// Each segment is a Go relation field name on the type the previous segment
// produced, so "Author.Company" loads each root's Author, then each of those
// authors' Company. A self-referential relation may repeat ("Children.Children")
// for a bounded-depth tree load; depth is exactly the number of segments, so there
// is no unbounded recursion.
//
// The AfterFind hook runs for the rows of every segment, as in Load, the last segment
// first: a row's hook sees the relations the path loads on it. When a load or a hook
// fails, no parent gets the rows of that segment.
//
// Every segment excludes soft-deleted related rows, as Load does, unless
// LoadIncludeDeleted is passed, which then applies to every segment. LoadWhere and
// LoadOrderBy apply to the last segment only: they filter and order the rows the path
// names, not those it passes through. Use a Preloader to order more than one level.
func LoadPath[Root any](ctx context.Context, sess liteorm.Session, roots []Root, path string, opts ...LoadOption) error {
	return NewPreloader[Root](sess).With(path, opts...).Load(ctx, roots)
}

// Preloader plans the load of several relation paths off rows that were read already: a
// slice (Load) or one row (LoadOne). Repo.Preload loads them with the read itself. A relation that
// two paths have in common is loaded once, so With("Author").With("Author.Company") is
// two batched queries.
type Preloader[Root any] struct {
	sess liteorm.Session
	plan loadNode
}

// loadNode is a relation field to load, named by the last segment of path, with the
// options of the paths that end at it and the relations to load on its rows. The root
// node stands for the root slice.
type loadNode struct {
	field, path string
	opts        loadOpts
	next        []*loadNode
}

// NewPreloader starts a preload plan for roots of type Root on sess.
func NewPreloader[Root any](sess liteorm.Session) *Preloader[Root] {
	return &Preloader[Root]{sess: sess}
}

// With adds a dotted relation path to the plan, with the LoadPath options for that path,
// and returns the preloader for chaining. LoadWhere and LoadOrderBy filter and order the
// rows of the path's last segment, so each level gets an order from a With of its own:
//
//	With("Posts", orm.LoadOrderBy(query.Asc(Rank))).With("Posts.Comments", orm.LoadOrderBy(query.Asc(ID)))
//
// The options of several paths that end at the same relation add up. A relation that
// several paths go through includes soft-deleted rows when one of them asks for it.
func (p *Preloader[Root]) With(path string, opts ...LoadOption) *Preloader[Root] {
	p.plan.with(path, opts)
	return p
}

// with adds the relation path to the plan of which n is the root.
func (n *loadNode) with(path string, opts []LoadOption) {
	if path == "" {
		return
	}
	lo := buildLoadOpts(opts)
	for seg := range strings.SplitSeq(path, ".") {
		n = n.child(seg)
		n.opts.scope = max(n.opts.scope, lo.scope)
	}
	n.opts.where = append(n.opts.where, lo.where...)
	n.opts.order = append(n.opts.order, lo.order...)
}

// child returns n's node for the relation field, adding one if there is none.
func (n *loadNode) child(field string) *loadNode {
	if i := slices.IndexFunc(n.next, func(c *loadNode) bool { return c.field == field }); i >= 0 {
		return n.next[i]
	}
	c := &loadNode{field: field, path: strings.TrimPrefix(n.path+"."+field, ".")}
	n.next = append(n.next, c)
	return c
}

// Load loads every planned relation of roots, those of a path in order.
func (p *Preloader[Root]) Load(ctx context.Context, roots []Root) error {
	level := make([]reflect.Value, len(roots))
	for i := range roots {
		level[i] = reflect.ValueOf(&roots[i]).Elem()
	}
	return p.plan.load(ctx, p.sess, level)
}

// load loads the relations of n.next onto the struct values parents. Related rows are
// finished, with their own relations loaded and their AfterFind hook run, before they are
// assigned.
func (n *loadNode) load(ctx context.Context, sess liteorm.Session, parents []reflect.Value) error {
	if len(parents) == 0 {
		return nil // nothing to load the deeper levels for
	}
	ps, err := SchemaOfType(parents[0].Type())
	if err != nil {
		return err
	}
	for _, c := range n.next {
		rel, ok := ps.Relations[c.field]
		if !ok {
			return c.unknown(ps)
		}
		found, err := fetchRelated(ctx, sess, parents, rel, c.opts)
		if err != nil {
			return err
		}
		if err := c.load(ctx, sess, found.rows); err != nil {
			return err
		}
		if err := fireAfterFindRelated(ctx, sess, rel.Target, found.rows); err != nil {
			return err
		}
		c.assign(parents, rel, found)
	}
	return nil
}

// relatedRows are the rows a load found for one relation.
type relatedRows struct {
	rows  []reflect.Value // addressable, and each one once, however many parents it has
	owned [][]int         // for each parent, its rows as indexes into rows, in order
}

// fetchRelated runs ONE batched query (one per chunk of keys) for rel over the parent
// struct values, and returns the rows it found with the parents they belong to. It is the
// single, reflection-based implementation of eager loading that Load, LoadPath and
// Preloader run through loadNode.load.
func fetchRelated(ctx context.Context, sess liteorm.Session, parents []reflect.Value, rel *Relation, opts loadOpts) (found relatedRows, err error) {
	ps, err := SchemaOfType(parents[0].Type())
	if err != nil {
		return found, err
	}
	cs, err := SchemaOfType(rel.Target)
	if err != nil {
		return found, err
	}
	if rel.Kind == RelManyToMany {
		return fetchRelatedM2M(ctx, sess, parents, rel, ps, cs, opts)
	}

	ownerField := ps.fieldByColumn(rel.OwnerKey)
	targetField := cs.fieldByColumn(rel.TargetKey)
	if ownerField == nil || targetField == nil {
		return found, fmt.Errorf("orm: relation %q has unresolved join columns", rel.GoName)
	}

	norm := relationKey
	switch {
	case ownerField.Codec != "" && ownerField.Codec == targetField.Codec, holdsUUID(ownerField):
		norm = storedKey(ps, ownerField)
	case holdsUUID(targetField):
		norm = storedKey(cs, targetField)
	}
	byKey, ownerVals, err := groupByOwnerKey(sess, parents, ownerField, norm)
	if err != nil {
		return found, err
	}
	children := reflect.MakeSlice(reflect.SliceOf(rel.Target), 0, 0)
	extra := 0 // the arguments relationQuery binds besides the IN list
	if rel.PolymorphicType != "" {
		extra++
	}
	for chunk := range slices.Chunk(ownerVals, opts.chunk(sess.Dialect(), extra)) {
		q, args, err := relationQuery(sess, rel, cs, chunk, opts)
		if err != nil {
			return found, err
		}
		got, err := fetchChildren(ctx, sess, q, args, rel.Target)
		if err != nil {
			return found, err
		}
		children = reflect.AppendSlice(children, got)
	}
	keys := make([]reflect.Value, children.Len())
	for ci := range keys {
		keys[ci] = children.Index(ci).FieldByIndex(targetField.GoIndex)
	}
	return matchOwners(len(parents), rel, byKey, keys, children, norm, nil)
}

// relationQuery builds the batched SELECT of a has-many, has-one, belongs-to or
// polymorphic relation: the columns a read of the target fills (as Repo reads
// select them), of the target rows whose TargetKey is one of ownerVals (and
// whose type column names the owner, for a polymorphic relation), in the
// soft-delete scope and with the caller's filters and order.
func relationQuery(sess liteorm.Session, rel *Relation, cs *Schema, ownerVals []any, opts loadOpts) (string, []any, error) {
	d := sess.Dialect()
	order, err := opts.orderBy(sess, rel, cs)
	if err != nil {
		return "", nil, err
	}
	keys, err := scan.KeysOf(d, cs.Type, rel.TargetKey, ownerVals)
	if err != nil {
		return "", nil, err
	}
	sel := sqlgen.Select{
		Table:   cs.Table,
		Columns: readColumnsOf(rel.Target, cs.Table),
		Where:   []sqlgen.Expr{{SQL: inClause(d, rel.TargetKey, len(keys)), Args: keys}},
	}
	if rel.PolymorphicType != "" { // constrain to this owner type — the table is shared
		sel.Where = append(sel.Where, sqlgen.Expr{
			SQL:  string(d.QuoteIdent(nil, rel.PolymorphicType)) + " = ?",
			Args: scan.MarkArgsOf(d, cs.Type, rel.PolymorphicType, []any{rel.PolymorphicValue}),
		})
	}
	if pred, ok := softDeletePredicate(d, cs, opts.scope, ""); ok {
		sel.Where = append(sel.Where, sqlgen.Expr{SQL: pred})
	}
	sel.Where = append(sel.Where, opts.where...) // caller filters (one query, still N+1-safe)
	sel.OrderBy = order
	return sel.Build(d)
}

// readColumnsOf returns the columns a read of t fills, qualified by table:
// a field that is not readable is left out, and so is any column of the
// table that t does not map.
func readColumnsOf(t reflect.Type, table string) []sqlgen.Column {
	cols := scan.ReadColumnsOf(t)
	out := make([]sqlgen.Column, len(cols))
	for i, c := range cols {
		out[i] = sqlgen.Column{Table: table, Name: c}
	}
	return out
}

// fetchChildren runs q and scans its rows into a slice of target values.
func fetchChildren(ctx context.Context, sess liteorm.Session, q string, args []any, target reflect.Type) (reflect.Value, error) {
	rows, err := sess.Query(ctx, q, args...)
	if err != nil {
		return reflect.Value{}, err
	}
	return scan.AllReflect(rows, target, scan.ModeFor(sess, scan.CheckExact))
}

// matchOwners gives each of children to the parents whose owner key (byKey, from
// groupByOwnerKey) matches the child's key, keys[i] for child i, in child order; a to-one
// relation takes the first. A child that no parent takes is left out. A child that the
// database found by a key of another kind than its own, such as the number 1 for the text
// "1", is an error: no parent would get it.
//
// identity, unless nil, tells the children that are the same row of the database apart
// from those that aren't: two with an equal identity become one. It returns nil for a
// child to keep.
func matchOwners(nParents int, rel *Relation, byKey map[any][]int, keys []reflect.Value, children reflect.Value, norm normalizeKey, identity func(reflect.Value) any) (relatedRows, error) {
	found := relatedRows{owned: make([][]int, nParents)}
	var seen map[any]int
	if identity != nil {
		seen = make(map[any]int, children.Len())
	}
	for i := range children.Len() {
		key, err := norm(keys[i])
		if err != nil {
			return relatedRows{}, err
		}
		owners, ok := byKey[key]
		if !ok && key != nil {
			for parentKey := range byKey { // all are of one type
				if reflect.TypeOf(parentKey) != reflect.TypeOf(key) {
					return relatedRows{}, fmt.Errorf("orm: relation %q joins on %q and %q, whose fields hold a %T and a %T, which are never equal: give both fields the same type", rel.GoName, rel.OwnerKey, rel.TargetKey, parentKey, key)
				}
				break
			}
		}
		row := -1 // its index in found.rows, once a parent takes it
		for _, oi := range owners {
			if !rel.Kind.ToMany() && len(found.owned[oi]) > 0 {
				continue
			}
			if row < 0 {
				row = found.add(children.Index(i), seen, identity)
			}
			found.owned[oi] = append(found.owned[oi], row)
		}
	}
	return found, nil
}

// add returns the index of child in f.rows, where it puts it unless seen, the index of
// each identity, has it.
func (f *relatedRows) add(child reflect.Value, seen map[any]int, identity func(reflect.Value) any) int {
	if identity != nil {
		if id := identity(child); id != nil {
			if at, ok := seen[id]; ok {
				return at
			}
			seen[id] = len(f.rows)
		}
	}
	f.rows = append(f.rows, child)
	return len(f.rows) - 1
}

// rowIdentity returns a function for matchOwners that tells rows of s apart by their
// primary key, or nil for a model whose reads don't fill one.
func rowIdentity(s *Schema) func(reflect.Value) any {
	if len(s.PKs) == 0 || slices.ContainsFunc(s.PKs, func(f *Field) bool { return !f.Readable }) {
		return nil
	}
	return func(row reflect.Value) any {
		var id any
		for _, f := range s.PKs {
			fv, err := row.FieldByIndexErr(f.GoIndex)
			if err != nil {
				return nil
			}
			key, err := storedKey(s, f)(fv)
			if err != nil || key == nil {
				return nil
			}
			id = [2]any{id, key}
		}
		return id
	}
}

var (
	valuerType = reflect.TypeFor[driver.Valuer]()
	timeType   = reflect.TypeFor[time.Time]()
)

// normalizeKey returns a value of one side of a relation join as a comparable map key: nil
// for one that matches nothing. It is relationKey, or for keys with a codec and for UUIDs what
// storedKey returns.
type normalizeKey func(reflect.Value) (any, error)

// storedKey returns the normalizeKey for values of the key field f of s, or of a field with
// the same codec. Those of a field with a codec are compared by what the codec stores, since
// the values, such as maps, may not be comparable themselves, and those of a UUID column by
// uuidKey.
func storedKey(s *Schema, f *Field) normalizeKey {
	if holdsUUID(f) {
		return uuidKey
	}
	if f.Codec == "" {
		return relationKey
	}
	return func(v reflect.Value) (any, error) {
		stored, err := scan.EncodeKeyOf(s.Type, f.Column, v.Interface())
		if err != nil {
			return nil, err
		}
		return relationKey(reflect.ValueOf(stored))
	}
}

// holdsUUID reports whether f is declared as a column of the server's type for a UUID.
func holdsUUID(f *Field) bool {
	t := strings.TrimSpace(f.sqlType)
	return f.Codec == "" && (strings.EqualFold(t, "uuid") || strings.EqualFold(t, "uniqueidentifier"))
}

// uuidBytes is the key of a UUID held as its 16 bytes. Their order is that of the server, or
// of its driver, so they aren't compared with a text.
type uuidBytes string

// uuidKey is relationKey for the values of a UUID column. The server compares them whatever
// the letter case of their text, and a type that binds one as 16 bytes, in an order of its
// own, has a text too: both make the key of the text in lower case. Bytes without a text,
// as a []byte holds them, make a uuidBytes.
func uuidKey(v reflect.Value) (any, error) {
	k, err := relationKey(v)
	id, ok := k.(string)
	if !ok {
		return k, err
	}
	if len(id) == 16 {
		for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
			v = v.Elem()
		}
		m, ok := reflect.TypeAssert[encoding.TextMarshaler](v)
		if !ok {
			return uuidBytes(id), nil
		}
		text, err := m.MarshalText()
		if err != nil {
			return nil, err
		}
		id = string(text)
	}
	if len(id) == 36 {
		id = strings.ToLower(id)
	}
	return id, nil
}

// relationKey normalizes one side of a relation join to a comparable map key, so
// owner and related keys match by value whatever their Go types. A driver.Valuer
// (sql.NullInt64, sql.Null[T], a custom ID type) is replaced by its driver value;
// pointers are dereferenced; nil, a nil pointer, and a NULL Valuer yield nil (no
// key). Every signed and unsigned integer kind becomes int64 (an unsigned value
// past math.MaxInt64 becomes uint64, equal to no other), every string kind becomes string, []byte
// becomes string, floats become float64, bools stay bool, and a time.Time becomes
// its instant in UTC (so the same instant read back in another location, or
// carrying a monotonic clock reading, is the same key). Any other value is kept
// as-is if it is comparable and is an error otherwise.
func relationKey(v reflect.Value) (any, error) {
	for {
		if !v.IsValid() {
			return nil, nil
		}
		indirect := v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface
		if indirect && v.IsNil() {
			return nil, nil
		}
		if vr, ok := asValuer(v); ok {
			dv, err := vr.Value()
			if err != nil {
				if n, ok := typedarg.AboveInt64(vr); ok { // sql.Null converts no such number
					return n, nil
				}
				return nil, err
			}
			if dv == nil {
				return nil, nil
			}
			return plainKey(reflect.ValueOf(dv))
		}
		if !indirect {
			return plainKey(v)
		}
		v = v.Elem()
	}
}

// asValuer reports v as a driver.Valuer, using v's address when only the pointer
// type implements it.
func asValuer(v reflect.Value) (driver.Valuer, bool) {
	if !v.CanInterface() {
		return nil, false
	}
	if v.Type().Implements(valuerType) {
		return v.Interface().(driver.Valuer), true
	}
	if v.CanAddr() && reflect.PointerTo(v.Type()).Implements(valuerType) {
		return v.Addr().Interface().(driver.Valuer), true
	}
	return nil, false
}

// plainKey normalizes a non-Valuer value by kind.
func plainKey(v reflect.Value) (any, error) {
	if v.Type() == timeType && v.CanInterface() {
		return v.Interface().(time.Time).UTC(), nil
	}
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		u := v.Uint()
		if u > math.MaxInt64 {
			return u, nil
		}
		return int64(u), nil
	case reflect.String:
		return v.String(), nil
	case reflect.Float32, reflect.Float64:
		return v.Float(), nil
	case reflect.Bool:
		return v.Bool(), nil
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return string(v.Bytes()), nil
		}
	}
	if !v.Comparable() || !v.CanInterface() {
		return nil, fmt.Errorf("orm: relation key of type %s is not comparable", v.Type())
	}
	return v.Interface(), nil
}

// fetchRelatedM2M is fetchRelated for a many-to-many relation: one query joins
// the target table to the junction table, keyed by the owner key. It returns a target
// for each of its links; for a model with an AfterFind hook, which runs once for a row,
// those of one target become one.
func fetchRelatedM2M(ctx context.Context, sess liteorm.Session, parents []reflect.Value, rel *Relation, ps, cs *Schema, opts loadOpts) (found relatedRows, err error) {
	ownerField := ps.fieldByColumn(rel.OwnerKey)
	if ownerField == nil {
		return found, fmt.Errorf("orm: m2m relation %q has unresolved owner key %q", rel.GoName, rel.OwnerKey)
	}
	norm := storedKey(ps, ownerField)
	byKey, ownerVals, err := groupByOwnerKey(sess, parents, ownerField, norm)
	if err != nil {
		return found, err
	}
	var keys []reflect.Value
	items := reflect.MakeSlice(reflect.SliceOf(rel.Target), 0, 0)
	for chunk := range slices.Chunk(ownerVals, opts.chunk(sess.Dialect(), 0)) {
		// The join table's column has the type of the key it references, and its form.
		stored, err := scan.KeysOf(sess.Dialect(), ps.Type, rel.OwnerKey, chunk)
		if err != nil {
			return found, err
		}
		sqlStr, args, err := m2mQuery(sess, rel, cs, stored, opts)
		if err != nil {
			return found, err
		}
		rows, err := sess.Query(ctx, sqlStr, args...)
		if err != nil {
			return found, err
		}
		k, got, err := scanM2M(rows, ps.Type, ownerField, rel.Target, scan.ModeFor(sess, scan.CheckExact))
		if err != nil {
			return found, err
		}
		keys = append(keys, k...)
		items = reflect.AppendSlice(items, got)
	}
	var identity func(reflect.Value) any
	if hooksOf(rel.Target, sess).has(hookAfterFind) {
		identity = rowIdentity(cs)
	}
	return matchOwners(len(parents), rel, byKey, keys, items, norm, identity)
}

// groupByOwnerKey indexes parents by their normalized owner-key value and returns
// one IN-clause argument per distinct key (preserving first-seen order). The
// argument is the owner's field value itself, so the driver converts it exactly
// as it would in any other bind.
//
// An owner whose key is NULL has no children, and is left out. Where sess reads a NULL
// as the zero value, that is what a key of a nullable column looks like in a field that
// can't hold a NULL, so a zero key is left out there too.
func groupByOwnerKey(sess liteorm.Session, parents []reflect.Value, ownerField *Field, norm normalizeKey) (map[any][]int, []any, error) {
	byKey := map[any][]int{}
	var ownerVals []any
	zeroIsNull := !ownerField.NotNull && scan.ModeFor(sess, scan.CheckNone).NullAsZero
	for i, p := range parents {
		fv, err := p.FieldByIndexErr(ownerField.GoIndex)
		if err != nil {
			continue // the key sits in a nil embedded pointer
		}
		if zeroIsNull && fv.IsZero() {
			continue
		}
		key, err := norm(fv)
		if err != nil {
			return nil, nil, err
		}
		if key == nil {
			continue // a NULL join key can't match a child
		}
		if _, seen := byKey[key]; !seen {
			ownerVals = append(ownerVals, fv.Interface())
		}
		byKey[key] = append(byKey[key], i)
	}
	return byKey, ownerVals, nil
}

// assign sets the relation field rel of each parent to the rows found for it, which are
// finished. Every parent's field is replaced, and a parent with no rows gets an empty
// slice, or the zero value of a to-one field, so a re-load drops children, or a
// belongs-to row, that no longer match. A nil embedded pointer that holds the field is
// allocated, unless the field would get its zero value anyway.
//
// Each parent gets rows of its own: a row with several parents is copied for each, with
// the relations n loaded on it.
func (n *loadNode) assign(parents []reflect.Value, rel *Relation, found relatedRows) {
	taken := make([]bool, len(found.rows))
	give := func(dst reflect.Value, row int) {
		dst.Set(found.rows[row])
		if taken[row] {
			n.unshare(dst)
		}
		taken[row] = true
	}
	for oi, rows := range found.owned {
		if len(rows) == 0 && !rel.Kind.ToMany() {
			if fv, err := parents[oi].FieldByIndexErr(rel.GoIndex); err == nil {
				fv.SetZero()
			}
			continue
		}
		fv := allocFieldByIndex(parents[oi], rel.GoIndex)
		switch {
		case rel.Kind.ToMany():
			// Replace, not append: loading a relation is idempotent, so a re-load
			// (or an overlapping preload path) never accumulates duplicate rows.
			fv = allocated(fv)
			sl := reflect.MakeSlice(fv.Type(), len(rows), len(rows))
			for i, row := range rows {
				give(allocated(sl.Index(i)), row)
			}
			fv.Set(sl)
		case fv.Kind() == reflect.Pointer:
			fv.SetZero() // a new struct, not a change of the one an earlier load gave
			give(allocated(fv), rows[0])
		default:
			give(fv, rows[0])
		}
	}
}

// allocated returns v, or for a pointer of any depth what it points to, for which it
// allocates each nil one.
func allocated(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	return v
}

// unshare gives row, a copy of a loaded one, copies of its own of the rows that n loaded
// on it, and of theirs.
func (n *loadNode) unshare(row reflect.Value) {
	if len(n.next) == 0 {
		return
	}
	s, err := SchemaOfType(row.Type())
	if err != nil {
		return // n loaded the row's relations, so its model has a schema
	}
	for _, c := range n.next {
		fv, err := row.FieldByIndexErr(s.Relations[c.field].GoIndex)
		if err != nil {
			continue
		}
		switch held := pointed(fv); {
		case held.Kind() == reflect.Slice:
			if held.IsNil() {
				continue // a hook took it away
			}
			own := reflect.MakeSlice(held.Type(), held.Len(), held.Len())
			for i := range own.Len() {
				copyRow(own.Index(i), held.Index(i), c)
			}
			fv.SetZero() // a pointer to the slice is this row's own too
			allocated(fv).Set(own)
		case fv.Kind() == reflect.Pointer:
			own := reflect.New(fv.Type()).Elem()
			copyRow(own, fv, c)
			fv.Set(own)
		default:
			c.unshare(fv)
		}
	}
}

// copyRow sets dst to a copy of src, a row that c loaded or a pointer to one, with
// relations of its own.
func copyRow(dst, src reflect.Value, c *loadNode) {
	if src = pointed(src); !src.IsValid() {
		return
	}
	dst = allocated(dst)
	dst.Set(src)
	c.unshare(dst)
}
