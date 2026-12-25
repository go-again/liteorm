package orm

import (
	"context"
	"database/sql/driver"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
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
// Every segment excludes soft-deleted related rows, as Load does, unless
// LoadIncludeDeleted is passed, which then applies to every segment. LoadWhere and
// LoadOrderBy apply to the last segment only: they filter and order the rows the path
// names, not those it passes through. Use a Preloader to order more than one level.
func LoadPath[Root any](ctx context.Context, sess liteorm.Session, roots []Root, path string, opts ...LoadOption) error {
	return NewPreloader[Root](sess).With(path, opts...).Load(ctx, roots)
}

// Preloader plans the load of several relation paths off one root slice. A relation that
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
//	With("Posts", orm.LoadOrderBy("rank")).With("Posts.Comments", orm.LoadOrderBy("id"))
//
// The options of several paths that end at the same relation add up. A relation that
// several paths go through includes soft-deleted rows when one of them asks for it.
func (p *Preloader[Root]) With(path string, opts ...LoadOption) *Preloader[Root] {
	if path == "" {
		return p
	}
	lo := buildLoadOpts(opts)
	n := &p.plan
	for seg := range strings.SplitSeq(path, ".") {
		n = n.child(seg)
		n.opts.scope = max(n.opts.scope, lo.scope)
	}
	n.opts.where = append(n.opts.where, lo.where...)
	n.opts.order = append(n.opts.order, lo.order...)
	return p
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

// load loads the relations of n.next onto the struct values parents, and theirs onto the
// rows that gives.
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
			return fmt.Errorf("orm: %s has no relation %q (in path %q)", ps.Type.Name(), c.field, c.path)
		}
		rows, err := loadRelation(ctx, sess, parents, rel, c.opts)
		if err != nil {
			return err
		}
		if err := c.load(ctx, sess, rows); err != nil {
			return err
		}
	}
	return nil
}

// loadRelation runs ONE batched query (one per chunk of keys) for rel over the
// addressable parent struct values, assigns the loaded children onto each parent's relation field, and
// returns addressable handles to those stored children — the parents for the next
// path segment. It is the single, reflection-based implementation of eager
// loading that both the generic Load and the path-walking LoadPath delegate to.
func loadRelation(ctx context.Context, sess liteorm.Session, parents []reflect.Value, rel *Relation, opts loadOpts) ([]reflect.Value, error) {
	if len(parents) == 0 {
		return nil, nil
	}
	ps, err := SchemaOfType(parents[0].Type())
	if err != nil {
		return nil, err
	}
	cs, err := SchemaOfType(rel.Target)
	if err != nil {
		return nil, err
	}
	if rel.Kind == RelManyToMany {
		return loadRelationM2M(ctx, sess, parents, rel, ps, cs, opts)
	}

	ownerField := ps.fieldByColumn(rel.OwnerKey)
	targetField := cs.fieldByColumn(rel.TargetKey)
	if ownerField == nil || targetField == nil {
		return nil, fmt.Errorf("orm: relation %q has unresolved join columns", rel.GoName)
	}

	norm := relationKey
	if ownerField.Codec != "" && ownerField.Codec == targetField.Codec {
		norm = storedKey(ps, ownerField)
	}
	byKey, ownerVals, err := groupByOwnerKey(sess, parents, ownerField, norm)
	if err != nil {
		return nil, err
	}
	children := reflect.MakeSlice(reflect.SliceOf(rel.Target), 0, 0)
	extra := 0 // the arguments relationQuery binds besides the IN list
	if rel.PolymorphicType != "" {
		extra++
	}
	for chunk := range slices.Chunk(ownerVals, inListChunk(extra+opts.filterArgs())) {
		q, args, err := relationQuery(sess.Dialect(), rel, cs, chunk, opts)
		if err != nil {
			return nil, err
		}
		got, err := fetchChildren(ctx, sess, q, args, rel.Target)
		if err != nil {
			return nil, err
		}
		children = reflect.AppendSlice(children, got)
	}
	keys := make([]reflect.Value, children.Len())
	for ci := range keys {
		keys[ci] = children.Index(ci).FieldByIndex(targetField.Index)
	}
	return assignChildren(parents, rel, byKey, keys, children, norm)
}

