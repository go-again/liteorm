// Package capture runs an INSERT and writes the generated primary keys back
// into the inserted values. Both front-ends insert through it, so a key is read
// back the same way whichever one wrote the row.
package capture

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// InsertValue runs ins for the struct rv, which is addressable, and writes the generated
// primary key, and on a dialect that returns written rows the ins.Unset columns too, back
// into it, using the best mechanism the dialect supports: RETURNING (Postgres/SQLite) or
// OUTPUT (SQL Server) read back via a query, else LastInsertId (MySQL/SQLite). A key that
// ins writes itself is rv's already, and is read back only by an upsert. An
// upsert that updates the conflicting row reads back that row's key. An insert
// skipped by a DO NOTHING conflict, or an upsert that leaves the row as it was,
// returns no key and leaves rv's key unchanged. One that leaves it because of
// ins.OnConflict.Where is liteorm.ErrNoRows.
//
// The columns that the database computes (see scan.ComputedOf) are read back with the key,
// on a dialect that returns written rows.
//
// An insert that can conflict, an upsert, is tried again after a deadlock (see
// repeatOnDeadlock).
func InsertValue(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) error {
	conditional := ins.OnConflict != nil && len(ins.OnConflict.Where) > 0
	insert := func() error {
		stored, err := insertValue(ctx, sess, ins, rv, conditional)
		if err == nil && conditional && !stored {
			return liteorm.ErrNoRows
		}
		return err
	}
	if ins.OnConflict == nil {
		return insert()
	}
	return repeatOnDeadlock(ctx, sess, insert)
}

// UpsertValue is InsertValue for an insert that updates the row it conflicts with. It
// reports whether the statement wrote a row, and reads the columns cols of that row back
// into rv, also those that ins writes itself. A dialect that doesn't return written rows
// does neither: there written is true.
func UpsertValue(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value, cols ...string) (written bool, err error) {
	if !ReturnsWrittenRows(sess.Dialect()) {
		return true, InsertValue(ctx, sess, ins, rv)
	}
	return insertValue(ctx, sess, ins, rv, true, cols...)
}

// InsertValueIfAbsent is InsertValue for an insert that skips a row which conflicts with
// one in the table, whatever ins.OnConflict does with it. It reports whether the row was
// stored, and is an error when the database doesn't tell. After a deadlock it tries again
// (see repeatOnDeadlock).
func InsertValueIfAbsent(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) (stored bool, err error) {
	err = repeatOnDeadlock(ctx, sess, func() error {
		stored, err = insertIfAbsent(ctx, sess, ins, rv)
		return err
	})
	return stored && err == nil, err
}

// InsertRow is InsertValue that reads the ins.Unset columns back on every dialect, when the
// row is stored for certain, which a DO NOTHING leaves open.
func InsertRow(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) error {
	err := InsertValue(ctx, sess, ins, rv)
	if err != nil || ins.OnConflict != nil && ins.OnConflict.Action == sqlgen.ConflictDoNothing {
		return err
	}
	return readUnset(ctx, sess, ins, rv)
}

// InsertRowIfAbsent is InsertValueIfAbsent that reads the ins.Unset columns of a row it
// stored back on every dialect.
func InsertRowIfAbsent(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) (stored bool, err error) {
	if stored, err = InsertValueIfAbsent(ctx, sess, ins, rv); err != nil || !stored {
		return false, err
	}
	return true, readUnset(ctx, sess, ins, rv)
}

