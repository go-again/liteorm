package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// CreateWithRelations inserts v and the rows its relation fields hold: those of the
// has-many, has-one and many-to-many fields, then those of their fields, down to the
// leaves. It fills in the foreign keys and links the many-to-many rows, in one
// transaction.
//
// It only ever inserts. No existing row is changed, skipped or taken from another
// owner:
//
//   - A has-many or has-one child is inserted, with its foreign key (and the type
//     column of a polymorphic one) set to its owner. A key it sets is written as
//     Create would, so a key that is taken is liteorm.ErrUnique.
//   - A many-to-many target with a zero key is inserted and linked. One with a set key
//     is linked only: the row must exist, or the error matches liteorm.ErrNoRows, and
//     the other fields of the struct are neither written nor looked at.
//   - A belongs-to is not followed. As with Create, its foreign key must be set.
//
// The rows are written level by level: v, all its children, then theirs, each level in
// the order of the fields. Every row is a statement of its own, so each struct has its
// key afterward on every backend, and an error names its row, as in
// "Flag.Segments[1].Constraints[0]". The create hooks fire for each row inserted, before
// its children exist, and a Before hook sees the key of its owner. A hook-synced search
// index (see SyncHooks) of any of the rows is written in the same transaction. For large
// lists, name the field in Omit and use CreateMany.
//
// A struct reached twice through the same pointer is one row: a many-to-many target is
// linked each time, and a second owner for a has-many or has-one child is an error.
//
// Omit leaves out columns and relation fields of v; those of its related rows can't be
// named. Only is an error.
//
// On a *liteorm.DB a failure leaves no row written, and the structs get back the primary
// and foreign keys they had before the call. In a caller's transaction the caller decides
// what a failure undoes, and the structs keep the keys of the rows inserted, also when the
// transaction is rolled back later. In a second call such a many-to-many target stands for
// a row that exists, which it no longer does: build the values inside the callback of a
// transaction that is retried.
func (r *Repo[T]) CreateWithRelations(ctx context.Context, v *T) error {
	return r.core.createWithRelations(ctx, v)
}

func (r *repoCore) createWithRelations(ctx context.Context, v any) error {
	const verb = "CreateWithRelations"
	rv, err := r.structOf(verb, v)
	if err != nil {
		return err
	}
	if r.onlyCols != nil {
		return fmt.Errorf("orm: %s: Only names the columns of a single row; use Omit to leave out a column or relation of %s", verb, r.model)
	}
	s, err := r.schema()
	if err != nil {
		return err
	}
	cols, err := r.createColumns(s)
	if err != nil {
		return err
	}
	root := &graphRow{rv: rv, s: s, cols: cols, path: s.Type.Name()}
	g := &graphInsert{omit: r.omitCols, root: root, owned: map[structID]bool{}}
	if err := g.check(); err != nil {
		return err
	}
	written := false // a hook may panic too
	defer func() {
		if _, onDB := r.sess.(*liteorm.DB); onDB && !written {
			g.restoreKeys()
		}
	}()
	err = atomically(ctx, r.sess, true, func(sess liteorm.Session) error {
		g.sess = sess
		return g.insert(ctx)
	})
	written = err == nil
	return err
}

// graphInsert is one CreateWithRelations call: the walk over the rows to insert, and
// what it has written.
type graphInsert struct {
	sess  liteorm.Session
	omit  []string // the columns and relations of the root to leave out
	root  *graphRow
	owned map[structID]bool // the structs that are a has-many or has-one child somewhere
	saved []savedKey
}

// structID identifies a struct in memory. A struct shares its address with its first
// field, so the type is part of it.
type structID struct {
	addr uintptr
	typ  reflect.Type
}

func idOf(rv reflect.Value) structID { return structID{rv.Addr().Pointer(), rv.Type()} }

