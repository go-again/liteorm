package orm

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Association is a typed write handle over the relation `field` of one owner *P
// whose target type is C, for every relation whose foreign key is not on the
// owner — has-many, has-one, and many-to-many — exposing Attach, Replace,
// Detach, Clear, and Count. (For a to-one has-one, Replace is the natural
// setter: it detaches the old target and points the new one at the owner.)
//
// It never cascade-saves target rows: targets are linked by their existing
// primary keys, so create them first with a Repo. For has-many/has-one, Detach and
// Clear set the target's foreign key to NULL (the column must be
// nullable); they never delete target rows. For these two kinds of relation every method
// that writes a target's row stamps its autoupdatetime columns, as an Update does. These
// methods write the database; call orm.Load to refresh the owner's field afterward.
type Association[P any, C any] struct {
	_    [0]*P // keeps the Associations of two owners from converting to each other
	core associationCore
}

// associationCore is an Association without its types, which are those of its schemas. It
// is compiled once, as repoCore is.
type associationCore struct {
	sess  liteorm.Session
	rel   *Relation
	owner reflect.Value // the struct, invalid for a nil owner
	ps    *Schema
	cs    *Schema
}

// AssociationOf opens an association handle for owner's `field`. It errors when the field
// is not a has-many, has-one, or many-to-many relation whose target type is C.
// Belongs-to is a single foreign key on the owner — set that field and Update the
// owner instead of using an association handle.
func AssociationOf[P any, C any](sess liteorm.Session, owner *P, field string) (*Association[P, C], error) {
	core, err := newAssociation(sess, reflect.ValueOf(owner), field, reflect.TypeFor[C]())
	if err != nil {
		return nil, err
	}
	return &Association[P, C]{core: core}, nil
}

// newAssociation is AssociationOf for owner, a *P, and the target type c.
func newAssociation(sess liteorm.Session, owner reflect.Value, field string, c reflect.Type) (a associationCore, err error) {
	p := owner.Type().Elem()
	ps, err := schemaOf(p)
	if err != nil {
		return a, err
	}
	rel, ok := ps.Relations[field]
	if !ok {
		return a, fmt.Errorf("orm: %s has no relation %q", p.Name(), field)
	}
	if rel.Target != c {
		return a, fmt.Errorf("orm: relation %q targets %s, not %s", field, rel.Target, c)
	}
	if rel.Kind == RelBelongsTo {
		return a, fmt.Errorf("orm: relation %q is belongs-to; set the foreign-key field and Update the owner instead of an association handle", field)
	}
	cs, err := schemaOf(c)
	if err != nil {
		return a, err
	}
	return associationCore{sess: sess, rel: rel, owner: owner.Elem(), ps: ps, cs: cs}, nil
}

func (a *associationCore) qi(col string) string {
	return string(a.sess.Dialect().QuoteIdent(nil, col))
}

// stored returns v, a value of the target's column col, as the column stores it. For a
// many-to-many link storedLink does.
func (a *associationCore) stored(col string, v any) (any, error) {
	keys, err := scan.KeysOf(a.sess.Dialect(), a.cs.Type, col, []any{v})
	if err != nil {
		return nil, err
	}
	return keys[0], nil
}

// writtenSet returns the SET list of an update of targets' rows that sets the link columns to
// set: each value as its column stores it, and the autoupdatetime columns stamped with now.
func (a *associationCore) writtenSet(set []sqlgen.SetClause, now time.Time) ([]sqlgen.SetClause, error) {
	link, err := a.storedSet(set)
	if err != nil {
		return nil, err
	}
	stamps, err := stampSet(a.sess.Dialect(), a.cs, reflect.New(a.cs.Type).Elem(), now)
	return append(link, stamps...), err
}

