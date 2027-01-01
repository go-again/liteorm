package orm

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// Replace makes targets the owner's whole set: it detaches the linked targets that
// aren't in it, as Detach does, and links the missing ones, as Attach does. A target
// that is linked and stays is not written, so the other columns of its row in a
// many-to-many join table keep their values, and a has-many foreign key that is NOT
// NULL is no obstacle until a target has to be detached. The database compares the
// keys, by the collation of their column. Without targets it is Clear.
//
// A nil or zero-key owner or target is an error returned before anything is
// written. On a *liteorm.DB session Replace runs in one transaction, so a failed one
// leaves the original links in place, and the structs as they were. On any other session,
// such as a transaction, it runs on that session as is, and the enclosing transaction
// decides what a failure undoes.
//
// On a dialect with row locks it locks links of the owner first, so that Replace calls
// for one owner take turns and the set of the last one remains. For an owner without
// links there is nothing to lock, and two calls at once may leave the targets of both.
// MySQL and SQL Server may fail one of several calls at once with liteorm.ErrDeadlock.
func (a *Association[P, C]) Replace(ctx context.Context, targets ...*C) error {
	return a.core.replaceAll(ctx, a.core.structs(targets))
}

func (a *associationCore) replaceAll(ctx context.Context, targets []reflect.Value) error {
	var mark func() error
	err := atomically(ctx, a.sess, true, func(sess liteorm.Session) (err error) {
		on := *a
		on.sess = sess
		mark, err = on.replace(ctx, targets)
		return err
	})
	if err != nil {
		return err
	}
	return mark()
}