// unsaved reports whether the many-to-many target rv, of the schema s, stands for a row to
// insert: its primary key, or a part of it, is zero.
func unsaved(rv reflect.Value, s *Schema) bool {
	return slices.ContainsFunc(s.PKs, func(pk *Field) bool { return zeroKey(rv, pk) })
}

// graphRow is a row to insert. rel is the has-many or has-one relation that makes it a
// child of owner, nil for the root and for a many-to-many target.
type graphRow struct {
	rv    reflect.Value
	s     *Schema
	cols  []string
	path  string // where it is, such as Flag.Segments[1]
	owner *graphRow
	rel   *Relation
	// stored is a copy of rv as the insert left it, once an After hook had the row to change.
	stored reflect.Value
}

// key returns the field f of the row, as it is stored once the row is inserted. It is zero
// when f sits in a nil embedded pointer.
func (r *graphRow) key(f *Field) reflect.Value {
	if r.stored.IsValid() {
		return fieldOrZero(r.stored, f.GoIndex)
	}
	return fieldOrZero(r.rv, f.GoIndex)
}

// graphLink is the junction rows of one many-to-many field.
type graphLink struct {
	owner   *graphRow
	rel     *Relation
	s       *Schema // the target's
	targets []reflect.Value
	paths   []string
}

// savedKey is a key field of a row and its value before the call.
type savedKey struct {
	rv    reflect.Value
	index []int
	value reflect.Value // invalid when the field sat in a nil embedded pointer
}

// errf is an error about the row or field at path.
func (g *graphInsert) errf(path, format string, args ...any) error {
	return fmt.Errorf("orm: CreateWithRelations: %s: "+format, append([]any{path}, args...)...)
}

// related returns the structs that the field of rel holds in row, and their paths. A
// field in Omit, or inside a nil embedded pointer, holds none; a nil element is an error.
func (g *graphInsert) related(row *graphRow, rel *Relation) (rvs []reflect.Value, paths []string, err error) {
	if row == g.root && slices.Contains(g.omit, rel.GoName) {
		return nil, nil, nil
	}
	fv, err := row.rv.FieldByIndexErr(rel.GoIndex)
	if err != nil || !holdsRelated(fv) {
		return nil, nil, nil
	}
	path := row.path + "." + rel.GoName
	fv = pointed(fv)
	if fv.Kind() != reflect.Slice {
		return []reflect.Value{fv}, []string{path}, nil
	}
	for i := range fv.Len() {
		at := fmt.Sprintf("%s[%d]", path, i)
		el := pointed(fv.Index(i))
		if !el.IsValid() {
			return nil, nil, g.errf(at, "nil *%s", rel.Target)
		}
		rvs, paths = append(rvs, el), append(paths, at)
	}
	return rvs, paths, nil
}

// child is the row for rv, which the field of rel holds in owner at path.
func (g *graphInsert) child(owner *graphRow, rel *Relation, rv reflect.Value, path string) (*graphRow, error) {
	s, err := schemaOf(rel.Target)
	if err != nil {
		return nil, err
	}
	row := &graphRow{rv: rv, s: s, cols: s.CreateColumns(), path: path}
	if rel.Kind != RelManyToMany {
		row.owner, row.rel = owner, rel
	}
	return row, nil
}

// check walks the graph as it stands and returns the errors that need no database.
func (g *graphInsert) check() error {
	seen := map[structID]bool{idOf(g.root.rv): true}
	for queue := []*graphRow{g.root}; len(queue) > 0; queue = queue[1:] {
		row := queue[0]
		if err := g.checkRow(row); err != nil {
			return err
		}
		for _, rel := range row.s.relations {
			if rel.Kind == RelBelongsTo {
				continue
			}
			rvs, paths, err := g.related(row, rel)
			if err != nil {
				return err
			}
			for i, rv := range rvs {
				child, err := g.child(row, rel, rv, paths[i])
				if err != nil {
					return err
				}
				id := idOf(rv)
				if rel.Kind != RelManyToMany {
					if g.owned[id] || id == idOf(g.root.rv) {
						return g.errTwice(child)
					}
					g.owned[id] = true
				} else if !unsaved(rv, child.s) {
					continue // linked only
				}
				if !seen[id] {
					seen[id] = true
					queue = append(queue, child)
				}
			}
		}
	}
	return nil
}