// storedSet returns set with each value as its column stores it.
func (a *associationCore) storedSet(set []sqlgen.SetClause) ([]sqlgen.SetClause, error) {
	out := slices.Clone(set)
	for i, c := range out {
		var err error
		if out[i].Arg, err = a.stored(c.Column, c.Arg); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ownerWhere returns the condition that a target's row points at the owner with the key
// ownerKey: by its foreign key and, for a polymorphic relation, the owner type, since other
// owner types share the table.
func (a *associationCore) ownerWhere(ownerKey any) (sqlgen.Expr, error) {
	set, err := a.storedSet(a.linkColumns(ownerKey))
	if err != nil {
		return sqlgen.Expr{}, err
	}
	var e sqlgen.Expr
	for i, c := range set {
		if i > 0 {
			e.SQL += " AND "
		}
		e.SQL += a.qi(c.Column) + " = ?"
		e.Args = append(e.Args, c.Arg)
	}
	return e, nil
}

// ownerKeyVal reads the owner's referenced-key value (the PK the relation joins
// on). A nil owner is an error naming op.
func (a *associationCore) ownerKeyVal(op string) (any, error) {
	if !a.owner.IsValid() {
		return nil, nilOwner(a.on(op), a.ps.Type)
	}
	f := a.ps.fieldByColumn(a.rel.OwnerKey)
	return fieldOrZero(a.owner, f.GoIndex).Interface(), nil
}

// on names op on this association for an error: "Attach on User.Posts".
func (a *associationCore) on(op string) string {
	return op + " on " + a.ps.Type.Name() + "." + a.rel.GoName
}

// targetPKValues collects each target's primary-key value, requiring a
// single-column primary key on the target type.
func (a *associationCore) targetPKValues(op string, targets []reflect.Value) ([]any, error) {
	if err := a.cs.requireSinglePK(a.on(op)); err != nil {
		return nil, err
	}
	vals := make([]any, len(targets))
	for i, t := range targets {
		if !t.IsValid() {
			return nil, nilTarget(a.on(op), i, a.cs.Type)
		}
		vals[i] = fieldOrZero(t, a.cs.PK.GoIndex).Interface()
	}
	return vals, nil
}

// linkTargets returns the owner's key and the key value that links each target to
// it — the junction table's target key for many-to-many, the primary key
// otherwise — and rejects the call before anything is written when the owner or
// a target is nil or has a zero key (it was never created), or when the target's
// foreign-key field cannot hold the owner's key.
func (a *associationCore) linkTargets(op string, targets []reflect.Value) (ownerKey any, keys []any, err error) {
	kf := a.cs.fieldByColumn(a.rel.TargetKey)
	if a.rel.Kind != RelManyToMany {
		if err := a.cs.requireSinglePK(a.on(op)); err != nil {
			return nil, nil, err
		}
		kf = a.cs.PK
	}
	ownerKey, err = linkOwnerKey(a.on(op), a.ps.fieldByColumn(a.rel.OwnerKey), a.ps.Type, a.owner)
	if err != nil {
		return nil, nil, err
	}
	if keys, err = linkKeys(a.on(op), kf, a.cs.Type, targets); err != nil {
		return nil, nil, err
	}
	if a.rel.Kind != RelManyToMany {
		if err := a.setTargets(op, reflect.New(a.cs.Type).Elem(), a.linkColumns(ownerKey)); err != nil {
			return nil, nil, err
		}
	}
	return ownerKey, keys, nil
}

// linkOwnerKey returns the value that owner, a p, has in the key field kf. A nil owner, or
// one whose key is zero, is an error naming op: linking to it would take the targets from
// the owner they have.
func linkOwnerKey(op string, kf *Field, p reflect.Type, owner reflect.Value) (any, error) {
	if !owner.IsValid() {
		return nil, nilOwner(op, p)
	}
	fv := fieldOrZero(owner, kf.GoIndex)
	if fv.IsZero() {
		return nil, fmt.Errorf("orm: %s: the owner has a zero key %q; create it before linking to it", op, kf.Column)
	}
	return fv.Interface(), nil
}

// linkKeys returns the value that each target, a c, has in the key field kf. A nil target, or
// one whose key is zero, is an error naming op and the target's position, so a
// call that would link a target that does not exist links none of them.
func linkKeys(op string, kf *Field, c reflect.Type, targets []reflect.Value) ([]any, error) {
	vals := make([]any, len(targets))
	for i, t := range targets {
		if !t.IsValid() {
			return nil, nilTarget(op, i, c)
		}
		fv := fieldOrZero(t, kf.GoIndex)
		if fv.IsZero() {
			return nil, fmt.Errorf("orm: %s: target %d has a zero key %q; create it before linking it", op, i, kf.Column)
		}
		vals[i] = fv.Interface()
	}
	return vals, nil
}

// nilOwner is the error for op handed a nil owner of the type p.
func nilOwner(op string, p reflect.Type) error {
	return fmt.Errorf("orm: %s: the owner is a nil *%s", op, p)
}

// nilTarget is the error for op handed a nil target of the type c at position i.
func nilTarget(op string, i int, c reflect.Type) error {
	return fmt.Errorf("orm: %s: target %d is a nil *%s", op, i, c)
}

// linkColumns are the columns of a target's row that point it at the owner: the
// foreign key and, for a polymorphic relation, the owner type.
func (a *associationCore) linkColumns(ownerKey any) []sqlgen.SetClause {
	set := []sqlgen.SetClause{{Column: a.rel.TargetKey, Arg: ownerKey}}
	if a.rel.PolymorphicType != "" {
		set = append(set, sqlgen.SetClause{Column: a.rel.PolymorphicType, Arg: a.rel.PolymorphicValue})
	}
	return set
}

// setTargets stores each link column's value in the target's field.
func (a *associationCore) setTargets(op string, target reflect.Value, cols []sqlgen.SetClause) error {
	for _, c := range cols {
		f := a.cs.fieldByColumn(c.Column)
		if f == nil {
			continue
		}
		if err := assignKey(allocFieldByIndex(target, f.GoIndex), reflect.ValueOf(c.Arg), holdsUUID(f)); err != nil {
			return fmt.Errorf("orm: %s: field %s: %w", a.on(op), f.GoName, err)
		}
	}
	return nil
}

// copyLink gives target the values that row, of the same type, has in the link columns'
// fields.
func (a *associationCore) copyLink(target, row reflect.Value) {
	for _, c := range a.linkColumns(nil) {
		if f := a.cs.fieldByColumn(c.Column); f != nil {
			v := fieldOrZero(row, f.GoIndex)
			if _, err := target.FieldByIndexErr(f.GoIndex); err != nil && v.IsZero() {
				continue // in a nil embedded pointer, which reads as zero
			}
			allocFieldByIndex(target, f.GoIndex).Set(v)
		}
	}
}

// assignKey stores key in dst, converting it to dst's type: a pointer gets its
// own copy, a [sql.Scanner] scans the key's driver value, and a named or
// other-width integer or string type takes it when it fits. Any other type is
// an error. uuid says that dst is a field of a UUID column, whose text isn't its bytes.
func assignKey(dst, key reflect.Value, uuid bool) error {
	if key.Type().AssignableTo(dst.Type()) {
		dst.Set(key)
		return nil
	}
	if dst.Kind() == reflect.Pointer && key.Type().AssignableTo(dst.Type().Elem()) {
		p := reflect.New(dst.Type().Elem())
		p.Elem().Set(key)
		dst.Set(p)
		return nil
	}
	mismatch := func() error { return fmt.Errorf("a %s cannot hold the %s key %v", dst.Type(), key.Type(), key) }
	val, err := relationKey(key)
	if err != nil || val == nil {
		return mismatch()
	}
	if sc, ok := reflect.TypeAssert[sql.Scanner](dst.Addr()); ok {
		if err := sc.Scan(val); err != nil {
			return fmt.Errorf("%w: %w", mismatch(), err)
		}
		return nil
	}
	v := reflect.ValueOf(val)
	isBytes := dst.Kind() == reflect.Slice && dst.Type().Elem().Kind() == reflect.Uint8
	switch {
	case dst.Kind() == reflect.Pointer:
		p := reflect.New(dst.Type().Elem())
		if err := assignKey(p.Elem(), key, uuid); err != nil {
			return err
		}
		dst.Set(p)
	case uuid && isBytes != holdsBytes(key):
		return mismatch()
	case v.CanInt() && dst.CanInt() && !dst.OverflowInt(v.Int()):
		dst.SetInt(v.Int())
	case v.CanInt() && dst.CanUint() && v.Int() >= 0 && !dst.OverflowUint(uint64(v.Int())):
		dst.SetUint(uint64(v.Int()))
	case v.Kind() == dst.Kind() && !v.CanInt() && v.CanConvert(dst.Type()):
		dst.Set(v.Convert(dst.Type()))
	case v.Kind() == reflect.String && isBytes:
		dst.SetBytes([]byte(v.String()))
	default:
		return mismatch()
	}
	return nil
}

// holdsBytes reports whether key, of a UUID column, is the bytes of the id and not its text.
func holdsBytes(key reflect.Value) bool {
	k, _ := uuidKey(key)
	_, ok := k.(uuidBytes)
	return ok
}

// detachSet is the SET list that breaks the owner link: null the foreign key. For
// a polymorphic relation the type column is also cleared — to the empty string
// rather than NULL, since a non-nullable string type column can't scan a NULL back.
// The broken link is signaled by the null owner id.
func (a *associationCore) detachSet() []sqlgen.SetClause {
	set := []sqlgen.SetClause{{Column: a.rel.TargetKey, Arg: nil}}
	if a.rel.PolymorphicType != "" {
		set = append(set, sqlgen.SetClause{Column: a.rel.PolymorphicType, Arg: ""})
	}
	return set
}

// Attach links targets to the owner. For many-to-many it inserts junction rows
// (idempotent, like the function Attach); for has-many and has-one it points each target's
// foreign key at the owner. Both sides must already exist: a nil or zero-key
// owner, or a nil or zero-key target (named by its position), is an error
// returned before anything is written. For has-many and has-one it also sets the
// foreign key on the target structs; a foreign-key field whose type cannot hold
// the owner's key is an error, again before anything is written. A write that
// takes several statements (more links than one statement can bind, or one for each
// many-to-many link on SQL Server) runs in one transaction on a *liteorm.DB,
// so a rejected link leaves none of them.
func (a *Association[P, C]) Attach(ctx context.Context, targets ...*C) error {
	return a.core.link(ctx, "Attach", a.core.structs(targets))
}

// structs returns the structs of targets, a []*C, with an invalid Value for a nil one.
func (a *associationCore) structs(targets any) []reflect.Value {
	vs := structsOf(targets)
	if len(vs) > 0 {
		scan.MustBeModel(a.cs.Type, reflect.TypeOf(targets).Elem().Elem())
	}
	return vs
}

// link links targets to the owner for op, and then sets the fields of their structs.
func (a *associationCore) link(ctx context.Context, op string, targets []reflect.Value) error {
	mark, err := a.writeLinks(ctx, op, targets)
	if err != nil {
		return err
	}
	return mark()
}

// writeLinks links the rows of targets to the owner for op. For has-many and has-one, where
// picks the target rows it writes, besides their keys. mark sets the fields of the structs,
// which is for when the rows are stored.
func (a *associationCore) writeLinks(ctx context.Context, op string, targets []reflect.Value, where ...sqlgen.Expr) (mark func() error, err error) {
	nothing := func() error { return nil }
	if !a.owner.IsValid() {
		return nil, nilOwner(a.on(op), a.ps.Type)
	}
	if len(targets) == 0 {
		return nothing, nil
	}
	ownerKey, pkVals, err := a.linkTargets(op, targets)
	if err != nil {
		return nil, err
	}
	if a.rel.Kind == RelManyToMany {
		return nothing, attach(ctx, a.sess, a.rel.GoName, linkEnds{a.ps.Type, a.cs.Type, a.owner, targets})
	}
	d := a.sess.Dialect()
	link, now := a.linkColumns(ownerKey), sessionNow(a.sess)
	set, err := a.writtenSet(link, now)
	if err != nil {
		return nil, err
	}
	extra := len(set)
	for _, e := range where {
		extra += len(e.Args)
	}
	size := inListChunk(extra)
	if pkVals, err = scan.KeysOf(d, a.cs.Type, a.cs.PK.Column, pkVals); err != nil {
		return nil, err
	}
	err = atomically(ctx, a.sess, len(pkVals) > size, func(sess liteorm.Session) error {
		for chunk := range slices.Chunk(pkVals, size) {
			up := sqlgen.Update{
				Table: a.cs.Table,
				Set:   set,
				Where: append(slices.Clone(where), sqlgen.Expr{SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk}),
			}
			q, args, err := up.Build(d)
			if err != nil {
				return err
			}
			if _, err := sess.Exec(ctx, q, args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return func() error {
		for _, t := range targets {
			if err := a.setTargets(op, t, link); err != nil {
				return err
			}
			setAutoTimes(d, a.cs, t, now, false)
		}
		return nil
	}, nil
}

// Detach unlinks the given targets from the owner; it never deletes a target
// row (use Repo.Delete for that). For many-to-many it removes the junction
// rows; for has-many and has-one it nulls the target's foreign key (only for
// rows that currently belong to this owner). A nil owner or a nil target (named
// by its position) is an error returned before anything is written.
//
// For has-many and has-one it also clears the foreign key of the target structs. A
// target whose row isn't the owner's is not detached: its struct gets the foreign key the
// row has, which takes a query of its own, so that a later Update of the struct leaves the
// row's link alone. On a *liteorm.DB all of it runs in one transaction, and after an error
// the rows and the structs are as they were. In a caller's transaction the structs keep
// these values when it is rolled back.
func (a *Association[P, C]) Detach(ctx context.Context, targets ...*C) error {
	return a.core.detach(ctx, a.core.structs(targets))
}

func (a *associationCore) detach(ctx context.Context, targets []reflect.Value) error {
	ownerKey, err := a.ownerKeyVal("Detach")
	if err != nil || len(targets) == 0 {
		return err
	}
	if a.rel.Kind == RelManyToMany {
		if i := indexNil(targets); i >= 0 {
			return nilTarget(a.on("Detach"), i, a.cs.Type)
		}
		return detach(ctx, a.sess, a.rel.GoName, linkEnds{a.ps.Type, a.cs.Type, a.owner, targets})
	}
	pkVals, err := a.targetPKValues("Detach", targets)
	if err != nil {
		return err
	}
	d := a.sess.Dialect()
	owned, err := a.ownerWhere(ownerKey)
	if err != nil {
		return err
	}
	now := sessionNow(a.sess)
	set, err := a.writtenSet(a.detachSet(), now)
	if err != nil {
		return err
	}
	size := inListChunk(len(set) + len(owned.Args))
	if pkVals, err = scan.KeysOf(d, a.cs.Type, a.cs.PK.Column, pkVals); err != nil {
		return err
	}
	ids, distinct, err := a.targetIDs(targets)
	if err != nil {
		return err
	}
	rows, err := a.linkRows(ownerKey)
	if err != nil {
		return err
	}
	stamped := len(autoUpdateColumns(a.cs)) > 0
	written := map[any]bool{}      // the owner's rows, when they are stamped
	var kept map[any]reflect.Value // the rows as they are, when some aren't the owner's
	// The reads belong to the write: when one fails, nothing is detached.
	err = atomically(ctx, a.sess, true, func(sess liteorm.Session) error {
		on := *a
		on.sess = sess
		var detached int64
		for chunk := range slices.Chunk(pkVals, size) {
			if stamped {
				linked, err := on.linkedKeys(ctx, rows, sqlgen.Expr{SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk})
				if err != nil {
					return err
				}
				for k := range linked {
					written[k] = true
				}
			}
			up := sqlgen.Update{
				Table: a.cs.Table,
				Set:   set,
				Where: []sqlgen.Expr{owned, {SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk}},
			}
			q, qargs, err := up.Build(d)
			if err != nil {
				return err
			}
			res, err := sess.Exec(ctx, q, qargs...)
			if err != nil {
				return err
			}
			detached += res.RowsAffected()
		}
		if detached == int64(distinct) {
			return nil
		}
		kept, err = a.linksOf(ctx, sess, pkVals)
		return err
	})
	if err != nil {
		return err
	}
	for i, t := range targets {
		row, ok := kept[ids[i]]
		if !ok {
			row = reflect.Zero(a.cs.Type)
		}
		if written[ids[i]] {
			setAutoTimes(d, a.cs, t, now, false)
		}
		a.copyLink(t, row)
	}
	return nil
}

// targetIDs returns the comparable form of each target's primary key, and how many
// different ones there are.
func (a *associationCore) targetIDs(targets []reflect.Value) (ids []any, distinct int, err error) {
	norm := storedKey(a.cs, a.cs.PK)
	seen := map[any]bool{}
	ids = make([]any, len(targets))
	for i, t := range targets {
		if ids[i], err = norm(fieldOrZero(t, a.cs.PK.GoIndex)); err != nil {
			return nil, 0, err
		}
		seen[ids[i]] = true
	}
	return ids, len(seen), nil
}

// linksOf reads the link columns of the target rows with the primary keys pks, which are as
// the column stores them, by the comparable form of their key.
func (a *associationCore) linksOf(ctx context.Context, sess liteorm.Session, pks []any) (map[any]reflect.Value, error) {
	d := sess.Dialect()
	cols := []sqlgen.Column{{Name: a.cs.PK.Column}}
	for _, c := range a.linkColumns(nil) {
		cols = append(cols, sqlgen.Column{Name: c.Column})
	}
	norm := storedKey(a.cs, a.cs.PK)
	out := map[any]reflect.Value{}
	for chunk := range slices.Chunk(pks, inListChunk(0)) {
		sel := sqlgen.Select{Table: a.cs.Table, Columns: cols, Where: []sqlgen.Expr{{SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk}}}
		q, args, err := sel.Build(d)
		if err != nil {
			return nil, err
		}
		rows, err := sess.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		got, err := scan.AllReflect(rows, a.cs.Type, scan.Mode{NullAsZero: true})
		if err != nil {
			return nil, err
		}
		for i := range got.Len() {
			row := got.Index(i)
			id, err := norm(fieldOrZero(row, a.cs.PK.GoIndex))
			if err != nil {
				return nil, err
			}
			out[id] = row
		}
	}
	return out, nil
}

// Clear detaches every target from the owner, deleting no target row: it
// removes all junction rows for many-to-many, or nulls the foreign key of every
// owned row for has-many and has-one. A nil owner is an error.
func (a *Association[P, C]) Clear(ctx context.Context) error { return a.core.clear(ctx) }

func (a *associationCore) clear(ctx context.Context) error {
	ownerKey, err := a.ownerKeyVal("Clear")
	if err != nil {
		return err
	}
	rows, err := a.linkRows(ownerKey)
	if err != nil {
		return err
	}
	_, err = a.unlink(ctx, rows)
	return err
}

// Count returns how many targets are currently linked to the owner. Soft-deleted targets
// are not counted, nor are many-to-many links whose target row is gone, so Count agrees
// with what Load returns for the relation. A nil owner is an error.
func (a *Association[P, C]) Count(ctx context.Context) (int64, error) { return a.core.count(ctx) }

func (a *associationCore) count(ctx context.Context) (int64, error) {
	ownerKey, err := a.ownerKeyVal("Count")
	if err != nil {
		return 0, err
	}
	d := a.sess.Dialect()
	if a.rel.Kind == RelManyToMany {
		owners, _, err := storedLink(d, a.rel, a.ps.Type, a.cs.Type, ownerKey, nil)
		if err != nil {
			return 0, err
		}
		// The join of a load, so that a link whose target row is gone doesn't count.
		sel := m2mSelect(d, a.rel, a.cs, owners, loadOpts{})
		sel.Projection = []string{sqlgen.CountRows(d)}
		q, args, err := sel.Build(d)
		if err != nil {
			return 0, err
		}
		rows, err := a.sess.Query(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		defer func() { _ = rows.Close() }()
		var n int64
		if rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return 0, err
			}
		}
		return n, rows.Err()
	}
	owned, err := a.ownerWhere(ownerKey)
	if err != nil {
		return 0, err
	}
	qb := newSelect(a.sess, a.cs.Type).Where(owned.SQL, owned.Args...)
	if pred, live := softDeletePredicate(d, a.cs, scopeLive, ""); live {
		qb = qb.Where(pred)
	}
	return qb.Count(ctx)
}
