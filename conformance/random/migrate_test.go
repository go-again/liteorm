package random_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// shape is a version of the table that TestRandomMigrations takes from one to another.
type shape interface {
	model
	name() string
	sync(ctx context.Context, sess liteorm.Session, replace bool) error
	diff(ctx context.Context, sess liteorm.Session) (orm.Changes, error)
	generate(ctx context.Context, sess liteorm.Session) (up, down string, err error)
	insert(ctx context.Context, sess liteorm.Session, r row) error
	source(r row) string
}

func shapeFor[T any]() shape { return modelOf[T]{schemaOf(reflect.TypeFor[T]())} }

func (m modelOf[T]) sync(ctx context.Context, sess liteorm.Session, replace bool) error {
	if replace {
		return orm.AutoMigrate[T](ctx, sess, orm.WithReplaceChangedIndexes())
	}
	return orm.AutoMigrate[T](ctx, sess)
}

func (m modelOf[T]) diff(ctx context.Context, sess liteorm.Session) (orm.Changes, error) {
	return orm.Diff[T](ctx, sess)
}

func (m modelOf[T]) generate(ctx context.Context, sess liteorm.Session) (up, down string, err error) {
	return orm.GenerateMigration[T](ctx, sess)
}

func (m modelOf[T]) insert(ctx context.Context, sess liteorm.Session, r row) error {
	return orm.NewRepo[T](sess).Create(ctx, m.make(r))
}

func (m modelOf[T]) source(r row) string { return m.s.goStruct(r) }

// migrateMode is the way a step takes the table to its version.
type migrateMode int

const (
	byAuto      migrateMode = iota
	byReplace               // AutoMigrate that replaces changed indexes
	byScript                // the up script of GenerateMigration
	byRoundTrip             // the same after an up and a down
	byReviewed              // the up script with every commented statement in it
)

type migrateStep struct {
	to   int
	mode migrateMode
	rows []row
}

// liveColumn is a column as the table has it, which can be otherwise than the model's.
type liveColumn struct {
	column
	decl string // what decides its type
}

func declOf(s *schema, c column) string {
	f, _ := s.typ.FieldByName(strings.Split(c.field, ".")[0])
	d := c.typ.String()
	for o := range strings.SplitSeq(f.Tag.Get("orm"), ",") {
		if strings.HasPrefix(o, "size:") || strings.HasPrefix(o, "type:") || strings.HasPrefix(o, "codec:") {
			d += "," + o
		}
	}
	return d
}

type migration struct {
	target  *target
	db      *liteorm.DB
	ddl     *ddlObserver
	live    map[string]*liveColumn
	rows    map[int64]map[string]val
	uniques [][]string // every unique index the table may have
	code    []string
	stats   map[string]int
}

// ddlObserver collects the statements that change something.
type ddlObserver struct{ stmts []string }

var changesSomething = regexp.MustCompile(`(?i)^\s*(CREATE|ALTER|DROP|INSERT|UPDATE|DELETE|MERGE|EXEC)\b`)

func (o *ddlObserver) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if changesSomething.MatchString(ev.SQL) {
		o.stmts = append(o.stmts, ev.SQL)
	}
	return ctx
}

func (o *ddlObserver) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// plainVal is a value as it is kept for the table, whose columns change between types of a kind.
func plainVal(v val) val {
	switch v := v.(type) {
	case uint64:
		return int64(v)
	case jsonText:
		var m Meta
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return string(v)
		}
		b, _ := json.Marshal(m)
		return jsonText(b)
	}
	return v
}

type migrateCell[V any] struct {
	ID int64 `orm:"id"`
	V  V     `orm:"v"`
}

func readCells[V any](ctx context.Context, sess liteorm.Session, col string, k kind) (map[int64]val, error) {
	q := func(s string) string { return string(sess.Dialect().QuoteIdent(nil, s)) }
	got, err := query.Raw[migrateCell[V]](ctx, sess, "SELECT id, "+q(col)+" AS v FROM rnd_shapes")
	out := map[int64]val{}
	for _, c := range got {
		out[c.ID] = plainVal(fromGo(k, reflect.ValueOf(c.V)))
	}
	return out, err
}