// readUnset reads the ins.Unset columns of the row of the struct rv, which ins has stored,
// into rv, on a dialect whose INSERT returns no rows. The key the server generates isn't
// among them: the insert reported it, or else the row can't be found, and rv is left as it
// is.
func readUnset(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) error {
	t, d := rv.Type(), sess.Dialect()
	if len(ins.Unset) == 0 || ReturnsWrittenRows(d) {
		return nil
	}
	key, generated := scan.AutoPrimaryKey(t)
	sel := sqlgen.Select{Table: ins.Table}
	for _, c := range ins.Unset {
		if !generated || c != key {
			sel.Columns = append(sel.Columns, sqlgen.Column{Name: c})
		}
	}
	pks := scan.PrimaryKeysOf(t)
	keys := scan.ValuesOf(rv, pks)
	if len(sel.Columns) == 0 || len(pks) == 0 || slices.ContainsFunc(keys, func(k any) bool { return k == nil || reflect.ValueOf(k).IsZero() }) {
		return nil
	}
	keys, err := scan.KeyRowOf(d, t, pks, keys)
	if err != nil {
		return err
	}
	sel.Where = sqlgen.EqExprs(d, pks, keys)
	q, args, err := sel.Build(d)
	if err != nil {
		return err
	}
	failed := func(err error) error {
		if err == nil {
			return nil
		}
		return fmt.Errorf("liteorm: the row is written, but reading its defaults failed: %w", err)
	}
	rows, err := sess.Query(ctx, q, args...)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		if err := scan.IntoSkipNull(rows, rv); err != nil {
			return failed(err)
		}
	}
	return failed(rows.Err())
}

func insertIfAbsent(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) (stored bool, err error) {
	if ins.OnConflict != nil { // nil when nothing can conflict
		c := *ins.OnConflict
		c.Action = sqlgen.ConflictDoNothing
		ins.OnConflict = &c
		if sess.Dialect().Features().Has(dialect.FeatOnDuplicateKey) {
			return insertMarked(ctx, sess, ins, rv)
		}
	}
	return insertValue(ctx, sess, ins, rv, true)
}

// insertMarked is insertIfAbsent on a dialect with ON DUPLICATE KEY UPDATE. The
// statement marks what it did as the last insert id (see sqlgen.SkipMarks). When it
// reports neither a mark nor a key that the database assigned, as on a table with
// triggers, a second one on the same connection asks for the mark.
func insertMarked(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value) (stored bool, err error) {
	t, d := rv.Type(), sess.Dialect()
	if err := scan.ModelErrorOf(t, d); err != nil {
		return false, err
	}
	generated := lastIDColumn(t, ins)
	autoKey(d, t, &ins)
	c := *ins.OnConflict
	// Above any key a table counts up to, and not those of another statement.
	mark := int64(1)<<61 + rand.Int64N(1<<61)
	c.Marks = &sqlgen.SkipMarks{Column: markColumn(d, t, ins), Stored: mark, Skipped: mark - 1}
	ins.OnConflict = &c
	if len(ins.Columns) == 0 {
		c.Marks = nil // Build says what is wrong
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return false, err
	}
	run := func(sess liteorm.Session) error {
		res, err := sess.Exec(ctx, q, args...)
		if err != nil {
			return err
		}
		var id int64
		if li, ok := res.(liteorm.LastInsertIder); ok {
			if id, err = li.LastInsertId(); err != nil {
				id = 0
			}
		}
		marked := func() bool { return id == c.Marks.Stored || id == c.Marks.Skipped }
		if !marked() && (generated == "" || id == 0) {
			if id, err = lastInsertID(ctx, sess); err != nil {
				return fmt.Errorf("liteorm: the INSERT into %q ran, but reading whether it stored the row failed: %w", ins.Table, err)
			}
			if !marked() {
				return fmt.Errorf("liteorm: the INSERT into %q ran, but the connection doesn't tell whether it stored the row", ins.Table)
			}
		}
		if stored = id != c.Marks.Skipped; stored && !marked() {
			scan.SetInteger(rv, generated, id)
		}
		return nil
	}
	if db, ok := sess.(*liteorm.DB); ok {
		if err := db.RunPinned(ctx, func(pinned *liteorm.DB) error { return run(pinned) }); !errors.Is(err, liteorm.ErrNoConnPinning) {
			return stored && err == nil, err
		}
	}
	err = run(sess)
	return stored && err == nil, err
}

// lastInsertID reads the last insert id of the connection that sess is on.
func lastInsertID(ctx context.Context, sess liteorm.Session) (int64, error) {
	rows, err := sess.Query(ctx, sqlgen.LastInsertIDQuery)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		return 0, cmp.Or(rows.Err(), liteorm.ErrNoRows)
	}
	var id int64
	if err := rows.Scan(&id); err != nil {
		return 0, err
	}
	return id, rows.Err()
}