// relationQuery builds the batched SELECT of a has-many, has-one, belongs-to or
// polymorphic relation: the columns a read of the target fills (as Repo reads
// select them), of the target rows whose TargetKey is one of ownerVals (and
// whose type column names the owner, for a polymorphic relation), in the
// soft-delete scope and with the caller's filters and order.
func relationQuery(d dialect.Dialect, rel *Relation, cs *Schema, ownerVals []any, opts loadOpts) (string, []any, error) {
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
	sel.OrderBy = opts.order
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
	rows, err := sess.QueryContext(ctx, q, args...)
	if err != nil {
		return reflect.Value{}, err
	}
	return scan.AllReflect(rows, target, scan.ModeFor(sess, scan.CheckExact))
}

// assignChildren hands each loaded child to the parents whose owner key
// (byKey, from groupByOwnerKey) matches the child's key (keys[i] for
// children.Index(i)), then scatters them onto the parents' relation field. It
// returns addressable handles to the stored children.
func assignChildren(parents []reflect.Value, rel *Relation, byKey map[any][]int, keys []reflect.Value, children reflect.Value, norm normalizeKey) ([]reflect.Value, error) {
	perParent, err := bucketChildren(len(parents), rel, byKey, keys, children, norm)
	if err != nil {
		return nil, err
	}
	return scatter(parents, rel, perParent), nil
}

// bucketChildren groups children by parent: child i goes to every parent whose
// owner key matches keys[i], in child order. A child that the database found by a key of
// another kind than its own, such as the number 1 for the text "1", is an error: no parent
// would get it.
func bucketChildren(nParents int, rel *Relation, byKey map[any][]int, keys []reflect.Value, children reflect.Value, norm normalizeKey) ([][]reflect.Value, error) {
	perParent := make([][]reflect.Value, nParents)
	for i := range children.Len() {
		key, err := norm(keys[i])
		if err != nil {
			return nil, err
		}
		owners, ok := byKey[key]
		if !ok && key != nil {
			for parentKey := range byKey { // all are of one type
				if reflect.TypeOf(parentKey) != reflect.TypeOf(key) {
					return nil, fmt.Errorf("orm: relation %q joins on %q and %q, whose fields hold a %T and a %T, which are never equal: give both fields the same type", rel.GoName, rel.OwnerKey, rel.TargetKey, parentKey, key)
				}
				break
			}
		}
		for _, oi := range owners {
			perParent[oi] = append(perParent[oi], children.Index(i))
		}
	}
	return perParent, nil
}

var (
	valuerType = reflect.TypeFor[driver.Valuer]()
	timeType   = reflect.TypeFor[time.Time]()
)

// normalizeKey returns a value of one side of a relation join as a comparable map key: nil
// for one that matches nothing. It is relationKey, or for keys with a codec what storedKey
// returns.
type normalizeKey func(reflect.Value) (any, error)