// replace writes the rows of replaceAll. mark sets the fields of the targets' structs, which
// is for when the rows are stored.
func (a *associationCore) replace(ctx context.Context, targets []reflect.Value) (mark func() error, err error) {
	ownerKey, keys, err := a.linkTargets("Replace", targets)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return func() error { return nil }, a.clear(ctx)
	}
	rows, err := a.linkRows(ownerKey)
	if err != nil {
		return nil, err
	}
	if keys, err = scan.KeysOf(a.sess.Dialect(), a.cs.Type, rows.field.Column, keys); err != nil {
		return nil, err
	}
	// The first statement makes a Replace on the owner that begins before this one's
	// transaction ends wait, on a dialect with row locks. Without it, two calls that each
	// keep what the other detaches would wait for each other. What it reads can be of
	// before the wait on Postgres, so the statements after it don't rely on it.
	if a.rel.Kind == RelManyToMany {
		var linked map[any]any
		if err := a.takeTurn(ctx, rows, func() (locked bool, err error) {
			linked, err = a.linkedKeys(ctx, rows, sqlgen.Expr{SQL: a.qi(rows.key) + " IS NOT NULL"})
			return len(linked) > 0, err
		}); err != nil {
			return nil, err
		}
		missing, err := a.without(targets, rows.field, linked)
		if err != nil {
			return nil, err
		}
		if err := a.unlinkOthers(ctx, rows, keys); err != nil {
			return nil, err
		}
		return a.writeLinks(ctx, "Replace", missing)
	}
	if err := a.takeTurn(ctx, rows, func() (bool, error) { return a.lockOne(ctx, rows) }); err != nil {
		return nil, err
	}
	if err := a.unlinkOthers(ctx, rows, keys); err != nil {
		return nil, err
	}
	unlinked, err := a.unlinkedWhere(ownerKey)
	if err != nil {
		return nil, err
	}
	missing := targets
	if len(autoUpdateColumns(a.cs)) > 0 {
		// The struct of a target that stays, whose row isn't written, isn't stamped either.
		linked, err := a.linkedKeys(ctx, rows, sqlgen.Expr{SQL: a.qi(rows.key) + " IS NOT NULL"})
		if err != nil {
			return nil, err
		}
		if missing, err = a.without(targets, rows.field, linked); err != nil {
			return nil, err
		}
	}
	linked, err := a.writeLinks(ctx, "Replace", missing, unlinked)
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := linked(); err != nil {
			return err
		}
		for _, t := range targets {
			if err := a.setTargets("Replace", t, a.linkColumns(ownerKey)); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// linkRows are the rows that link an owner to its targets: those of the join table for
// many-to-many, and the targets' own rows otherwise.
type linkRows struct {
	table string
	key   string      // the column with the target's key, "" when that isn't a single one
	field *Field      // the target's field that key holds the value of, nil likewise
	owned sqlgen.Expr // the condition that a row is the owner's
}

func (a *associationCore) linkRows(ownerKey any) (linkRows, error) {
	if a.rel.Kind != RelManyToMany {
		owned, err := a.ownerWhere(ownerKey)
		rows := linkRows{table: a.cs.Table, field: a.cs.PK, owned: owned}
		if a.cs.PK != nil {
			rows.key = a.cs.PK.Column
		}
		return rows, err
	}
	owners, _, err := storedLink(a.sess.Dialect(), a.rel, a.ps.Type, a.cs.Type, ownerKey, nil)
	return linkRows{
		table: a.rel.JoinTable, key: a.rel.TargetFK, field: a.cs.fieldByColumn(a.rel.TargetKey),
		owned: sqlgen.Expr{SQL: a.qi(a.rel.OwnerFK) + " = ?", Args: owners},
	}, err
}

// unlink breaks the owner's links among rows that where picks, all of them without one,
// and returns how many it broke: it deletes the rows of a join table, and sets the
// foreign key NULL otherwise.
func (a *associationCore) unlink(ctx context.Context, rows linkRows, where ...sqlgen.Expr) (int64, error) {
	where = append([]sqlgen.Expr{rows.owned}, where...)
	var (
		q    string
		args []any
		err  error
	)
	if a.rel.Kind == RelManyToMany {
		q, args, err = sqlgen.Delete{Table: rows.table, Where: where}.Build(a.sess.Dialect())
	} else {
		var set []sqlgen.SetClause
		if set, err = a.writtenSet(a.detachSet(), sessionNow(a.sess)); err != nil {
			return 0, err
		}
		q, args, err = sqlgen.Update{Table: rows.table, Set: set, Where: where}.Build(a.sess.Dialect())
	}
	if err != nil {
		return 0, err
	}
	res, err := a.sess.Exec(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

// unlinkOthers breaks the owner's links to targets that aren't among keys, which are as
// the column stores them.
func (a *associationCore) unlinkOthers(ctx context.Context, rows linkRows, keys []any) error {
	d := a.sess.Dialect()
	size := inListChunk(len(rows.owned.Args) + len(a.detachSet()) + len(autoUpdateColumns(a.cs)))
	if len(keys) <= size {
		_, err := a.unlink(ctx, rows, sqlgen.Expr{SQL: inList(a.qi(rows.key)+" NOT", len(keys)), Args: keys})
		return err
	}
	// NOT IN can't be split over several statements, so the keys to unlink are those
	// that no part of the list finds. Every key compared here was read from the column,
	// so two are equal when they are the same row's.
	linked, err := a.linkedKeys(ctx, rows, sqlgen.Expr{SQL: a.qi(rows.key) + " IS NOT NULL"})
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(keys, size) {
		kept, err := a.linkedKeys(ctx, rows, sqlgen.Expr{SQL: inClause(d, rows.key, len(chunk)), Args: chunk})
		if err != nil {
			return err
		}
		for k := range kept {
			delete(linked, k)
		}
	}
	surplus, err := scan.KeysOf(d, a.cs.Type, rows.field.Column, slices.Collect(maps.Values(linked)))
	if err != nil {
		return err
	}
	var unlinked int64
	for chunk := range slices.Chunk(surplus, size) {
		n, err := a.unlink(ctx, rows, sqlgen.Expr{SQL: inClause(d, rows.key, len(chunk)), Args: chunk})
		if err != nil {
			return err
		}
		unlinked += n
	}
	if unlinked < int64(len(surplus)) {
		// A stored key that is not what its own value is written as isn't found by it.
		// Unlinking every row leaves the right set all the same.
		_, err = a.unlink(ctx, rows)
	}
	return err
}

// takeTurn calls lock, which locks links of the owner, until it has locked one or the owner
// has none. On Postgres a lock that waited for links which another call then took away
// finds nothing, although that call has linked others.
func (a *associationCore) takeTurn(ctx context.Context, rows linkRows, lock func() (locked bool, err error)) error {
	const tries = 10 // an old snapshot may show links that are gone, which can't be locked
	for range tries {
		locked, err := lock()
		if err != nil || locked || !a.sess.Dialect().Features().Has(dialect.FeatRowLocking) {
			return err
		}
		there := false
		if err := a.each(ctx, rows.first(), func(liteorm.Rows) error { there = true; return nil }); err != nil || !there {
			return err
		}
	}
	return nil
}

// first selects one of the rows, the one every call finds first.
func (r linkRows) first() sqlgen.Select {
	return sqlgen.Select{Table: r.table, Projection: []string{"1"}, Where: []sqlgen.Expr{r.owned}, HasLimit: true, Limit: 1}
}

// lockOne locks one of rows on a dialect with row locks, and reports whether there was one.
func (a *associationCore) lockOne(ctx context.Context, rows linkRows) (locked bool, err error) {
	if !a.sess.Dialect().Features().Has(dialect.FeatRowLocking) {
		return false, nil
	}
	err = a.eachLocked(ctx, rows.first(), func(liteorm.Rows) error { locked = true; return nil })
	return locked, err
}

// without returns the targets whose key f isn't among keys, each once. One that only the
// database holds equal to a key there is in the result: the insert finds that link by the
// unique key of the join table.
func (a *associationCore) without(targets []reflect.Value, f *Field, keys map[any]any) ([]reflect.Value, error) {
	norm := storedKey(a.cs, f)
	seen := maps.Clone(keys)
	var out []reflect.Value
	for _, t := range targets {
		k, err := norm(fieldOrZero(t, f.GoIndex))
		if err != nil {
			return nil, err
		}
		if _, ok := seen[k]; !ok {
			seen[k] = nil
			out = append(out, t)
		}
	}
	return out, nil
}

// linkedKeys returns the targets' keys in the owner's rows that where picks, by their
// comparable form.
func (a *associationCore) linkedKeys(ctx context.Context, rows linkRows, where sqlgen.Expr) (map[any]any, error) {
	norm := storedKey(a.cs, rows.field)
	keys := map[any]any{}
	sel := sqlgen.Select{Table: rows.table, Projection: []string{a.qi(rows.key)}, Where: []sqlgen.Expr{rows.owned, where}}
	err := a.eachLocked(ctx, sel, func(row liteorm.Rows) error {
		v := reflect.New(rows.field.goType).Elem()
		if err := row.Scan(scan.KeyDest(a.cs.Type, rows.field.Column, v)); err != nil {
			return err
		}
		k, err := norm(v)
		keys[k] = v.Interface()
		return err
	})
	return keys, err
}

// eachLocked calls fn for each row of sel, with the row locked on a dialect with row
// locks. A locking read also sees the rows of now where a plain one, in a transaction
// that has read before, doesn't.
func (a *associationCore) eachLocked(ctx context.Context, sel sqlgen.Select, fn func(liteorm.Rows) error) error {
	d := a.sess.Dialect()
	if d.Features().Has(dialect.FeatRowLocking) {
		sel.Lock = &sqlgen.Lock{Strength: sqlgen.LockUpdate}
	}
	return a.each(ctx, sel, fn)
}

// each calls fn for each row of sel.
func (a *associationCore) each(ctx context.Context, sel sqlgen.Select, fn func(liteorm.Rows) error) error {
	q, args, err := sel.Build(a.sess.Dialect())
	if err != nil {
		return err
	}
	rows, err := a.sess.Query(ctx, q, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// unlinkedWhere returns the condition that a target's row doesn't point at the owner:
// the opposite of ownerWhere, a NULL foreign key included.
func (a *associationCore) unlinkedWhere(ownerKey any) (sqlgen.Expr, error) {
	set, err := a.storedSet(a.linkColumns(ownerKey))
	if err != nil {
		return sqlgen.Expr{}, err
	}
	var e sqlgen.Expr
	terms := make([]string, len(set))
	for i, c := range set {
		col := a.qi(c.Column)
		terms[i] = col + " IS NULL OR " + col + " <> ?"
		e.Args = append(e.Args, c.Arg)
	}
	e.SQL = "(" + strings.Join(terms, " OR ") + ")"
	return e, nil
}
