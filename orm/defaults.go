package orm

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// insertValues is what an insert of one model writes: a value for each of cols, and
// the columns left to the server's default.
type insertValues struct {
	cols  []string
	vals  []any
	unset []string
}

// newInsertValues stamps the automatic times of the model value rv with now and settles its
// zero values that have a default (see Field.OmitZero): a constant is stored in the
// field, and a column whose default only the server knows, such as a key it generates,
// is left out of the ones to write. It returns the encoded values of the rest of cols.
func newInsertValues(sess liteorm.Session, s *Schema, rv reflect.Value, cols []string, now time.Time) (insertValues, error) {
	d := sess.Dialect()
	setAutoTimes(d, s, rv, now, true)
	unset, err := scan.SettleZeros(d, rv, cols, nil)
	if err != nil {
		return insertValues{}, fmt.Errorf("orm: %w", err)
	}
	if len(unset) > 0 {
		cols = filterCols(cols, func(c string) bool { return !slices.Contains(unset, c) })
	}
	vals, err := scan.EncodeInsertOf(d, rv, cols)
	if err != nil {
		return insertValues{}, err
	}
	return insertValues{cols: cols, vals: vals, unset: unset}, nil
}

// severalStatements reports whether inserting vs with the columns cols as one batch may
// take more than one statement. Rows that write different columns take one for each
// set, which a default only the server knows can cause, and so can a key that some
// rows set and others leave to the database. A row that writes no column takes one of
// its own, and so does one that leaves a counter (see Schema.counters) to a database that
// reports it for a single row only, or that can't tell the rows apart by it. hooks are those
// of T.
func severalStatements(d dialect.Dialect, s *Schema, hooks *modelHooks, vs []reflect.Value, cols []string) bool {
	if len(vs) < 2 {
		return false
	}
	written := len(cols)
	for _, f := range s.Fields {
		if _, left := scan.OmitsZero(s.Type, f.Column); !left || !slices.Contains(cols, f.Column) {
			continue
		}
		if !f.AutoIncrement {
			return true
		}
		if hooks.has(hookBeforeCreate) || hooks.has(hookBeforeSave) { // it may set or clear a key
			return true
		}
		unset := 0
		for _, v := range vs {
			if scan.IsUnset(v, f.Column) {
				unset++
			}
		}
		if unset > 0 && (unset < len(vs) || slices.Contains(s.counters, f) && (f != s.generatedPart || len(s.counters) > 1 || !capture.ReturnsWrittenRows(d))) {
			return true
		}
		if unset > 0 {
			written--
		}
	}
	return written == 0
}

// upsert is how an insert treats a conflicting row.
type upsert struct {
	*sqlgen.Conflict
	named    bool // the caller named the columns to update
	ifAbsent bool // a conflicting row is skipped, and the caller told so
}

// stamped returns u for an insert at now: a conflict sets the autoupdatetime columns it
// updates to now, as every update does, and not to the proposed value, which is the
// caller's when it set the field.
func (u upsert) stamped(d dialect.Dialect, s *Schema, now time.Time) (upsert, error) {
	if u.Conflict == nil {
		return u, nil
	}
	cols := filterCols(autoUpdateColumns(s), func(c string) bool { return slices.Contains(u.Update, c) })
	if len(cols) == 0 {
		return u, nil
	}
	rv := reflect.New(s.Type).Elem()
	setAutoTimes(d, s, rv, now, false)
	vals, err := scan.EncodeValuesOf(d, rv, cols)
	if err != nil {
		return u, err
	}
	c := *u.Conflict
	c.Update = filterCols(c.Update, func(col string) bool { return !slices.Contains(cols, col) })
	c.Set = slices.Clone(c.Set)
	for i, col := range cols {
		c.Set = append(c.Set, sqlgen.SetClause{Column: col, Arg: vals[i]})
	}
	u.Conflict = &c
	return u, nil
}

// rowWrite is what a write did with a row, for the search sidecars that hooks keep.
type rowWrite struct {
	// skipped says that an insert wrote nothing, since the row conflicts with another.
	// Without upsert.ifAbsent it is known only for a model with a hook-synced sidecar, and
	// for a batch with it also for one with an After hook.
	skipped bool
	columns []string // the columns written with the values of the model
	// stored is a model that holds what the row does in its key and in each embedding that
	// is a column, when the row's may differ from those of the model written; else invalid.
	stored reflect.Value
}