func (g *graphInsert) errTwice(row *graphRow) error {
	return g.errf(row.path, "this %s is in the graph already, and a row has one owner", row.s.Type.Name())
}

// checkRow returns an error when inserting row would lose what a field of it says: a
// belongs-to whose foreign key is zero, or the link to its owner.
func (g *graphInsert) checkRow(row *graphRow) error {
	for _, rel := range row.s.relations {
		if rel.Kind != RelBelongsTo || row.rel != nil && rel.OwnerKey == row.rel.TargetKey {
			continue // not one, or the foreign key is the one the owner fills in
		}
		if held, paths, err := g.related(row, rel); err != nil || len(held) == 0 {
			continue
		} else if fk := row.s.fieldByColumn(rel.OwnerKey); fk != nil && zeroKey(row.rv, fk) {
			return g.errf(paths[0], "a belongs-to is not followed, and its foreign key %s is zero: create the %s first and set %s to its key, or leave the field empty",
				fk.GoName, rel.Target.Name(), fk.GoName)
		}
	}
	if row.rel == nil {
		return nil
	}
	if !slices.Contains(row.cols, row.rel.TargetKey) {
		return g.errf(row.path, "an insert doesn't write the foreign key %q of %s", row.rel.TargetKey, row.s.Type.Name())
	}
	fk, key := row.s.fieldByColumn(row.rel.TargetKey), ownerKey(row.owner, row.rel)
	dst := reflect.New(row.s.Type).Elem()
	if key.IsZero() { // assigned on insert: check that the types fit
		if key.Kind() == reflect.Pointer {
			key = reflect.New(key.Type().Elem()).Elem()
		}
		if _, valuer := asValuer(key); valuer || key.Kind() == reflect.String {
			return nil // its zero may be no key at all
		}
	}
	if err := assignKey(allocFieldByIndex(dst, fk.GoIndex), key, holdsUUID(fk)); err != nil {
		return g.errf(row.path, "field %s: %w", fk.GoName, err)
	}
	return nil
}

// ownerKey is the key of owner that the relation rel refers to.
func ownerKey(owner *graphRow, rel *Relation) reflect.Value {
	return owner.key(owner.s.fieldByColumn(rel.OwnerKey))
}

// insert writes the rows level by level, reading the relation fields of each after its
// hooks have run, and then the junction rows.
func (g *graphInsert) insert(ctx context.Context) error {
	var links []*graphLink
	queued := map[structID]*graphRow{idOf(g.root.rv): g.root}
	for queue := []*graphRow{g.root}; len(queue) > 0; {
		for _, row := range queue {
			if err := g.insertRow(ctx, row); err != nil {
				return err
			}
		}
		var next []*graphRow
		for _, row := range queue {
			for _, rel := range row.s.relations {
				if rel.Kind == RelBelongsTo {
					continue
				}
				rvs, paths, err := g.related(row, rel)
				if err != nil {
					return err
				}
				if len(rvs) == 0 {
					continue
				}
				link := &graphLink{owner: row, rel: rel, targets: rvs, paths: paths}
				for i, rv := range rvs {
					child, err := g.child(row, rel, rv, paths[i])
					if err != nil {
						return err
					}
					link.s = child.s
					id := idOf(rv)
					if rel.Kind != RelManyToMany {
						if queued[id] != nil {
							return g.errTwice(child)
						}
					} else if queued[id] != nil || g.owned[id] || !unsaved(rv, child.s) {
						continue // inserted in its own place, or there already
					}
					queued[id] = child
					next = append(next, child)
				}
				if rel.Kind == RelManyToMany {
					links = append(links, link)
				}
			}
		}
		queue = next
	}
	for _, l := range links {
		if err := g.link(ctx, l, queued); err != nil {
			return err
		}
	}
	return nil
}