func (m *migration) readColumn(ctx context.Context, c *liveColumn) (map[int64]val, error) {
	switch c.kind {
	case kindInt, kindUint:
		return readCells[sql.NullInt64](ctx, m.db, c.name, kindInt)
	case kindFloat:
		return readCells[sql.NullFloat64](ctx, m.db, c.name, kindFloat)
	case kindBool:
		return readCells[sql.NullBool](ctx, m.db, c.name, kindBool)
	case kindTime:
		return readCells[sql.NullTime](ctx, m.db, c.name, kindTime)
	case kindBytes:
		return readCells[[]byte](ctx, m.db, c.name, kindBytes)
	case kindJSON:
		got, err := readCells[sql.NullString](ctx, m.db, c.name, kindString)
		for id, v := range got {
			if s, ok := v.(string); ok {
				got[id] = plainVal(jsonText(s))
			}
		}
		return got, err
	}
	return readCells[sql.NullString](ctx, m.db, c.name, kindString)
}

// check compares the whole table, column by column and then as the rows of a version.
func (m *migration) check(ctx context.Context, sh shape) error {
	for _, name := range slices.Sorted(maps.Keys(m.live)) {
		got, err := replanned(func() (map[int64]val, error) { return m.readColumn(ctx, m.live[name]) })
		if err != nil {
			return fmt.Errorf("reading column %s: %w", name, err)
		}
		if len(got) != len(m.rows) {
			return fmt.Errorf("the table has %d rows, want %d", len(got), len(m.rows))
		}
		for id, r := range m.rows {
			v, ok := got[id]
			if !ok {
				return fmt.Errorf("row %d is gone", id)
			}
			if _, ok := r[name].(anything); ok {
				r[name] = v
			}
			if !sameVal(r[name], v) {
				return fmt.Errorf("row %d: column %s holds %s, want %s", id, name, showVal(v), showVal(r[name]))
			}
		}
	}
	if sh == nil {
		return nil
	}
	s := sh.describe()
	unreadable := false
	for _, r := range m.rows {
		for i := range s.cols {
			unreadable = unreadable || !s.cols[i].null && r[s.cols[i].name] == nil
		}
	}
	got, err := replanned(func() ([]row, error) { return sh.dump(ctx, m.db) })
	if unreadable {
		if err == nil {
			return fmt.Errorf("%s reads a NULL into a field that has none", sh.name())
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the rows as %s: %w", sh.name(), err)
	}
	for _, r := range got {
		want := m.rows[r[0].(int64)]
		for i := range s.cols {
			if v := plainVal(r[i]); !sameVal(want[s.cols[i].name], v) {
				return fmt.Errorf("row %v: %s.%s reads %s, want %s", r[0], sh.name(), s.cols[i].field, showVal(v), showVal(want[s.cols[i].name]))
			}
		}
	}
	return nil
}

// duplicates tells whether rows share the values of cols: surely, where every database
// calls them equal, or maybe, where one may.
func (m *migration) duplicates(cols []string, extra map[string]val) (surely, maybe bool) {
	rows := slices.Collect(maps.Values(m.rows))
	if extra != nil {
		rows = append(rows, extra)
	}
	for i, a := range rows {
		for _, b := range rows[:i] {
			same, alike := a["deleted_at"] == nil && b["deleted_at"] == nil, true
			for _, c := range cols {
				x, y := a[c], b[c]
				same = same && x != nil && y != nil && sameVal(x, y)
				xs, isText := x.(string)
				ys, _ := y.(string)
				alike = alike && (sameVal(x, y) || isText && strings.TrimRight(xs, " ") == strings.TrimRight(ys, " "))
			}
			surely, maybe = surely || same, maybe || alike
		}
	}
	return surely, maybe
}

func uniqueColumns(s *schema) [][]string {
	var out [][]string
	for _, u := range s.uniques {
		if !u.primary {
			out = append(out, names(s, u.cols))
		}
	}
	return out
}

// runScript runs the statements of a generated script, with review also those it has in comments.
func (m *migration) runScript(ctx context.Context, script string, review bool) error {
	for line := range strings.SplitSeq(script, "\n") {
		stmt, ok := statementOf(line, review)
		if !ok {
			continue
		}
		// A line can hold several statements, which count together or not at all, as in the
		// transaction that the migration runner gives a step where the server allows it.
		if err := liteorm.Transaction(ctx, m.db, func(tx *liteorm.Tx) error {
			_, err := tx.Exec(ctx, stmt)
			return err
		}); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// unknownTypes says that a script which failed may have changed the type of any column.
func (m *migration) unknownTypes() {
	for _, l := range m.live {
		l.decl = "unknown"
	}
}

// replanned calls read again as long as it meets a connection of Postgres that has a plan from
// before a type changed, which fails once.
func replanned[V any](read func() (V, error)) (v V, err error) {
	for range 10 {
		if v, err = read(); err == nil || !strings.Contains(err.Error(), "cached plan must not change") {
			break
		}
	}
	return v, err
}

var commentedStatement = regexp.MustCompile(`^-- (?:destructive \(review before applying\)|reviewable type change \(.*? -> .*?\)): (.*)$`)

func statementOf(line string, review bool) (string, bool) {
	if !strings.HasPrefix(line, "--") {
		return line, line != ""
	}
	found := commentedStatement.FindStringSubmatch(line)
	if !review || found == nil || !changesSomething.MatchString(found[1]) {
		return "", false
	}
	return found[1], true
}

func summary(ch orm.Changes) string {
	var b strings.Builder
	for _, f := range ch.Added {
		fmt.Fprintf(&b, "added %s; ", f.Column)
	}
	for _, c := range ch.Removed {
		fmt.Fprintf(&b, "removed %s; ", c.Name)
	}
	for _, c := range ch.Changed {
		fmt.Fprintf(&b, "changed %s from %s to %s; ", c.Column, c.From, c.To)
	}
	for _, x := range ch.AddedIndexes {
		fmt.Fprintf(&b, "added index %s; ", x.Name)
	}
	for _, x := range ch.ChangedIndexes {
		fmt.Fprintf(&b, "changed index %s to %s: %s (%s); ", x.Live.Name, x.Model.Name, x.Difference, x.Kept)
	}
	for _, x := range ch.RemovedIndexes {
		fmt.Fprintf(&b, "removed index %s; ", x.Name)
	}
	return b.String()
}

// adopt brings the picture of the live table to a version.
func (m *migration) adopt(sh shape, created, reviewed bool) {
	s := sh.describe()
	inModel := map[string]bool{}
	for _, c := range s.cols {
		inModel[c.name] = true
		decl := declOf(s, c)
		old := m.live[c.name]
		if old != nil {
			if reviewed && !m.target.traits.noRetype {
				old.kind, old.decl = c.kind, decl
			}
			continue
		}
		l := &liveColumn{column: c, decl: decl}
		l.notnull = c.notnull && (created || l.hasDef) // else the rows that exist have no value
		m.live[c.name] = l
		for _, r := range m.rows {
			r[c.name] = nil
			if c.hasDef {
				r[c.name] = plainVal(c.def)
			}
		}
	}
	if !reviewed {
		return
	}
	for name := range m.live {
		if !inModel[name] {
			delete(m.live, name)
			for _, r := range m.rows {
				delete(r, name)
			}
		}
	}
}

// step takes the table to a version, checks it, and inserts the step's rows.
func (m *migration) step(ctx context.Context, sh shape, st migrateStep, created bool) error {
	s := sh.describe()
	m.ddl.stmts = nil
	before, err := sh.diff(ctx, m.db)
	if err != nil {
		return fmt.Errorf("Diff of %s: %w", sh.name(), err)
	}
	if created && st.mode >= byScript {
		st.mode = byAuto
	}
	mode := st.mode
	switch mode {
	case byAuto, byReplace:
		opt := ""
		if mode == byReplace {
			opt = ", orm.WithReplaceChangedIndexes()"
		}
		m.code = append(m.code, fmt.Sprintf("\torm.AutoMigrate[%s](ctx, db%s)", sh.name(), opt))
		err = sh.sync(ctx, m.db, mode == byReplace)
	default:
		var up, down string
		if up, down, err = sh.generate(ctx, m.db); err != nil {
			return fmt.Errorf("GenerateMigration of %s: %w", sh.name(), err)
		}
		m.code = append(m.code, "\t// from GenerateMigration["+sh.name()+"]")
		for line := range strings.SplitSeq(up, "\n") {
			if stmt, ok := statementOf(line, mode == byReviewed); ok {
				m.code = append(m.code, fmt.Sprintf("\tdb.Exec(ctx, %s)", quoteGo(stmt)))
			}
		}
		err = m.runScript(ctx, up, mode == byReviewed)
		if err != nil && mode == byReviewed && strings.Contains(err.Error(), "ALTER COLUMN") && strings.Contains(err.Error(), "is dependent on column") {
			// SQL Server changes no type of a column that has an index.
			m.stats["a type held by an index"]++
			m.unknownTypes()
			if err := m.partly(ctx, sh); err != nil {
				return err
			}
			if err := m.check(ctx, nil); err != nil {
				return err
			}
			return m.step(ctx, sh, migrateStep{to: st.to, mode: byReplace, rows: st.rows}, false)
		}
		if err == nil && mode == byRoundTrip {
			m.code = append(m.code, "\t// and back: "+quoteGo(down))
			if err := m.runScript(ctx, down, false); err != nil {
				return fmt.Errorf("the down script of %s: %w", sh.name(), err)
			}
			after, err := sh.diff(ctx, m.db)
			if err != nil {
				return err
			}
			if a, b := summary(before), summary(after); a != b {
				return fmt.Errorf("after up and down %s differs by %q, before by %q", sh.name(), b, a)
			}
			if err := m.check(ctx, nil); err != nil {
				return fmt.Errorf("after up and down: %w", err)
			}
			if err := m.runScript(ctx, up, false); err != nil {
				return fmt.Errorf("the up script after up and down: %w", err)
			}
		}
	}

	// A unique index can be refused by the rows.
	next := m.fork()
	next.adopt(sh, created, mode == byReviewed)
	if err != nil && m.target.traits.noRetype && len(m.rows) > 0 && strings.Contains(err.Error(), "non-constant default") {
		m.stats["a new column with the time as its default"]++
		return m.startOver(ctx, sh, st)
	}
	surely, maybe := false, false
	for _, u := range uniqueColumns(s) {
		a, b := next.duplicates(u, nil)
		surely, maybe = surely || a, maybe || b
	}
	m.uniques = append(m.uniques, uniqueColumns(s)...)
	if err != nil {
		if !maybe {
			return fmt.Errorf("migrating to %s: %w", sh.name(), err)
		}
		if !errors.Is(err, liteorm.ErrUnique) {
			return fmt.Errorf("the rows break a unique index of %s, but the error isn't ErrUnique: %w", sh.name(), err)
		}
		m.stats["refused by the rows"]++
		if mode == byReviewed { // on some databases a part of it stays
			m.unknownTypes()
		}
		return m.startOver(ctx, sh, st)
	}
	m.adopt(sh, created, mode == byReviewed)
	m.stats["migrations"]++
	if surely && created {
		return errors.New("a unique index over rows that share its values")
	}

	after, err := sh.diff(ctx, m.db)
	if err != nil {
		return err
	}
	if err := m.checkDiff(sh, after, mode, created); err != nil {
		return fmt.Errorf("Diff after the migration to %s: %w", sh.name(), err)
	}
	if err := m.check(ctx, sh); err != nil {
		return fmt.Errorf("after the migration to %s: %w", sh.name(), err)
	}
	m.ddl.stmts = nil
	if err := sh.sync(ctx, m.db, mode != byAuto); err != nil {
		return fmt.Errorf("a second AutoMigrate of %s: %w", sh.name(), err)
	}
	if len(m.ddl.stmts) > 0 {
		return fmt.Errorf("a second AutoMigrate of %s ran %q", sh.name(), m.ddl.stmts)
	}
	for _, r := range st.rows {
		if err := m.insert(ctx, sh, r); err != nil {
			return err
		}
	}
	return m.check(ctx, sh)
}

// startOver goes on after a migration that the rows made impossible: they are all there still,
// and without them the version is reached.
func (m *migration) startOver(ctx context.Context, sh shape, st migrateStep) error {
	if err := m.partly(ctx, sh); err != nil {
		return err
	}
	if err := m.check(ctx, nil); err != nil {
		return fmt.Errorf("after a migration to %s that failed: %w", sh.name(), err)
	}
	m.code = append(m.code, "\tdb.Exec(ctx, \"DELETE FROM rnd_shapes\")")
	if _, err := m.db.Exec(ctx, "DELETE FROM rnd_shapes"); err != nil {
		return err
	}
	clear(m.rows)
	return m.step(ctx, sh, migrateStep{to: st.to, mode: byReplace, rows: st.rows}, false)
}

func (m *migration) fork() *migration {
	n := &migration{target: m.target, live: map[string]*liveColumn{}, rows: map[int64]map[string]val{}}
	for k, c := range m.live {
		l := *c
		n.live[k] = &l
	}
	for id, r := range m.rows {
		n.rows[id] = maps.Clone(r)
	}
	return n
}

// partly takes over the columns that a failed migration to sh has added.
func (m *migration) partly(ctx context.Context, sh shape) error {
	cols, err := orm.IntrospectColumnTypes(ctx, m.db, "rnd_shapes")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, c := range cols {
		have[c.Name] = true
	}
	next := m.fork()
	next.adopt(sh, false, false)
	for name, c := range next.live {
		if have[name] && m.live[name] == nil {
			m.live[name] = c
			for id, r := range next.rows {
				m.rows[id][name] = r[name]
			}
		}
	}
	for name := range m.live {
		if !have[name] { // a reviewed script dropped it
			delete(m.live, name)
			for _, r := range m.rows {
				delete(r, name)
			}
		}
	}
	return nil
}

func (m *migration) checkDiff(sh shape, ch orm.Changes, mode migrateMode, created bool) error {
	s := sh.describe()
	bad := func(what string) error { return fmt.Errorf("%s: %s", what, summary(ch)) }
	if created && !ch.Empty() {
		return bad("a new table differs")
	}
	if len(ch.Added) > 0 || len(ch.AddedIndexes) > 0 {
		return bad("it still adds something")
	}
	if mode != byAuto {
		for _, x := range ch.ChangedIndexes {
			if x.Kept == "" {
				return bad("a changed index is left")
			}
		}
	}
	if mode == byReviewed && len(ch.RemovedIndexes) > 0 {
		return bad("the script dropped not every index")
	}
	var removed []string
	for _, c := range ch.Removed {
		removed = append(removed, c.Name)
	}
	var want []string
	inModel := map[string]bool{}
	for _, c := range s.cols {
		inModel[c.name] = true
	}
	for name := range m.live {
		if !inModel[name] {
			want = append(want, name)
		}
	}
	slices.Sort(removed)
	slices.Sort(want)
	if !slices.Equal(removed, want) {
		return bad(fmt.Sprintf("the removed columns should be %q", want))
	}
	for _, c := range ch.Changed {
		i := slices.IndexFunc(s.cols, func(x column) bool { return x.name == c.Column })
		if m.live[c.Column].decl == declOf(s, s.cols[i]) {
			return bad("the type of " + c.Column + " is the model's")
		}
	}
	return nil
}

func (m *migration) insert(ctx context.Context, sh shape, r row) error {
	s := sh.describe()
	stored := map[string]val{}
	var missing string
	for name, l := range m.live {
		stored[name] = nil
		if l.hasDef {
			stored[name] = plainVal(l.def)
		} else if l.notnull {
			missing = name
		}
	}
	for i, c := range s.cols {
		stored[c.name] = plainVal(r[i])
		if missing == c.name {
			missing = ""
		}
		if m.live[c.name].notnull && r[i] == nil {
			missing = c.name
		}
	}
	for name, l := range m.live { // a column the version lacks
		if !slices.ContainsFunc(s.cols, func(c column) bool { return c.name == name }) && l.notnull && !l.hasDef {
			missing = name
		}
	}
	m.code = append(m.code, fmt.Sprintf("\torm.NewRepo[%s](db).Create(ctx, &%s)", sh.name(), sh.source(r)))
	err := sh.insert(ctx, m.db, r)
	switch {
	case err != nil && m.target.traits.noSelfQuery && strings.Contains(err.Error(), "Data truncated for functional index"):
		// MySQL can't leave a time column out whose default is in an index over live rows.
		m.stats["a default in an index over live rows"]++
	case missing != "":
		if !errors.Is(err, liteorm.ErrNotNull) {
			return fmt.Errorf("an insert of %s without %s: %w", sh.name(), missing, err)
		}
		m.stats["inserts without a required column"]++
	case err != nil:
		if errors.Is(err, liteorm.ErrUnique) {
			for _, u := range m.uniques {
				if _, maybe := m.duplicates(u, stored); maybe {
					m.stats["duplicates"]++
					return nil
				}
			}
		}
		return fmt.Errorf("an insert of %s: %w", sh.name(), err)
	default:
		m.rows[r[0].(int64)] = stored
		m.stats["rows"]++
	}
	return nil
}

func (m *migration) run(ctx context.Context, steps []migrateStep) error {
	m.live, m.rows, m.uniques, m.code = map[string]*liveColumn{}, map[int64]map[string]val{}, nil, nil
	if _, err := m.db.Exec(ctx, "DROP TABLE IF EXISTS rnd_shapes"); err != nil {
		return err
	}
	for i, st := range steps {
		if err := m.step(ctx, shapes[st.to], st, i == 0); err != nil {
			return err
		}
	}
	return nil
}

func (g *generator) migrateSteps(n int) []migrateStep {
	out := make([]migrateStep, n)
	id := int64(0)
	for i := range out {
		st := migrateStep{to: g.IntN(len(shapes)), mode: migrateMode(g.weighted(25, 25, 15, 15, 20))}
		s := shapes[st.to].describe()
		for range 3 {
			id++
			r := row{id}
			for c := 1; c < len(s.cols); c++ {
				r = append(r, g.shapeCell(s, c))
			}
			st.rows = append(st.rows, r)
		}
		out[i] = st
	}
	return out
}

// shapeCell makes a value that every type of the column's kind holds.
func (g *generator) shapeCell(s *schema, i int) val {
	c := &s.cols[i]
	if c.null && !c.notnull && g.chance(25) || c.name == "deleted_at" && g.chance(85) {
		return nil
	}
	switch c.kind {
	case kindInt:
		if c.name == "small" {
			return int64(g.IntN(128))
		}
		return int64(g.IntN(2000) - 1000)
	case kindUint:
		return uint64(g.IntN(128))
	case kindFloat:
		return float64(g.IntN(4001)-2000) / 4
	case kindTime:
		return time.Date(2000+g.IntN(50), 3, 4, 5, 6, 7, 1000*g.IntN(1000), time.UTC)
	}
	return g.value(s, i)
}

var namesAndNumbers = regexp.MustCompile("Shape\\d+|(ix|ux)_\\w+|rnd_shapes\\.\\w+|\"\\w+\"|`\\w+`|\\[\\w+\\]|(row|column) \\w+|'\\w+'|[0-9]+")

// migrateFailure names a difference without what depends on the version and the values.
func migrateFailure(err error) string {
	_, text, _ := strings.Cut(namesAndNumbers.ReplaceAllString(err.Error(), "#"), "#")
	return text
}

// TestRandomMigrations takes a table with rows through random versions of its model, by
// AutoMigrate or by a script of GenerateMigration, with the variables of TestRandom. Every
// row has to survive, with the default of a new column in it, a second AutoMigrate has to
// run nothing, and Diff has to list what the way leaves to do and no more.
func TestRandomMigrations(t *testing.T) {
	first, count, size := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", 25), envInt("LITEORM_RANDOM_STEPS", 5)
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	for _, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			m := &migration{target: tg, ddl: &ddlObserver{}, stats: map[string]int{}}
			db, err := tg.open(ctx, time.Now, liteorm.WithObserver(m.ddl))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m.db = db
			seen := map[string]int{}
			for seed := uint64(first); seed < uint64(first+count); seed++ {
				steps := newGenerator(seed).migrateSteps(size)
				err := m.run(ctx, steps)
				if err == nil {
					continue
				}
				key := migrateFailure(err)
				if seen[key]++; seen[key] > 1 {
					continue
				}
				steps, err = m.shrink(ctx, steps, err)
				t.Errorf("seed %d, %d versions after shrinking\n%s", seed, len(steps), m.program(err, steps))
				if !keep {
					break
				}
			}
			t.Logf("%s: %d seeds of %d versions, %v", tg.traits.name, count, size, m.stats)
			for k, n := range seen {
				t.Logf("%5d x %s", n, k)
			}
		})
	}
}

