package orm

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// defaultKind is how an insert stores the default of an OmitZero column whose field is
// zero.
type defaultKind uint8

const (
	defaultExpr  defaultKind = iota // the column is left out, and the server's value read back
	defaultNull                     // default:null: NULL is written, the field left as it is
	defaultValue                    // a constant: the field takes it, and it is written
)

// zeroDefault is the parsed default of an OmitZero column.
type zeroDefault struct {
	kind  defaultKind
	value any // the constant of a defaultValue: a bool, int64, float64 or string
}

// parseZeroDefault parses f's default. A constant is one f's own type can hold and the
// server would store as the same value; anything else, such as a function call, a time
// or the default of a field with a codec, is the server's to evaluate.
func parseZeroDefault(f *Field) zeroDefault {
	v := strings.TrimSpace(f.Default)
	if scan.IsNullDefault(v) {
		return zeroDefault{kind: defaultNull}
	}
	c, ok := defaultConstant(f, v)
	if !ok || f.Codec != "" || !setDefault(reflect.New(f.goType).Elem(), c) {
		return zeroDefault{kind: defaultExpr}
	}
	return zeroDefault{kind: defaultValue, value: c}
}

// defaultConstant reads v, the text of f's default, as a constant of the class of f's
// column; ok is false for an expression.
func defaultConstant(f *Field, v string) (c any, ok bool) {
	quoted := len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\''
	class := goclass.Of(f.dialField.GoType)
	if class == goclass.Text {
		switch {
		case f.dialField.GoType != "string" || strings.HasPrefix(v, "("):
			return nil, false
		case !strings.HasPrefix(v, "'"):
			return v, true // DDL quotes it as it stands
		}
		s := strings.ReplaceAll(v[1:max(1, len(v)-1)], "''", "\x00")
		if !quoted || strings.ContainsAny(s, `'\`) { // more than one literal, or a dialect's escape
			return nil, false
		}
		return strings.ReplaceAll(s, "\x00", "'"), true
	}
	if quoted {
		v = v[1 : len(v)-1]
	}
	var err error
	switch {
	case class == goclass.Bool:
		c, err = strconv.ParseBool(v)
	case class.Integer():
		c, err = strconv.ParseInt(v, 10, 64)
	case class == goclass.Float:
		c, err = strconv.ParseFloat(v, 64)
	default:
		return nil, false
	}
	return c, err == nil
}

// setDefault stores c, a constant of defaultConstant, in dst: a pointer gets a new
// value, a sql.Scanner scans c, and any other type takes it when it fits. It reports
// whether dst holds c.
func setDefault(dst reflect.Value, c any) bool {
	if sc, ok := reflect.TypeAssert[sql.Scanner](dst.Addr()); ok {
		return sc.Scan(c) == nil
	}
	v := reflect.ValueOf(c)
	switch {
	case dst.Kind() == reflect.Pointer:
		p := reflect.New(dst.Type().Elem())
		if !setDefault(p.Elem(), c) {
			return false
		}
		dst.Set(p)
	case v.CanInt() && dst.CanInt() && !dst.OverflowInt(v.Int()):
		dst.SetInt(v.Int())
	case v.CanInt() && dst.CanUint() && v.Int() >= 0 && !dst.OverflowUint(uint64(v.Int())):
		dst.SetUint(uint64(v.Int()))
	case v.CanFloat() && dst.CanFloat() && !dst.OverflowFloat(v.Float()):
		dst.SetFloat(v.Float())
	case v.Kind() == dst.Kind() && v.CanConvert(dst.Type()):
		dst.Set(v.Convert(dst.Type()))
	default:
		return false
	}
	return true
}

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
	setAutoTimes(s, rv, now, true)
	var unset, null []string
	if len(s.counters) > 0 {
		if _, err := scan.UnsetCounters(sess.Dialect(), rv, cols); err != nil {
			return insertValues{}, fmt.Errorf("orm: %w", err)
		}
	}
	for _, f := range s.Fields {
		if !f.OmitZero || !slices.Contains(cols, f.Column) {
			continue
		}
		if fv, err := rv.FieldByIndexErr(f.Index); err == nil && !unsetValue(f, fv) {
			continue
		}
		switch f.zeroDefault.kind {
		case defaultExpr:
			unset = append(unset, f.Column)
		case defaultNull:
			null = append(null, f.Column)
		case defaultValue:
			setDefault(allocFieldByIndex(rv, f.Index), f.zeroDefault.value) // parseZeroDefault has tried it
		}
	}
	if len(unset) > 0 {
		cols = filterCols(cols, func(c string) bool { return !slices.Contains(unset, c) })
	}
	d := sess.Dialect()
	vals, err := scan.EncodeValuesOf(d, rv, cols)
	if err != nil {
		return insertValues{}, err
	}
	for _, c := range null {
		vals[slices.Index(cols, c)] = scan.MarkArgOf(d, s.Type, c, nil)
	}
	return insertValues{cols: cols, vals: vals, unset: unset}, nil
}

// unsetValue reports whether fv, the value of the OmitZero field f, stands for "not
// set". A pointer to 0 does for a column the database counts up, since MySQL generates a
// number for 0 where other servers store it.
func unsetValue(f *Field, fv reflect.Value) bool {
	return fv.IsZero() || f.AutoIncrement && reflect.Indirect(fv).IsZero()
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
		if !f.OmitZero || f.zeroDefault.kind != defaultExpr || !slices.Contains(cols, f.Column) {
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
			if fv, err := v.FieldByIndexErr(f.Index); err != nil || unsetValue(f, fv) {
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

// readDefaults reads the columns cols of the row of the model value rv, which its insert
// left to the server, into rv. It is for a backend whose INSERT returns no rows. A row
// whose key the insert didn't report can't be found, and rv is left as it is.
func readDefaults(ctx context.Context, sess liteorm.Session, s *Schema, rv reflect.Value, cols []string) error {
	if len(s.PKs) == 0 || slices.ContainsFunc(scan.ValuesOf(rv, s.pkColumns()), isZeroValue) {
		return nil
	}
	d := sess.Dialect()
	where, err := pkWhere(d, s, rv)
	if err != nil {
		return err
	}
	sel := sqlgen.Select{Table: s.Table, Where: where}
	for _, c := range cols {
		sel.Columns = append(sel.Columns, sqlgen.Column{Name: c})
	}
	q, args, err := sel.Build(d)
	if err != nil {
		return err
	}
	rows, err := sess.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("orm: the row is written, but reading its defaults failed: %w", err)
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		if err := scan.IntoSkipNull(rows, rv); err != nil {
			return fmt.Errorf("orm: the row is written, but reading its defaults failed: %w", err)
		}
	}
	return rows.Err()
}

// upsert is how an insert treats a conflicting row.
type upsert struct {
	*sqlgen.Conflict
	named    bool // the caller named the columns to update
	ifAbsent bool // a conflicting row is skipped, and the caller told so
}

// without returns u for an insert that leaves the columns unset to the server. A
// conflict column among them has a new value of the server's choosing, which nothing
// conflicts with, so the insert is a plain one. Unless the caller named it, a column
// left out isn't updated either: the row keeps the value it has.
func (u upsert) without(unset []string) *sqlgen.Conflict {
	left := func(c string) bool {
		return slices.ContainsFunc(unset, func(o string) bool { return strings.EqualFold(o, c) })
	}
	if u.Conflict == nil || len(unset) == 0 {
		return u.Conflict
	}
	if slices.ContainsFunc(u.Columns, left) {
		return nil
	}
	c := *u.Conflict
	if !u.named && c.Action == sqlgen.ConflictDoUpdate {
		c.Update = filterCols(c.Update, func(col string) bool { return !left(col) })
		if len(c.Update)+len(c.Set) == 0 {
			c.Action = sqlgen.ConflictDoNothing
		}
	}
	return &c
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
	setAutoTimes(s, rv, now, false)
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
	// Without upsert.ifAbsent it is known only for a model with a hook-synced sidecar.
	skipped bool
	columns []string // the columns written with the values of the model
	// stored is a model that holds what the row does in its key and in each embedding that
	// is a column, when the row's may differ from those of the model written; else invalid.
	stored reflect.Value
}

// insertRow inserts the row w of the model value rv and reads back what the server gave
// it: the generated key and the columns the insert left to their defaults.
func insertRow(ctx context.Context, sess liteorm.Session, s *Schema, rv reflect.Value, w insertValues, u upsert) (rowWrite, error) {
	ins := sqlgen.Insert{Table: s.Table, Columns: w.cols, Rows: [][]any{w.vals}, Unset: w.unset, OnConflict: u.without(w.unset)}
	synced := ins.OnConflict != nil && hookSynced(s, sess.Dialect())
	switch {
	case u.ifAbsent || synced && ins.OnConflict.Action == sqlgen.ConflictDoNothing:
		stored, err := capture.InsertValueIfAbsent(ctx, sess, ins, rv)
		if err != nil || !stored {
			return rowWrite{skipped: true}, err
		}
	case synced:
		row, err := upsertIndexed(ctx, sess, s, rv, ins)
		if err == nil && row.skipped && len(ins.OnConflict.Where) > 0 {
			err = liteorm.ErrNoRows
		}
		return row, err
	default:
		if err := capture.InsertValue(ctx, sess, ins, rv); err != nil {
			return rowWrite{}, err
		}
	}
	key := s.generatedKey()
	computed := filterCols(w.unset, func(c string) bool { return key == nil || c != key.Column })
	mayBeSkipped := !u.ifAbsent && ins.OnConflict != nil && ins.OnConflict.Action == sqlgen.ConflictDoNothing
	if len(computed) == 0 || mayBeSkipped || capture.ReturnsWrittenRows(sess.Dialect()) {
		return rowWrite{}, nil
	}
	return rowWrite{}, readDefaults(ctx, sess, s, rv, computed)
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
		fv, err := rv.FieldByIndexErr(f.Index)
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
// them, one statement for each row when a search sidecar needs to know which. Only then
// it returns what became of each row; nil says that all are in the table as vs has them,
// as far as a sidecar is concerned.
func (r *repoCore) insertRows(ctx context.Context, s *Schema, vs []reflect.Value, rows []insertValues, u upsert) ([]rowWrite, error) {
	if u.Conflict != nil && hookSynced(s, r.sess.Dialect()) {
		writes := make([]rowWrite, len(vs))
		for i, v := range vs {
			var err error
			if writes[i], err = insertRow(ctx, r.sess, s, v, rows[i], u); err != nil {
				return nil, err
			}
		}
		return writes, nil
	}
	for start := 0; start < len(rows); {
		w := rows[start]
		end := start + 1
		for end < len(rows) && slices.Equal(rows[end].unset, w.unset) {
			end++
		}
		ins := sqlgen.Insert{Table: s.Table, Columns: w.cols, Unset: w.unset, OnConflict: u.without(w.unset)}
		for _, row := range rows[start:end] {
			ins.Rows = append(ins.Rows, row.vals)
		}
		if err := capture.InsertMany(ctx, r.sess, ins, s.Type, vs[start:end]); err != nil {
			return nil, err
		}
		start = end
	}
	return nil, nil
}