// markColumn returns the column of ins that carries the marks of insertMarked: a
// conflict column, or any one when there is none. A TIMESTAMP goes through the time zone
// of the connection when it is assigned to itself, and could change, so a time is the
// last choice.
func markColumn(d dialect.Dialect, t reflect.Type, ins sqlgen.Insert) string {
	cols := slices.Concat(ins.OnConflict.Columns, ins.Columns)
	for _, c := range cols {
		if stored, _, ok := scan.StorageTypeOf(d, t, c); ok && goclass.Of(stored) != goclass.Time {
			return c
		}
	}
	if len(cols) == 0 {
		return ""
	}
	return cols[0]
}

// insertValue is InsertValue. With report it returns whether the statement stored a row,
// as the statement itself says: on a dialect with OUTPUT the count of rows includes those
// that triggers write, so there the row is read back. The columns also are read back
// beside the generated ones, where the dialect returns written rows.
func insertValue(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, rv reflect.Value, report bool, also ...string) (stored bool, err error) {
	t, d := rv.Type(), sess.Dialect()
	if err := scan.ModelErrorOf(t, d); err != nil {
		return false, err
	}
	reported := lastIDColumn(t, ins)
	pk, hasPK := autoKey(d, t, &ins)
	read, computed := generated(ins, pk, hasPK), scan.ComputedOf(t)
	for _, c := range slices.Concat(computed, also) {
		if !slices.Contains(read, c) {
			read = append(slices.Clip(read), c)
		}
	}
	count := report && len(read) == 0 && len(ins.Columns) > 0 && d.Features().Has(dialect.FeatOutput)
	if count {
		read = ins.Columns[:1]
	}
	if len(read) > 0 && ReturnsWrittenRows(d) {
		n, err := returning(ctx, sess, t, ins, read, func(rows liteorm.Rows, i int) error {
			if i > 0 || count {
				return nil
			}
			return into(ins, rows, rv, computed)
		})
		return n > 0, err
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return false, err
	}
	res, err := sess.Exec(ctx, q, args...)
	if err != nil {
		return false, err
	}
	stored = res.RowsAffected() > 0
	if reported == "" && hasPK {
		reported = pk
	} else if reported != pk && ins.OnConflict != nil {
		reported = "" // the id may be that of the row it conflicts with
	}
	if reported != "" && d.Features().Has(dialect.FeatLastInsertID) {
		// A statement that wrote no row (an upsert that did nothing, or set a
		// row to its current values) reports no key, as 0: v's key is then left
		// as it was.
		if li, ok := res.(liteorm.LastInsertIder); ok {
			if id, err := li.LastInsertId(); err == nil && id != 0 {
				scan.SetInteger(rv, reported, id)
			}
		}
	}
	return stored, nil
}

// lastIDColumn returns the column whose value the database generates for the row of ins, and
// reports as the last insert id where it has one: the auto-increment key of the model t, or
// else a counter (see scan.CountersOf). It is "" when ins writes them all.
func lastIDColumn(t reflect.Type, ins sqlgen.Insert) string {
	if pk, ok := scan.AutoPrimaryKey(t); ok && !slices.Contains(ins.Columns, pk) {
		return pk
	}
	for _, c := range scan.CountersOf(t) {
		if slices.Contains(ins.Unset, c) {
			return c
		}
	}
	return ""
}

// autoKey returns the auto-increment key of the model t and whether ins has to read it
// back. A key that ins writes needs that only when ins is an upsert, which may update a
// row with another key. autoKey marks ins as one that writes an auto-increment column.
//
// Where the server reports what it generates as the last insert id, a counter (see
// scan.CountersOf) that ins leaves out is written as NULL. The server generates it as well
// then, and refuses the row when the column is NOT NULL and not AUTO_INCREMENT, where one
// left out would be stored as 0 without strict mode.
func autoKey(d dialect.Dialect, t reflect.Type, ins *sqlgen.Insert) (pk string, readBack bool) {
	pk, ok := scan.AutoPrimaryKey(t)
	counters := scan.CountersOf(t)
	unset := func(c string) bool { return slices.Contains(ins.Unset, c) }
	writesKey := ok && slices.Contains(ins.Columns, pk)
	ins.WritesAutoIncrement = scan.WritesAutoIncrement(t, ins.Columns, ins.Unset)
	if !ReturnsWrittenRows(d) && len(ins.Rows) == 1 && slices.ContainsFunc(counters, unset) {
		ins.Columns, ins.Rows = slices.Clone(ins.Columns), [][]any{slices.Clone(ins.Rows[0])}
		for _, c := range counters {
			if unset(c) {
				ins.Columns, ins.Rows[0] = append(ins.Columns, c), append(ins.Rows[0], nil)
			}
		}
		ins.Unset = slices.DeleteFunc(slices.Clone(ins.Unset), func(c string) bool { return slices.Contains(counters, c) })
	}
	if !ok {
		return "", false
	}
	return pk, !writesKey || ins.OnConflict != nil
}