// insertRow points row at its owner and inserts it between its hooks.
func (g *graphInsert) insertRow(ctx context.Context, row *graphRow) error {
	for _, pk := range row.s.PKs {
		g.saveKey(row.rv, pk)
	}
	for _, f := range row.s.counters {
		g.saveKey(row.rv, f)
	}
	if row.rel != nil {
		if err := g.setOwner(row); err != nil {
			return err
		}
	}
	hooks := hooksOf(row.s.Type, g.sess)
	fail := func(err error) error { return g.errf(row.path, "%w", err) }
	for _, k := range []hookKind{hookBeforeSave, hookBeforeCreate} {
		if err := hooks[k].run(ctx, g.sess, row.rv, row.cols); err != nil {
			return fail(err)
		}
	}
	if err := g.checkRow(row); err != nil { // a hook may have set a field
		return err
	}
	w, err := newInsertValues(g.sess, row.s, row.rv, row.cols, sessionNow(g.sess))
	if err != nil {
		return fail(err)
	}
	if _, err := insertRow(ctx, g.sess, row.s, row.rv, w, upsert{}); err != nil {
		return fail(err)
	}
	if hooks[hookAfterCreate].event != nil || hooks[hookAfterSave].event != nil {
		row.stored = reflect.New(row.s.Type).Elem()
		row.stored.Set(row.rv)
	}
	if err := syncSearchUpsert(ctx, g.sess, row.rv, rowWrite{columns: row.cols}, func() error {
		for _, k := range []hookKind{hookAfterCreate, hookAfterSave} {
			if err := hooks[k].run(ctx, g.sess, row.rv, row.cols); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fail(err)
	}
	return nil
}

// setOwner stores the key of row's owner in its foreign key and, for a polymorphic
// relation, the owner's type.
func (g *graphInsert) setOwner(row *graphRow) error {
	key := ownerKey(row.owner, row.rel)
	if key.IsZero() {
		return g.errf(row.path, "its owner has a zero %s to refer to", row.owner.s.fieldByColumn(row.rel.OwnerKey).GoName)
	}
	set := func(col string, v reflect.Value) error {
		f := row.s.fieldByColumn(col)
		g.saveKey(row.rv, f)
		if err := assignKey(allocFieldByIndex(row.rv, f.GoIndex), v, holdsUUID(f)); err != nil {
			return g.errf(row.path, "field %s: %w", f.GoName, err)
		}
		return nil
	}
	if err := set(row.rel.TargetKey, key); err != nil {
		return err
	}
	if row.rel.PolymorphicType != "" {
		return set(row.rel.PolymorphicType, reflect.ValueOf(row.rel.PolymorphicValue))
	}
	return nil
}

// link checks that the targets of l this call didn't insert exist, and inserts the
// junction rows.
func (g *graphInsert) link(ctx context.Context, l *graphLink, inserted map[structID]*graphRow) error {
	keys := make([]any, len(l.targets))
	key := l.s.fieldByColumn(l.rel.TargetKey)
	var existing []int
	for i, rv := range l.targets {
		row := inserted[idOf(rv)]
		if row == nil {
			row = &graphRow{rv: rv}
			existing = append(existing, i)
		}
		fv := row.key(key)
		if fv.IsZero() {
			return g.errf(l.paths[i], "the join table refers to the %s of the %s, which is zero", key.GoName, l.s.Type.Name())
		}
		keys[i] = fv.Interface()
	}
	if err := g.checkExist(ctx, l, keys, existing); err != nil {
		return err
	}
	d := g.sess.Dialect()
	owner, err := scan.KeysOf(d, l.owner.s.Type, l.rel.OwnerKey, []any{ownerKey(l.owner, l.rel).Interface()})
	if err != nil {
		return g.errf(l.owner.path+"."+l.rel.GoName, "%w", err)
	}
	stored, err := scan.KeysOf(d, l.s.Type, l.rel.TargetKey, keys)
	if err != nil {
		return g.errf(l.owner.path+"."+l.rel.GoName, "%w", err)
	}
	// One statement a link, so the error can name the one the database rejects.
	for i, key := range stored {
		if err := insertLinks(ctx, g.sess, l.rel, owner[0], []any{key}); err != nil {
			return g.errf(l.paths[i], "%w", err)
		}
	}
	return nil
}

// checkExist returns an error naming the first of the targets at the positions existing
// whose key no row has, in any soft-delete state.
func (g *graphInsert) checkExist(ctx context.Context, l *graphLink, keys []any, existing []int) error {
	var distinct []any
	seen := map[any]bool{}
	norm := storedKey(l.s, l.s.fieldByColumn(l.rel.TargetKey))
	for _, i := range existing {
		k, err := norm(reflect.ValueOf(keys[i]))
		if err != nil {
			return g.errf(l.paths[i], "%w", err)
		}
		if !seen[k] {
			seen[k] = true
			distinct = append(distinct, keys[i])
		}
	}
	for chunk := range slices.Chunk(distinct, inListChunk(0)) {
		n, err := g.countRows(ctx, l, chunk)
		if err != nil {
			return g.errf(l.owner.path+"."+l.rel.GoName, "%w", err)
		}
		if n == len(chunk) {
			continue
		}
		// Some key has no row, or two are equal to the server. Ask for each.
		for _, i := range existing {
			n, err := g.countRows(ctx, l, keys[i:i+1])
			if err != nil {
				return g.errf(l.paths[i], "%w", err)
			}
			if n == 0 {
				advice := "create it first"
				if l.s.generatedKey() != nil {
					advice += ", or clear the key to insert it"
				}
				return g.errf(l.paths[i], "no %s has the key %v; %s: %w", l.s.Type.Name(), keys[i], advice, liteorm.ErrNoRows)
			}
		}
		return nil
	}
	return nil
}

// countRows returns how many of keys the rows of l's target table have. A column that isn't
// the primary key may hold one in several rows.
func (g *graphInsert) countRows(ctx context.Context, l *graphLink, keys []any) (int, error) {
	d := g.sess.Dialect()
	stored, err := scan.KeysOf(d, l.s.Type, l.rel.TargetKey, keys)
	if err != nil {
		return 0, err
	}
	sel := sqlgen.Select{
		Table:    l.s.Table,
		Distinct: l.s.PK == nil || l.s.PK.Column != l.rel.TargetKey,
		Columns:  []sqlgen.Column{{Name: l.rel.TargetKey}},
		Where:    []sqlgen.Expr{{SQL: inClause(d, l.rel.TargetKey, len(stored)), Args: stored}},
	}
	q, args, err := sel.Build(d)
	if err != nil {
		return 0, err
	}
	rows, err := g.sess.Query(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}

// saveKey records the value of rv's field f, of a key or an auto-increment column.
func (g *graphInsert) saveKey(rv reflect.Value, f *Field) {
	saved := savedKey{rv: rv, index: f.GoIndex}
	if fv, err := rv.FieldByIndexErr(f.GoIndex); err == nil {
		saved.value = reflect.New(fv.Type()).Elem()
		saved.value.Set(fv)
	}
	g.saved = append(g.saved, saved)
}

// restoreKeys puts the recorded keys back.
func (g *graphInsert) restoreKeys() {
	for _, k := range slices.Backward(g.saved) {
		fv, err := k.rv.FieldByIndexErr(k.index)
		switch {
		case err != nil:
		case k.value.IsValid():
			fv.Set(k.value)
		default:
			fv.SetZero()
		}
	}
}
