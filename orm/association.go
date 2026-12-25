package orm

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// Association is a typed write handle over the relation `field` of one owner *P
// whose target type is C, for every relation whose foreign key is not on the
// owner — has-many, has-one, and many-to-many — exposing Append, Replace,
// Delete, Clear, and Count. (For a to-one has-one, Replace is the natural
// setter: it detaches the old target and points the new one at the owner.)
//
// It never cascade-saves target rows: targets are linked by their existing
// primary keys, so create them first with a Repo. For has-many/has-one, Delete and
// Clear detach by setting the target's foreign key to NULL (the column must be
// nullable); they never delete target rows. These methods write the database;
// call orm.Load to refresh the owner's field afterwards.
type Association[P any, C any] struct {
	sess  liteorm.Session
	rel   *Relation
	owner *P
	ps    *Schema
	cs    *Schema
}

// Assoc opens an association handle for owner's `field`. It errors when the field
// is not a has-many, has-one, or many-to-many relation whose target type is C.
// Belongs-to is a single foreign key on the owner — set that field and Update the
// owner instead of using an association handle.
func Assoc[P any, C any](sess liteorm.Session, field string, owner *P) (*Association[P, C], error) {
	ps, err := SchemaOf[P]()
	if err != nil {
		return nil, err
	}
	rel, ok := ps.Relations[field]
	if !ok {
		return nil, fmt.Errorf("orm: %s has no relation %q", reflect.TypeFor[P]().Name(), field)
	}
	if rel.Target != reflect.TypeFor[C]() {
		return nil, fmt.Errorf("orm: relation %q targets %s, not %s", field, rel.Target, reflect.TypeFor[C]())
	}
	if rel.Kind == RelBelongsTo {
		return nil, fmt.Errorf("orm: relation %q is belongs-to; set the foreign-key field and Update the owner instead of an association handle", field)
	}
	cs, err := SchemaOf[C]()
	if err != nil {
		return nil, err
	}
	return &Association[P, C]{sess: sess, rel: rel, owner: owner, ps: ps, cs: cs}, nil
}

func (a *Association[P, C]) qi(col string) string {
	return string(a.sess.Dialect().QuoteIdent(nil, col))
}

// stored returns v, a value of the target's column col, as the column stores it. For a
// many-to-many link storedLink does.
func (a *Association[P, C]) stored(col string, v any) (any, error) {
	keys, err := scan.KeysOf(a.sess.Dialect(), a.cs.Type, col, []any{v})
	if err != nil {
		return nil, err
	}
	return keys[0], nil
}