// storedKey returns the normalizeKey for values of the key field f of s, or of a field with
// the same codec. Those of a field with a codec are compared by what the codec stores, since
// the values, such as maps, may not be comparable themselves.
func storedKey(s *Schema, f *Field) normalizeKey {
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

// relationKey normalizes one side of a relation join to a comparable map key, so
// owner and related keys match by value whatever their Go types. A driver.Valuer
// (sql.NullInt64, sql.Null[T], a custom ID type) is replaced by its driver value;
// pointers are dereferenced; nil, a nil pointer, and a NULL Valuer yield nil (no
// key). Every signed and unsigned integer kind becomes int64 (an unsigned value
// past math.MaxInt64 is an error), every string kind becomes string, []byte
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
			if err != nil || dv == nil {
				return nil, err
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
			return nil, fmt.Errorf("orm: relation key %d of type %s overflows int64", u, v.Type())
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

// loadRelationM2M is loadRelation for a many-to-many relation: one query joins
// the target table to the junction table, keyed by the owner key.
func loadRelationM2M(ctx context.Context, sess liteorm.Session, parents []reflect.Value, rel *Relation, ps, cs *Schema, opts loadOpts) ([]reflect.Value, error) {
	ownerField := ps.fieldByColumn(rel.OwnerKey)
	if ownerField == nil {
		return nil, fmt.Errorf("orm: m2m relation %q has unresolved owner key %q", rel.GoName, rel.OwnerKey)
	}
	norm := storedKey(ps, ownerField)
	byKey, ownerVals, err := groupByOwnerKey(sess, parents, ownerField, norm)
	if err != nil {
		return nil, err
	}
	var keys []reflect.Value
	items := reflect.MakeSlice(reflect.SliceOf(rel.Target), 0, 0)
	for chunk := range slices.Chunk(ownerVals, inListChunk(opts.filterArgs())) {
		// The join table's column has the type of the key it references, and its form.
		stored, err := scan.KeysOf(sess.Dialect(), ps.Type, rel.OwnerKey, chunk)
		if err != nil {
			return nil, err
		}
		sqlStr, args, err := m2mQuery(sess.Dialect(), rel, cs, stored, opts)
		if err != nil {
			return nil, err
		}
		rows, err := sess.QueryContext(ctx, sqlStr, args...)
		if err != nil {
			return nil, err
		}
		k, got, err := scanM2M(rows, ps.Type, ownerField, rel.Target, scan.ModeFor(sess, scan.CheckExact))
		if err != nil {
			return nil, err
		}
		keys = append(keys, k...)
		items = reflect.AppendSlice(items, got)
	}
	return assignChildren(parents, rel, byKey, keys, items, norm)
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
		fv, err := p.FieldByIndexErr(ownerField.Index)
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

// scatter assigns each parent's grouped children onto its relation field and
// returns addressable handles to the stored children, in parent order. Every
// parent's field is replaced, and a parent with no children gets an empty slice, or
// the zero value of a to-one field, so a re-load drops children, or a belongs-to
// row, that no longer match. A nil embedded pointer that holds the field is allocated,
// unless the field would get its zero value anyway. Handles are collected only after a
// parent's field is finalized, so slice reallocation during append never invalidates an
// earlier handle.
func scatter(parents []reflect.Value, rel *Relation, perParent [][]reflect.Value) []reflect.Value {
	var handles []reflect.Value
	for oi, kids := range perParent {
		if len(kids) == 0 && !rel.Kind.ToMany() {
			if fv, err := parents[oi].FieldByIndexErr(rel.Index); err == nil {
				fv.SetZero()
			}
			continue
		}
		fv := allocFieldByIndex(parents[oi], rel.Index)
		if rel.Kind.ToMany() {
			// Replace, not append: loading a relation is idempotent, so a re-load
			// (or an overlapping preload path) never accumulates duplicate rows.
			sl := reflect.MakeSlice(fv.Type(), len(kids), len(kids))
			for j, k := range kids {
				el := sl.Index(j)
				if el.Kind() == reflect.Pointer { // []*C: each parent gets a child of its own
					el.Set(reflect.New(el.Type().Elem()))
					el = el.Elem()
				}
				el.Set(k)
				handles = append(handles, el)
			}
			fv.Set(sl)
		} else if fv.Kind() == reflect.Pointer {
			nv := reflect.New(fv.Type().Elem())
			nv.Elem().Set(kids[0])
			fv.Set(nv)
			handles = append(handles, nv.Elem())
		} else {
			fv.Set(kids[0])
			handles = append(handles, fv)
		}
	}
	return handles
}
