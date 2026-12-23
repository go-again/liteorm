package query

import (
	"fmt"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Intersect appends other as an INTERSECT arm (rows in both; duplicates
// removed). Like Union, other must produce the same column shape; the
// receiver's ORDER BY/LIMIT apply to the whole compound, and an arm with its
// own is a build error. INTERSECT is gated by FeatIntersectExcept (a build
// error on MySQL).
func (b *SelectBuilder[T]) Intersect(other *SelectBuilder[T]) *SelectBuilder[T] {
	return b.compound(other, sqlgen.SetIntersect, false)
}

// IntersectAll is Intersect but keeps duplicate rows (INTERSECT ALL).
func (b *SelectBuilder[T]) IntersectAll(other *SelectBuilder[T]) *SelectBuilder[T] {
	return b.compound(other, sqlgen.SetIntersect, true)
}

// Except appends other as an EXCEPT arm (rows in the receiver but not in
// other; duplicates removed). The rules of Intersect apply, including the
// FeatIntersectExcept gate.
func (b *SelectBuilder[T]) Except(other *SelectBuilder[T]) *SelectBuilder[T] {
	return b.compound(other, sqlgen.SetExcept, false)
}

// ExceptAll is Except but keeps duplicate rows (EXCEPT ALL).
func (b *SelectBuilder[T]) ExceptAll(other *SelectBuilder[T]) *SelectBuilder[T] {
	return b.compound(other, sqlgen.SetExcept, true)
}

func (b *SelectBuilder[T]) compound(other *SelectBuilder[T], op sqlgen.SetOp, all bool) *SelectBuilder[T] {
	sel, err := other.resolved()
	if err != nil {
		if b.buildErr == nil {
			b.buildErr = err
		}
		return b
	}
	// An arm renders only its SELECT…HAVING core: the receiver's ORDER BY,
	// LIMIT, OFFSET and lock apply to the whole compound, and its WITH heads the
	// whole statement. Reject an arm that carries its own rather than silently
	// drop it.
	var armErr error
	switch {
	case sel.Lock != nil:
		armErr = fmt.Errorf("query: a row lock cannot be set on a %s arm — %s", op, compoundLockAdvice(b.sess.Dialect()))
	case len(sel.OrderBy) > 0 || sel.HasLimit || sel.HasOffset:
		armErr = fmt.Errorf("query: a %s arm cannot carry its own ORDER BY, LIMIT or OFFSET — apply them to the whole compound", op)
	case len(sel.With) > 0:
		armErr = fmt.Errorf("query: a %s arm cannot carry its own WITH — declare the common table expression on the receiver", op)
	case len(sel.Union) > 0:
		armErr = fmt.Errorf("query: a %s arm cannot itself be a compound — chain the arms on the receiver (a.Union(b).Union(c)), or select from the inner compound with FromSubquery", op)
	}
	if armErr != nil {
		if b.buildErr == nil {
			b.buildErr = armErr
		}
		return b
	}
	if op != sqlgen.SetUnion {
		b.requiredFeat |= dialect.FeatIntersectExcept
	}
	b.requiredFeat |= other.requiredFeat
	b.sel.Union = append(b.sel.Union, sqlgen.CompoundTerm{Op: op, All: all, Select: sel})
	return b
}

// DistinctOn adds SELECT DISTINCT ON (cols) — keep the first row of each distinct
// combination of the given typed columns (validated + quoted). Postgres-only
// (gated by FeatDistinctOn); pair it with an OrderBy whose leading terms match.
func (b *SelectBuilder[T]) DistinctOn(cols ...Expr) *SelectBuilder[T] {
	b.distinctOn = append(b.distinctOn, cols...)
	b.requiredFeat |= dialect.FeatDistinctOn
	return b
}

// compoundLockAdvice says how to lock the rows of a compound query on d.
func compoundLockAdvice(d dialect.Dialect) string {
	switch f := d.Features(); {
	case f.Has(dialect.FeatCompoundRowLock):
		return "apply it to the whole compound"
	case f.Has(dialect.FeatRowLocking):
		return "lock the rows in a separate SELECT … FOR UPDATE, or in a subquery (FromSubquery) the arm selects from"
	}
	return "the " + d.Name() + " dialect has no row locks"
}

// ForUpdate locks the selected rows for update (FOR UPDATE). Postgres and
// MySQL only: it is gated by FeatRowLocking, a build error on SQLite and SQL
// Server. On a compound query (Union and its siblings) it locks the rows of
// every arm, and is gated by FeatCompoundRowLock: Postgres allows no row lock
// there, so lock the rows in a separate select, or in a FromSubquery an arm
// selects from.
func (b *SelectBuilder[T]) ForUpdate() *SelectBuilder[T] { return b.lock(sqlgen.LockUpdate) }

// ForShare takes a shared lock on the selected rows (FOR SHARE, or LOCK IN SHARE
// MODE on a dialect with FeatLockInShareMode): other transactions can read and
// share-lock them but not update them. It is gated like ForUpdate.
func (b *SelectBuilder[T]) ForShare() *SelectBuilder[T] { return b.lock(sqlgen.LockShare) }

func (b *SelectBuilder[T]) lock(strength sqlgen.LockStrength) *SelectBuilder[T] {
	if b.sel.Lock == nil {
		b.sel.Lock = &sqlgen.Lock{}
	}
	b.sel.Lock.Strength = strength
	b.requiredFeat |= dialect.FeatRowLocking
	return b
}

// SkipLocked makes a locking read skip rows already locked by another
// transaction instead of blocking. It implies a lock, FOR UPDATE when neither
// ForUpdate nor ForShare was called. A read has one wait policy: when both
// SkipLocked and NoWait are called, the last call wins.
func (b *SelectBuilder[T]) SkipLocked() *SelectBuilder[T] {
	b.ensureLock().Wait = sqlgen.LockSkipLocked
	return b
}

// NoWait makes a locking read fail at once when a row is already locked by
// another transaction, instead of blocking. It implies a lock as SkipLocked
// does, and the last of the two calls wins.
func (b *SelectBuilder[T]) NoWait() *SelectBuilder[T] {
	b.ensureLock().Wait = sqlgen.LockNoWait
	return b
}

func (b *SelectBuilder[T]) ensureLock() *sqlgen.Lock {
	if b.sel.Lock == nil {
		b.lock(sqlgen.LockUpdate)
	}
	return b.sel.Lock
}

// gateFeatures rejects a statement whose requested clauses need a feature the
// dialect lacks, before any SQL runs — the loud-at-build-time stance shared by
// every builder (Select, Update, …) and the predicate feature gate.
func gateFeatures(required dialect.Feature, d dialect.Dialect) error {
	for _, f := range []dialect.Feature{
		dialect.FeatRowLocking, dialect.FeatDistinctOn, dialect.FeatIntersectExcept,
		dialect.FeatCTE, dialect.FeatLateral, dialect.FeatUpdateFrom, dialect.FeatFullJoin,
	} {
		if required&f != 0 && !d.Features().Has(f) {
			return unsupported.Mark(fmt.Errorf("query: %s is not supported by the %s dialect", featLabel(f), d.Name()))
		}
	}
	return nil
}

func (b *SelectBuilder[T]) checkFeatures(d dialect.Dialect) error {
	if err := gateFeatures(b.requiredFeat, d); err != nil {
		return err
	}
	if b.sel.Lock != nil && len(b.sel.Union) > 0 && !d.Features().Has(dialect.FeatCompoundRowLock) {
		return unsupported.Mark(fmt.Errorf("query: a row lock on a compound query (UNION, INTERSECT, EXCEPT) is not supported by the %s dialect — %s", d.Name(), compoundLockAdvice(d)))
	}
	return nil
}

func featLabel(f dialect.Feature) string {
	switch f {
	case dialect.FeatRowLocking:
		return "row locking (FOR UPDATE/SHARE)"
	case dialect.FeatDistinctOn:
		return "DISTINCT ON"
	case dialect.FeatIntersectExcept:
		return "INTERSECT/EXCEPT"
	case dialect.FeatCTE:
		return "common table expressions (WITH)"
	case dialect.FeatLateral:
		return "LATERAL joins"
	case dialect.FeatUpdateFrom:
		return "UPDATE … FROM"
	case dialect.FeatFullJoin:
		return "FULL JOIN"
	}
	return "a SQL feature"
}