// insertRow inserts the row w of the model value rv and reads back what the server gave
// it: the generated key and the columns the insert left to their defaults.
func insertRow(ctx context.Context, sess liteorm.Session, s *Schema, rv reflect.Value, w insertValues, u upsert) (rowWrite, error) {
	ins := sqlgen.Insert{Table: s.Table, Columns: w.cols, Rows: [][]any{w.vals}, Unset: w.unset, LiveIndexed: liveRowsIndexed(s, w.unset), OnConflict: u.Without(w.unset, u.named)}
	synced := ins.OnConflict != nil && hookSynced(s, sess.Dialect())
	switch {
	case u.ifAbsent || synced && ins.OnConflict.Action == sqlgen.ConflictDoNothing:
		stored, err := capture.InsertRowIfAbsent(ctx, sess, ins, rv)
		return rowWrite{skipped: !stored}, err
	case synced:
		row, err := upsertIndexed(ctx, sess, s, rv, ins)
		if err == nil && row.skipped && len(ins.OnConflict.Where) > 0 {
			err = liteorm.ErrNoRows
		}
		return row, err
	}
	return rowWrite{}, capture.InsertRow(ctx, sess, ins, rv)
}

// upsertIndexed runs ins, an upsert of rv that updates the row it conflicts with, and
// reads back what a search sidecar needs of the row: its key, which isn't the one the
// caller assigned after a conflict on other columns, and the embeddings that are columns,
// which the update may leave as they were. rv keeps its own values of them, but gets an
// auto-increment key.
func upsertIndexed(ctx context.Context, sess liteorm.Session, s *Schema, rv reflect.Value, ins sqlgen.Insert) (rowWrite, error) {
	read := []*Field{s.PK}
	for _, ix := range s.SearchIndexes {
		if f := embeddingColumn(s, ix); f != nil && !slices.Contains(read, f) {
			read = append(read, f)
		}
	}
	var cols []string
	var putBack []func()
	for _, f := range read {
		fv, err := rv.FieldByIndexErr(f.GoIndex)
		if err != nil {
			continue // in a nil embedded pointer, which stays nil
		}
		cols = append(cols, f.Column)
		if !f.AutoIncrement {
			own := reflect.New(fv.Type()).Elem()
			own.Set(fv)
			putBack = append(putBack, func() { fv.Set(own) })
			fv.SetZero() // reading it must not write to a slice the caller holds
		}
	}
	written, err := capture.UpsertValue(ctx, sess, ins, rv, cols...)
	row := rowWrite{skipped: !written}
	if written && capture.ReturnsWrittenRows(sess.Dialect()) {
		row.stored = reflect.New(s.Type).Elem()
		row.stored.Set(rv)
	}
	for _, f := range putBack {
		f()
	}
	return row, err
}

// insertRows inserts the rows of vs in order, consecutive ones that write the same
// columns in one statement. With u it updates the rows they conflict with, or skips
// them, one statement for each row when a search sidecar, or with u.ifAbsent an After hook,
// needs to know which. Only then it returns what became of each row; nil says that all are in
// the table as vs has them, as far as a sidecar is concerned. stored is how many rows went in,
// with u.ifAbsent only.
func (r *repoCore) insertRows(ctx context.Context, s *Schema, vs []reflect.Value, rows []insertValues, u upsert) (writes []rowWrite, stored int64, err error) {
	if u.Conflict != nil && (hookSynced(s, r.sess.Dialect()) || u.ifAbsent && hooksOf(s.Type, r.sess).hasAfterCreate()) {
		writes = make([]rowWrite, len(vs))
		for i, v := range vs {
			if writes[i], err = insertRow(ctx, r.sess, s, v, rows[i], u); err != nil {
				return nil, 0, err
			}
			if !writes[i].skipped {
				stored++
			}
		}
		return writes, stored, nil
	}
	for start := 0; start < len(rows); {
		w := rows[start]
		end := start + 1
		for end < len(rows) && slices.Equal(rows[end].unset, w.unset) {
			end++
		}
		ins := sqlgen.Insert{Table: s.Table, Columns: w.cols, Unset: w.unset, LiveIndexed: liveRowsIndexed(s, w.unset), OnConflict: u.Without(w.unset, u.named)}
		for _, row := range rows[start:end] {
			ins.Rows = append(ins.Rows, row.vals)
		}
		if u.ifAbsent {
			ins.WritesAutoIncrement = scan.WritesAutoIncrement(s.Type, ins.Columns, ins.Unset)
			n, err := capture.InsertCounted(ctx, r.sess, ins, s.Type)
			if err != nil {
				return nil, 0, err
			}
			stored += n
		} else if err := capture.InsertMany(ctx, r.sess, ins, s.Type, vs[start:end]); err != nil {
			return nil, 0, err
		}
		start = end
	}
	return nil, stored, nil
}