// generated returns the columns ins reads back: the key pk, when hasPK, and the Unset
// ones.
func generated(ins sqlgen.Insert, pk string, hasPK bool) []string {
	if !hasPK || slices.Contains(ins.Unset, pk) {
		return ins.Unset
	}
	return append([]string{pk}, ins.Unset...)
}

// InsertMany runs one multi-row INSERT of the model t (ins.Rows holds the batch, ins.Rows[i]
// encoding vs[i], a struct as InsertValue takes) and, on a dialect with RETURNING/OUTPUT, writes each
// generated primary key, and the ins.Unset columns, back into its element of vs. Without RETURNING it
// inserts the batch without reading keys back (callers that need generated keys
// on such dialects insert per row).
//
// No backend guarantees the order of RETURNING/OUTPUT rows, so keys are not
// matched by arrival order. For an integer key the returned keys are sorted
// ascending and assigned in input order; this relies on the database assigning
// auto-increment keys in row order within one statement. When ins writes the key
// itself, only ins.Unset columns are read back, and both sides are matched by the key.
// The statement must return exactly one key per row; any other count is an error,
// reported after the statement has run.
// A non-integer generated key can only be captured for a single-row batch, and
// a larger batch is rejected before anything runs.
//
// An INSERT with no columns writes one row of defaults, so a batch of them runs
// one Insert per row instead. So does one with Unset columns to read back and no
// generated integer key to tell the returned rows apart by, or that has a composite key of
// which the database generates a part, unless it returns the rows it wrote.
//
// The columns that the database computes are read back too, for a model with an auto-increment
// key and for a single row. They alone are no reason to insert row by row.
//
// An upsert reads nothing back: the rows it returns, fewer than vs when it skips
// some, are in no order and don't say which element each belongs to.
func InsertMany(ctx context.Context, sess liteorm.Session, ins sqlgen.Insert, t reflect.Type, vs []reflect.Value) error {
	if i := slices.IndexFunc(vs, func(v reflect.Value) bool { return !v.IsValid() }); i >= 0 {
		return fmt.Errorf("liteorm: insert: element %d is a nil *%s", i, t)
	}
	d := sess.Dialect()
	if err := scan.ModelErrorOf(t, d); err != nil {
		return err
	}
	insertEach := func() error {
		for i, v := range vs {
			one := ins
			one.Rows = ins.Rows[i : i+1]
			if err := InsertValue(ctx, sess, one, v); err != nil {
				return err
			}
		}
		return nil
	}
	// A composite key can have one generated value in several rows, and a database that
	// returns no rows generates the key of each in a statement of its own (see autoKey).
	part := scan.GeneratedPartOf(t)
	if part != "" && len(ins.Unset) > 0 && (!ReturnsWrittenRows(d) || !slices.Contains(ins.Unset, part) || len(scan.CountersOf(t)) > 1) {
		return insertEach()
	}
	pk, hasPK := autoKey(d, t, &ins)
	computed := scan.ComputedOf(t)
	hasPK = hasPK || pk != "" && len(ins.Unset)+len(computed) > 0 // the returned rows are told apart by it
	intKey := hasPK && integerKey(t)
	readBack := ReturnsWrittenRows(d) && ins.OnConflict == nil
	single := len(ins.Columns) == 0 || len(ins.Unset) > 0 && !intKey && readBack
	if single && len(vs) > 1 && len(ins.Rows) == len(vs) {
		return insertEach()
	}
	read := generated(ins, pk, hasPK)
	if len(vs) == 1 || intKey {
		for _, c := range computed {
			if !slices.Contains(read, c) {
				read = append(slices.Clip(read), c)
			}
		}
	} else {
		computed = nil
	}
	if len(read) > 0 && readBack {
		if hasPK && !intKey && len(vs) > 1 {
			return fmt.Errorf("liteorm: cannot match %d generated %q keys of a non-integer type to the rows of one INSERT into %q; insert one row at a time", len(vs), pk, ins.Table)
		}
		keysOnly := intKey && len(read) == 1
		var keys []int64
		var got []reflect.Value
		n, err := returning(ctx, sess, t, ins, read, func(rows liteorm.Rows, i int) error {
			switch {
			case keysOnly:
				var k int64
				if err := rows.Scan(&k); err != nil {
					return err
				}
				keys = append(keys, k)
			case len(vs) > 1:
				got = append(got, reflect.New(t).Elem())
				return scan.IntoSkipNull(rows, got[i])
			case i == 0:
				return into(ins, rows, vs[0], computed)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n != len(vs) {
			return fmt.Errorf("liteorm: INSERT into %q returned %d rows for the %d it wrote", ins.Table, n, len(vs))
		}
		slices.Sort(keys)
		for i, k := range keys {
			scan.SetPrimaryKey(vs[i], k)
		}
		if len(got) > 0 && slices.Contains(ins.Columns, pk) {
			vs = slices.Clone(vs)
			scan.SortByPrimaryKey(vs)
		}
		scan.SortByPrimaryKey(got)
		for i := range got {
			scan.CopyColumns(vs[i], got[i], read)
		}
		return nil
	}
	q, args, err := ins.Build(d)
	if err != nil {
		return err
	}
	_, err = sess.Exec(ctx, q, args...)
	return err
}

// into scans the current row, which holds the generated columns of ins and the computed
// ones, into rv. A computed one that is NULL leaves its field zero, whatever it held.
func into(ins sqlgen.Insert, rows liteorm.Rows, rv reflect.Value, computed []string) error {
	if len(ins.Unset)+len(computed) == 0 {
		return scan.Into(rows, rv)
	}
	scan.Clear(rv, computed)
	return scan.IntoSkipNull(rows, rv)
}

// ReturnsWrittenRows reports whether d can return the rows a write statement
// touched, through RETURNING or OUTPUT.
func ReturnsWrittenRows(d dialect.Dialect) bool {
	return d.Features().Has(dialect.FeatReturning) || d.Features().Has(dialect.FeatOutput)
}

// returning runs ins as a query that returns the columns cols of the model t, handing
// each returned row and its 0-based position to scanRow. It reports how many rows came
// back; a scanRow error stops the read and is returned.
func returning(ctx context.Context, sess liteorm.Session, t reflect.Type, ins sqlgen.Insert, cols []string, scanRow func(rows liteorm.Rows, i int) error) (int, error) {
	d := sess.Dialect()
	setReturning(t, &ins, d, cols)
	q, args, err := ins.Build(d)
	if err != nil {
		return 0, err
	}
	rows, err := sess.Query(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		if err := scanRow(rows, n); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// setReturning makes ins return the columns cols. On an OUTPUT dialect it also
// supplies their SQL types, derived from the types the fields of the model t store, for
// the table variable the OUTPUT rows go into.
func setReturning(t reflect.Type, ins *sqlgen.Insert, d dialect.Dialect, cols []string) {
	ins.Returning = cols
	ins.ReturningTypes = nil
	if !d.Features().Has(dialect.FeatOutput) {
		return
	}
	for _, c := range cols {
		stored, declared, _ := scan.StorageTypeOf(d, t, c)
		typ := sqlgen.OutputColumnType(d, stored)
		if strings.EqualFold(strings.TrimSpace(declared), "uniqueidentifier") {
			typ = declared // as text it would have the server's letter case, not that of a row read later
		}
		ins.ReturningTypes = append(ins.ReturningTypes, typ)
	}
}

// integerKey reports whether the primary key of the model t is an integer (or a pointer to one).
func integerKey(t reflect.Type) bool {
	key, _ := scan.PrimaryKeyValueOf(reflect.New(t).Elem())
	if key == nil {
		return false
	}
	t = reflect.TypeOf(key)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}