// storedSet returns set with each value as its column stores it.
func (a *Association[P, C]) storedSet(set []sqlgen.SetClause) ([]sqlgen.SetClause, error) {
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
func (a *Association[P, C]) ownerWhere(ownerKey any) (sqlgen.Expr, error) {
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
func (a *Association[P, C]) ownerKeyVal(op string) (any, error) {
	if a.owner == nil {
		return nil, nilOwner[P](a.on(op))
	}
	f := a.ps.fieldByColumn(a.rel.OwnerKey)
	return reflect.ValueOf(a.owner).Elem().FieldByIndex(f.Index).Interface(), nil
}

// on names op on this association for an error: "Append on User.Posts".
func (a *Association[P, C]) on(op string) string {
	return op + " on " + a.ps.Type.Name() + "." + a.rel.GoName
}

// targetPKValues collects each target's primary-key value, requiring a
// single-column primary key on the target type.
func (a *Association[P, C]) targetPKValues(op string, targets []*C) ([]any, error) {
	if err := a.cs.requireSinglePK(a.on(op)); err != nil {
		return nil, err
	}
	vals := make([]any, len(targets))
	for i, t := range targets {
		if t == nil {
			return nil, nilTarget[C](a.on(op), i)
		}
		vals[i] = reflect.ValueOf(t).Elem().FieldByIndex(a.cs.PK.Index).Interface()
	}
	return vals, nil
}

// linkTargets returns the owner's key and the key value that links each target to
// it — the junction table's target key for many-to-many, the primary key
// otherwise — and rejects the call before anything is written when the owner or
// a target is nil or has a zero key (it was never created), or when the target's
// foreign-key field cannot hold the owner's key.
func (a *Association[P, C]) linkTargets(op string, targets []*C) (ownerKey any, keys []any, err error) {
	kf := a.cs.fieldByColumn(a.rel.TargetKey)
	if a.rel.Kind != RelManyToMany {
		if err := a.cs.requireSinglePK(a.on(op)); err != nil {
			return nil, nil, err
		}
		kf = a.cs.PK
	}
	ownerKey, err = linkOwnerKey(a.on(op), a.ps.fieldByColumn(a.rel.OwnerKey), a.owner)
	if err != nil {
		return nil, nil, err
	}
	if keys, err = linkKeys(a.on(op), kf, targets); err != nil {
		return nil, nil, err
	}
	if a.rel.Kind != RelManyToMany {
		if err := a.setTargets(op, reflect.New(a.cs.Type).Elem(), a.linkColumns(ownerKey)); err != nil {
			return nil, nil, err
		}
	}
	return ownerKey, keys, nil
}

// linkOwnerKey returns the owner's value of the key field kf. A nil owner, or one
// whose key is zero, is an error naming op: linking to it would take the targets
// from the owner they have.
func linkOwnerKey[P any](op string, kf *Field, owner *P) (any, error) {
	if owner == nil {
		return nil, nilOwner[P](op)
	}
	fv := reflect.ValueOf(owner).Elem().FieldByIndex(kf.Index)
	if fv.IsZero() {
		return nil, fmt.Errorf("orm: %s: the owner has a zero key %q; create it before linking to it", op, kf.Column)
	}
	return fv.Interface(), nil
}

// linkKeys returns each target's value of the key field kf. A nil target, or
// one whose key is zero, is an error naming op and the target's position, so a
// call that would link a target that does not exist links none of them.
func linkKeys[C any](op string, kf *Field, targets []*C) ([]any, error) {
	vals := make([]any, len(targets))
	for i, t := range targets {
		if t == nil {
			return nil, nilTarget[C](op, i)
		}
		fv := reflect.ValueOf(t).Elem().FieldByIndex(kf.Index)
		if fv.IsZero() {
			return nil, fmt.Errorf("orm: %s: target %d has a zero key %q; create it before linking it", op, i, kf.Column)
		}
		vals[i] = fv.Interface()
	}
	return vals, nil
}

// nilOwner is the error for op handed a nil owner.
func nilOwner[P any](op string) error {
	return fmt.Errorf("orm: %s: the owner is a nil *%s", op, reflect.TypeFor[P]())
}

// nilTarget is the error for op handed a nil target at position i.
func nilTarget[C any](op string, i int) error {
	return fmt.Errorf("orm: %s: target %d is a nil *%s", op, i, reflect.TypeFor[C]())
}

// linkColumns are the columns of a target's row that point it at the owner: the
// foreign key and, for a polymorphic relation, the owner type.
func (a *Association[P, C]) linkColumns(ownerKey any) []sqlgen.SetClause {
	set := []sqlgen.SetClause{{Column: a.rel.TargetKey, Arg: ownerKey}}
	if a.rel.PolymorphicType != "" {
		set = append(set, sqlgen.SetClause{Column: a.rel.PolymorphicType, Arg: a.rel.PolymorphicValue})
	}
	return set
}

// setTargets stores each link column's value in the target's field.
func (a *Association[P, C]) setTargets(op string, target reflect.Value, cols []sqlgen.SetClause) error {
	for _, c := range cols {
		f := a.cs.fieldByColumn(c.Column)
		if f == nil {
			continue
		}
		if err := assignKey(target.FieldByIndex(f.Index), reflect.ValueOf(c.Arg)); err != nil {
			return fmt.Errorf("orm: %s: field %s: %w", a.on(op), f.GoName, err)
		}
	}
	return nil
}

// clearTargets zeroes the link columns' fields on each target.
func (a *Association[P, C]) clearTargets(targets []*C) {
	for _, c := range a.linkColumns(nil) {
		if f := a.cs.fieldByColumn(c.Column); f != nil {
			for _, t := range targets {
				reflect.ValueOf(t).Elem().FieldByIndex(f.Index).SetZero()
			}
		}
	}
}

// assignKey stores key in dst, converting it to dst's type: a pointer gets its
// own copy, a [sql.Scanner] scans the key's driver value, and a named or
// other-width integer or string type takes it when it fits. Any other type is
// an error.
func assignKey(dst, key reflect.Value) error {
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
	switch {
	case dst.Kind() == reflect.Pointer:
		p := reflect.New(dst.Type().Elem())
		if err := assignKey(p.Elem(), key); err != nil {
			return err
		}
		dst.Set(p)
	case v.CanInt() && dst.CanInt() && !dst.OverflowInt(v.Int()):
		dst.SetInt(v.Int())
	case v.CanInt() && dst.CanUint() && v.Int() >= 0 && !dst.OverflowUint(uint64(v.Int())):
		dst.SetUint(uint64(v.Int()))
	case v.Kind() == dst.Kind() && !v.CanInt() && v.CanConvert(dst.Type()):
		dst.Set(v.Convert(dst.Type()))
	case v.Kind() == reflect.String && dst.Kind() == reflect.Slice && dst.Type().Elem().Kind() == reflect.Uint8:
		dst.SetBytes([]byte(v.String()))
	default:
		return mismatch()
	}
	return nil
}

// detachSet is the SET list that breaks the owner link: null the foreign key. For
// a polymorphic relation the type column is also cleared — to the empty string
// rather than NULL, since a non-nullable string type column can't scan a NULL back.
// The broken link is signalled by the null owner id.
func (a *Association[P, C]) detachSet() []sqlgen.SetClause {
	set := []sqlgen.SetClause{{Column: a.rel.TargetKey, Arg: nil}}
	if a.rel.PolymorphicType != "" {
		set = append(set, sqlgen.SetClause{Column: a.rel.PolymorphicType, Arg: ""})
	}
	return set
}

// Append links targets to the owner. For many-to-many it inserts junction rows
// (idempotent, like Attach); for has-many and has-one it points each target's
// foreign key at the owner. Both sides must already exist: a nil or zero-key
// owner, or a nil or zero-key target (named by its position), is an error
// returned before anything is written. For has-many and has-one it also sets the
// foreign key on the target structs; a foreign-key field whose type cannot hold
// the owner's key is an error, again before anything is written. A write that
// takes several statements (more links than one statement can bind, or one for each
// many-to-many link on SQL Server) runs in one transaction on a *liteorm.DB,
// so a rejected link leaves none of them.
func (a *Association[P, C]) Append(ctx context.Context, targets ...*C) error {
	return a.link(ctx, "Append", targets)
}

func (a *Association[P, C]) link(ctx context.Context, op string, targets []*C) error {
	if len(targets) == 0 {
		return nil
	}
	ownerKey, pkVals, err := a.linkTargets(op, targets)
	if err != nil {
		return err
	}
	if a.rel.Kind == RelManyToMany {
		return Attach[P, C](ctx, a.sess, a.rel.GoName, a.owner, targets...)
	}
	d := a.sess.Dialect()
	link := a.linkColumns(ownerKey)
	set, err := a.storedSet(link)
	if err != nil {
		return err
	}
	size := inListChunk(len(set))
	if pkVals, err = scan.KeysOf(d, a.cs.Type, a.cs.PK.Column, pkVals); err != nil {
		return err
	}
	err = atomically(ctx, a.sess, len(pkVals) > size, func(sess liteorm.Session) error {
		for chunk := range slices.Chunk(pkVals, size) {
			up := sqlgen.Update{
				Table: a.cs.Table,
				Set:   set,
				Where: []sqlgen.Expr{{SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk}},
			}
			q, args, err := up.Build(d)
			if err != nil {
				return err
			}
			if _, err := sess.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, t := range targets {
		if err := a.setTargets(op, reflect.ValueOf(t).Elem(), link); err != nil {
			return err
		}
	}
	return nil
}

// Delete detaches the given targets from the owner; it never deletes a target
// row (use Repo.Delete for that). For many-to-many it removes the junction
// rows; for has-many and has-one it nulls the target's foreign key (only for
// rows that currently belong to this owner). A nil owner or a nil target (named
// by its position) is an error returned before anything is written.
func (a *Association[P, C]) Delete(ctx context.Context, targets ...*C) error {
	if len(targets) == 0 {
		return nil
	}
	ownerKey, err := a.ownerKeyVal("Delete")
	if err != nil {
		return err
	}
	if a.rel.Kind == RelManyToMany {
		if i := slices.Index(targets, nil); i >= 0 {
			return nilTarget[C](a.on("Delete"), i)
		}
		return Detach[P, C](ctx, a.sess, a.rel.GoName, a.owner, targets...)
	}
	pkVals, err := a.targetPKValues("Delete", targets)
	if err != nil {
		return err
	}
	d := a.sess.Dialect()
	owned, err := a.ownerWhere(ownerKey)
	if err != nil {
		return err
	}
	set, err := a.storedSet(a.detachSet())
	if err != nil {
		return err
	}
	size := inListChunk(len(set) + len(owned.Args))
	if pkVals, err = scan.KeysOf(d, a.cs.Type, a.cs.PK.Column, pkVals); err != nil {
		return err
	}
	err = atomically(ctx, a.sess, len(pkVals) > size, func(sess liteorm.Session) error {
		for chunk := range slices.Chunk(pkVals, size) {
			up := sqlgen.Update{
				Table: a.cs.Table,
				Set:   set,
				Where: []sqlgen.Expr{owned, {SQL: inClause(d, a.cs.PK.Column, len(chunk)), Args: chunk}},
			}
			q, qargs, err := up.Build(d)
			if err != nil {
				return err
			}
			if _, err := sess.ExecContext(ctx, q, qargs...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	a.clearTargets(targets)
	return nil
}

// Clear detaches every target from the owner, deleting no target row: it
// removes all junction rows for many-to-many, or nulls the foreign key of every
// owned row for has-many and has-one. A nil owner is an error.
func (a *Association[P, C]) Clear(ctx context.Context) error {
	ownerKey, err := a.ownerKeyVal("Clear")
	if err != nil {
		return err
	}
	d := a.sess.Dialect()
	if a.rel.Kind == RelManyToMany {
		owners, _, err := storedLink[P, C](d, a.rel, ownerKey, nil)
		if err != nil {
			return err
		}
		del := sqlgen.Delete{
			Table: a.rel.JoinTable,
			Where: []sqlgen.Expr{{SQL: a.qi(a.rel.OwnerFK) + " = ?", Args: owners}},
		}
		q, args, err := del.Build(d)
		if err != nil {
			return err
		}
		_, err = a.sess.ExecContext(ctx, q, args...)
		return err
	}
	owned, err := a.ownerWhere(ownerKey)
	if err != nil {
		return err
	}
	set, err := a.storedSet(a.detachSet())
	if err != nil {
		return err
	}
	up := sqlgen.Update{Table: a.cs.Table, Set: set, Where: []sqlgen.Expr{owned}}
	q, args, err := up.Build(d)
	if err != nil {
		return err
	}
	_, err = a.sess.ExecContext(ctx, q, args...)
	return err
}

// Replace clears the association and then appends targets — the set becomes
// exactly targets. A nil or zero-key owner or target is an error returned before the
// association is cleared. On a *liteorm.DB session it runs the clear and the
// append in one transaction, so a failed append leaves the original links in
// place. On any other session, such as a transaction, it runs on that session as
// is, and the enclosing transaction decides what a failure undoes.
func (a *Association[P, C]) Replace(ctx context.Context, targets ...*C) error {
	db, ok := a.sess.(*liteorm.DB)
	if !ok {
		return a.replace(ctx, targets)
	}
	return liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		inTx := *a
		inTx.sess = tx
		return inTx.replace(ctx, targets)
	})
}

func (a *Association[P, C]) replace(ctx context.Context, targets []*C) error {
	if _, _, err := a.linkTargets("Replace", targets); err != nil {
		return err
	}
	if err := a.Clear(ctx); err != nil {
		return err
	}
	return a.link(ctx, "Replace", targets)
}

// Count returns how many targets are currently linked to the owner. When the
// target model has a soft-delete column, soft-deleted targets are not counted, so
// Count agrees with what Load returns for the relation. A nil owner is an error.
func (a *Association[P, C]) Count(ctx context.Context) (int64, error) {
	ownerKey, err := a.ownerKeyVal("Count")
	if err != nil {
		return 0, err
	}
	d := a.sess.Dialect()
	pred, live := softDeletePredicate(d, a.cs, scopeLive, "")
	if a.rel.Kind == RelManyToMany {
		owners, _, err := storedLink[P, C](d, a.rel, ownerKey, nil)
		if err != nil {
			return 0, err
		}
		where := []sqlgen.Expr{{SQL: a.qi(a.rel.OwnerFK) + " = ?", Args: owners}}
		if live { // count only links whose target row is live
			where = append(where, sqlgen.Expr{SQL: a.qi(a.rel.TargetFK) + " IN (SELECT " +
				a.qi(a.rel.TargetKey) + " FROM " + a.qi(a.cs.Table) + " WHERE " + pred + ")"})
		}
		sel := sqlgen.Select{
			Table:      a.rel.JoinTable,
			Projection: []string{sqlgen.CountRows(d)},
			Where:      where,
		}
		q, args, err := sel.Build(d)
		if err != nil {
			return 0, err
		}
		rows, err := a.sess.QueryContext(ctx, q, args...)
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
	qb := query.Select[C](a.sess).Where(owned.SQL, owned.Args...)
	if live {
		qb = qb.Where(pred)
	}
	return qb.Count(ctx)
}