// shrink drops versions and rows as long as the failure stays the same.
func (m *migration) shrink(ctx context.Context, steps []migrateStep, failed error) ([]migrateStep, error) {
	key := migrateFailure(failed)
	try := func(cand []migrateStep) bool {
		err := m.run(ctx, cand)
		if err == nil || migrateFailure(err) != key {
			return false
		}
		steps, failed = cand, err
		return true
	}
	for again := true; again; {
		again = false
		for i := len(steps) - 1; i >= 0; i-- {
			if len(steps) > 1 && try(without(steps, i)) {
				again = true
				continue
			}
			for j := range slices.Backward(steps[i].rows) {
				cand := slices.Clone(steps)
				cand[i].rows = without(steps[i].rows, j)
				again = try(cand) || again
			}
			if steps[i].mode != byAuto {
				cand := slices.Clone(steps)
				cand[i].mode = byAuto
				again = try(cand) || again
			}
		}
	}
	if err := m.run(ctx, steps); err != nil { // for its code
		failed = err
	}
	return steps, failed
}

// program writes the failing calls as Go source, for the main function of TestRandom's.
func (m *migration) program(err error, steps []migrateStep) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %v\n\n", m.target.traits.name, err)
	done, printed := map[reflect.Type]bool{}, map[int]bool{}
	for _, st := range steps {
		if !printed[st.to] {
			b.WriteString(shapes[st.to].describe().goSource(done))
		}
		printed[st.to] = true
	}
	return b.String() + strings.Join(m.code, "\n")
}
