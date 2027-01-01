package random_test

import (
	"cmp"
	"context"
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

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// actionWorlds are the action worlds by number, which goes on after firstActionWorld.
var actionWorlds = map[int][][]people{}

const firstActionWorld = 1000

func addActionWorld(w int, links string, models ...people) bool {
	w += firstActionWorld
	linkTables[w] = links
	actionWorlds[w] = append(actionWorlds[w], models)
	return true
}

// way is a call that deletes rows or changes a column of one.
type way string

const (
	repoDelete   way = "Repo.Delete"
	forceDelete  way = "ForceDelete"
	matching     way = "DeleteMatching"
	queryDeletes way = "query.Delete"
	rawDelete    way = "DELETE"
	queryUpdates way = "query.Update"
	repoUpdate   way = "Repo.Update"
	repoOnly     way = "UpdateOnly"
	repoSave     way = "Save"
	rawUpdate    way = "UPDATE"
)

func (w way) deletes() bool {
	return slices.Contains([]way{repoDelete, forceDelete, matching, queryDeletes, rawDelete}, w)
}

// soft tells whether w deletes the rows of a model with a soft-delete column softly.
func (w way) soft() bool { return w == repoDelete || w == matching }

// actor is what an action step does through a model.
type actor interface {
	// act runs w for the rows vs, which are pointers to the model. to is the new value of the
	// field of the column col.
	act(ctx context.Context, sess liteorm.Session, w way, vs []any, col string, to reflect.Value) (int64, error)
}

// actingModel is a model that rows are deleted through. The versions without constraints
// aren't, since each costs the compiler its own code for all of these calls.
type actingModel[T any] struct{ peopleModel[T] }

func actingOf[T any]() people { return actingModel[T]{} }

func (m actingModel[T]) act(ctx context.Context, sess liteorm.Session, w way, vs []any, col string, to reflect.Value) (int64, error) {
	repo := orm.NewRepo[T](sess)
	keys := keyColumns(m.typ())
	cols := columnsOf(m.typ())
	var each []query.Predicate
	for _, v := range vs {
		var ps []query.Predicate
		for _, k := range keys {
			ps = append(ps, equals(k, reflect.ValueOf(v).Elem().FieldByIndex(cols[k].Index)))
		}
		each = append(each, query.And(ps...))
	}
	where := query.Or(each...)
	changed := func() *T {
		v := *vs[0].(*T)
		reflect.ValueOf(&v).Elem().FieldByIndex(cols[col].Index).Set(to)
		return &v
	}
	switch w {
	case repoDelete:
		return 1, repo.Delete(ctx, vs[0].(*T))
	case forceDelete:
		return 1, repo.ForceDelete(ctx, vs[0].(*T))
	case matching:
		return repo.Filter(where).DeleteMatching(ctx)
	case queryDeletes:
		return query.Delete[T](sess).Filter(where).Exec(ctx)
	case queryUpdates:
		return query.Update[T](sess).Set(assignedTo(col, to)).Filter(where).Exec(ctx)
	case repoUpdate:
		return 1, repo.Update(ctx, changed())
	case repoOnly:
		return 1, repo.UpdateOnly(ctx, changed(), col)
	case repoSave:
		return 1, repo.Save(ctx, changed())
	}
	d := sess.Dialect()
	q := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	var args []any
	arg := func(v reflect.Value) string {
		args = append(args, v.Interface())
		return string(d.AppendPlaceholder(nil, len(args)))
	}
	stmt := "DELETE FROM " + q(m.table())
	if w == rawUpdate {
		stmt = "UPDATE " + q(m.table()) + " SET " + q(col) + " = " + arg(to)
	}
	for i, v := range vs {
		stmt += []string{" WHERE ", " OR "}[min(i, 1)]
		for j, k := range keys {
			stmt += []string{"", " AND "}[min(j, 1)] + q(k) + " = " + arg(reflect.ValueOf(v).Elem().FieldByIndex(cols[k].Index))
		}
	}
	res, err := sess.Exec(ctx, stmt, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected(), nil
}

func equals(col string, v reflect.Value) query.Predicate {
	switch v := v.Interface().(type) {
	case int32:
		return query.Col[int32](col).Eq(v)
	case int64:
		return query.Col[int64](col).Eq(v)
	case uint32:
		return query.Col[uint32](col).Eq(v)
	case string:
		return query.Col[string](col).Eq(v)
	}
	return query.Col[uuid.UUID](col).Eq(v.Interface().(uuid.UUID))
}

func assignedTo(col string, v reflect.Value) query.Assignment {
	switch v := v.Interface().(type) {
	case int32:
		return query.Col[int32](col).Unvalidated().To(v)
	case int64:
		return query.Col[int64](col).Unvalidated().To(v)
	case uint32:
		return query.Col[uint32](col).Unvalidated().To(v)
	case string:
		return query.Col[string](col).Unvalidated().To(v)
	}
	return query.Col[uuid.UUID](col).Unvalidated().To(v.Interface().(uuid.UUID))
}

// reference is a foreign key as the catalog has it.
type reference struct{ table, col, ref, refCol, del, upd string }

var referenceAction = regexp.MustCompile(`ON (DELETE|UPDATE) (CASCADE|SET NULL|SET DEFAULT)`)

func referencesOf(c catalog) []reference {
	var out []reference
	for _, t := range slices.Sorted(maps.Keys(c)) {
		for _, p := range slices.Sorted(maps.Keys(c[t])) {
			m := foreignKeyPart.FindStringSubmatch(p)
			if m == nil {
				continue
			}
			f := reference{table: t, col: m[1], ref: m[2], refCol: m[3]}
			for _, a := range referenceAction.FindAllStringSubmatch(c[t][p], -1) {
				if a[1] == "DELETE" {
					f.del = a[2]
				} else {
					f.upd = a[2]
				}
			}
			out = append(out, f)
		}
	}
	return out
}

// skipsAction tells whether MySQL 9 may leave out an action of a delete, without an error: of the
// second key of a table that refers twice to another one, when the first cascades and a third
// table refers to it with an action.
func skipsAction(refs []reference) bool {
	return slices.ContainsFunc(refs, func(f reference) bool {
		return f.del == "CASCADE" &&
			slices.ContainsFunc(refs, func(o reference) bool { return o.table == f.table && o.ref == f.ref && o.col != f.col }) &&
			slices.ContainsFunc(refs, func(o reference) bool { return o.ref == f.table && o.del != "" })
	})
}

// shadowRow is a row of the model in memory of the tables that an action step changes.
type shadowRow struct {
	vals map[string]string
	gone bool
}

type shadow struct {
	tables map[string][]*shadowRow
	refs   []reference
	keys   map[string][]string
	// defaults are the defaults of the foreign key columns, by table and column.
	defaults map[string]string
	fired    map[string]int
	// early is set when a foreign key without an action had rows that refer to a changed key
	// at the time of the change. A database that looks at once refuses it, whatever becomes of
	// these rows, and one that looks at the end goes by what there is then.
	early bool
	// met is set when a delete went on to a row that was gone already, which a database may
	// count as one of the statement or not.
	met bool
	// itself is set when a change of a key, or a delete, went on to the same table.
	itself bool
}

func shadowOf(rows snapshot, refs []reference, keys map[string][]string, defaults map[string]string) *shadow {
	s := &shadow{tables: map[string][]*shadowRow{}, refs: refs, keys: keys, defaults: defaults, fired: map[string]int{}}
	for t, rs := range rows {
		for _, k := range slices.Sorted(maps.Keys(rs)) {
			s.tables[t] = append(s.tables[t], &shadowRow{vals: maps.Clone(rs[k])})
		}
	}
	return s
}

func (s *shadow) delete(table string, r *shadowRow) {
	if r.gone {
		s.met = true
		return
	}
	r.gone = true
	for _, f := range s.refs {
		if f.ref == table {
			s.itself = s.itself || f.table == table && f.del != ""
			s.fire(f, "delete", f.del, r.vals[f.refCol], "")
		}
	}
}

func (s *shadow) set(table string, r *shadowRow, col, to string) {
	was := r.vals[col]
	if r.gone || was == to {
		return
	}
	r.vals[col] = to
	for _, f := range s.refs {
		if f.ref == table && f.refCol == col {
			s.itself = s.itself || f.table == table
			s.fire(f, "update", f.upd, was, to)
		}
	}
}

// fire does what f says for the rows that refer to the key value was.
func (s *shadow) fire(f reference, event, action, was, to string) {
	if was == "NULL" {
		return
	}
	for _, r := range s.tables[f.table] {
		if r.vals[f.col] != was {
			continue
		}
		if r.gone { // in the same statement
			s.early = s.early || action == ""
			s.met = s.met || action == "CASCADE" && event == "delete"
			continue
		}
		s.fired["on "+event+" "+strings.ToLower(cmp.Or(action, "no action"))]++
		switch {
		case action == "CASCADE" && event == "delete":
			s.delete(f.table, r)
		case action == "CASCADE":
			s.set(f.table, r, f.col, to)
		case action == "SET NULL":
			s.set(f.table, r, f.col, "NULL")
		case action == "SET DEFAULT":
			s.set(f.table, r, f.col, cmp.Or(s.defaults[f.table+"."+f.col], "NULL"))
		default:
			s.early = true
		}
	}
}

// refused is why the rows can't be stored, or nil.
func (s *shadow) refused(live catalog) error {
	for _, f := range s.refs {
		for _, r := range s.tables[f.table] {
			if v := r.vals[f.col]; !r.gone && v != "NULL" && !slices.ContainsFunc(s.tables[f.ref], func(o *shadowRow) bool { return !o.gone && o.vals[f.refCol] == v }) {
				return liteorm.ErrForeignKey
			}
		}
	}
	for t, rows := range s.tables {
		seen := map[string]bool{}
		for _, r := range rows {
			if r.gone {
				continue
			}
			var key []string
			for _, k := range s.keys[t] {
				key = append(key, r.vals[k])
			}
			if k := strings.Join(key, "|"); len(key) > 0 && seen[k] {
				return liteorm.ErrUnique
			} else {
				seen[k] = true
			}
			for c, v := range r.vals {
				if v == "NULL" && required(live[t]["column "+c]) {
					return liteorm.ErrNotNull
				}
			}
		}
	}
	return nil
}

// list is every row, as text, in an order of its own.
func (s *shadow) list() []string {
	var out []string
	for t, rows := range s.tables {
		for _, r := range rows {
			if !r.gone {
				out = append(out, fmt.Sprintf("%s %v", t, r.vals))
			}
		}
	}
	slices.Sort(out)
	return out
}

func onlyIn(a, b []string) []string {
	var out []string
	b = slices.Clone(b)
	for _, s := range a {
		if i := slices.Index(b, s); i >= 0 {
			b = slices.Delete(b, i, i+1)
		} else {
			out = append(out, s)
		}
	}
	return out
}

// find is the row of the shadow that the struct v is.
func (s *shadow) find(m people, v reflect.Value) *shadowRow {
	by := keyColumns(m.typ())
	cols := columnsOf(m.typ())
	if _, ok := cols["slug"]; ok { // a UUID has no text that is the same everywhere
		by = []string{"slug"}
	}
	for _, r := range s.tables[m.table()] {
		if !slices.ContainsFunc(by, func(c string) bool { return r.vals[c] != fmt.Sprint(v.FieldByIndex(cols[c].Index).Interface()) }) {
			return r
		}
	}
	return nil
}

// actions deletes rows and changes keys, each in a transaction of its own that is undone, and
// compares every row of every table with what the foreign keys of the catalog say.
func (r *worldRun) actions(ctx context.Context, st worldStep, count int) error {
	live, start, err := r.state(ctx)
	if err != nil {
		return err
	}
	g := newGenerator(st.seed + 1)
	models := versionsOf(r.world)[st.version]
	defaults := map[string]string{}
	var with []people // those that have rows
	for _, m := range models {
		for name, f := range columnsOf(m.typ()) {
			if _, opts := optionsOf(f.Tag.Get("orm")); opts["default"] != "" {
				defaults[m.table()+"."+name] = opts["default"]
			}
		}
		if _, ok := m.(actor); ok && len(r.made[m.table()]) > 0 {
			with = append(with, m)
		}
	}
	if len(with) == 0 {
		return nil
	}
	refs := referencesOf(live)
	for range count {
		if err := r.action(ctx, g, pickOne(g, with...), live, refs, defaults); err != nil {
			return err
		}
	}
	_, end, err := r.state(ctx)
	if err != nil {
		return err
	}
	if err := start.lost(end, nil, func(string, string) bool { return false }); err != nil {
		return fmt.Errorf("after the actions were undone: %w", err)
	}
	return nil
}

func (r *worldRun) action(ctx context.Context, g *generator, m people, live catalog, refs []reference, defaults map[string]string) error {
	t := m.table()
	cols := columnsOf(m.typ())
	// The rows were made by a version of the model that may not be this one.
	asModel := func(m people, was reflect.Value) reflect.Value {
		v := reflect.New(m.typ())
		for _, f := range columnsOf(m.typ()) {
			if old := was.FieldByName(f.Name); old.IsValid() {
				v.Elem().FieldByIndex(f.Index).Set(old)
			}
		}
		return v
	}
	made := slices.Clone(r.made[t])
	g.Shuffle(len(made), func(i, j int) { made[i], made[j] = made[j], made[i] })
	_, softly := cols["deleted_at"]

	w := pickOne(g, repoDelete, forceDelete, matching, queryDeletes, rawDelete, queryUpdates, queryUpdates, queryUpdates, rawUpdate, rawUpdate, repoUpdate, repoOnly, repoSave)
	var vs []any
	n := 1
	if w == matching || w == queryDeletes || w == rawDelete {
		n = 1 + g.IntN(min(3, len(made)))
	}
	for _, v := range made[:n] {
		vs = append(vs, asModel(m, v).Interface())
	}
	col, to := "", reflect.Value{}
	if !w.deletes() {
		var can []string
		keys := keyColumns(m.typ())
		for _, c := range append(slices.Clone(keys), "slug") {
			f, ok := cols[c]
			if !ok || strings.Contains(live[t]["column "+c], "identity=true") || (w == repoUpdate || w == repoOnly || w == repoSave) && slices.Contains(keys, c) {
				continue
			}
			if c == "item_id" { // a foreign key of its own
				continue
			}
			can = append(can, c)
			to = nth(f.Type, 95)
		}
		if len(can) == 0 {
			return nil
		}
		col = pickOne(g, can...)
		to = nth(cols[col].Type, 95)
	}
	loop, deleted := g.chance(25), people(nil)
	if g.chance(30) {
		for _, o := range versionsOf(r.world) {
			for _, o := range o {
				_, acts := o.(actor)
				if _, ok := columnsOf(o.typ())["deleted_at"]; ok && acts && o.table() != t && len(r.made[o.table()]) > 0 && live[o.table()] != nil {
					deleted = o
				}
			}
		}
	}

	what := fmt.Sprintf("%s of %d rows of %s", w, n, t)
	if col != "" {
		what = fmt.Sprintf("%s of %s.%s", w, t, col)
	}
	what += fmt.Sprintf(" (first %+v)", reflect.ValueOf(vs[0]).Elem().Interface())
	var ran error
	refused := false
	err := liteorm.Transaction(ctx, r.db, func(tx *liteorm.Tx) error {
		if loop {
			for tab, parts := range live {
				if _, ok := parts["column parent_id"]; ok {
					q := func(s string) string { return string(tx.Dialect().QuoteIdent(nil, s)) }
					if _, err := tx.Exec(ctx, "UPDATE "+q(tab)+" SET "+q("parent_id")+" = "+q("id")); err != nil {
						return fmt.Errorf("rows that refer to themselves: %w", err)
					}
				}
			}
		}
		if deleted != nil {
			v := asModel(deleted, r.made[deleted.table()][0])
			if _, err := deleted.(actor).act(ctx, tx, repoDelete, []any{v.Interface()}, "", reflect.Value{}); err != nil {
				return fmt.Errorf("a soft delete of %s before: %w", deleted.table(), err)
			}
		}
		rows, err := readRows(ctx, tx, live, r.keys)
		if err != nil {
			return err
		}
		want := shadowOf(rows, refs, r.keys, defaults)
		var direct []*shadowRow
		for _, v := range vs {
			row := want.find(m, reflect.ValueOf(v).Elem())
			if row == nil {
				return fmt.Errorf("%s: the row isn't there", what)
			}
			direct = append(direct, row)
		}
		n, err := m.(actor).act(ctx, tx, w, vs, col, to)
		var now snapshot
		if err == nil {
			if now, err = readRows(ctx, tx, live, r.keys); err != nil {
				return err
			}
		} else {
			ran = err
		}
		var got *shadow
		stored := "another value"
		if ran == nil {
			got = shadowOf(now, refs, r.keys, defaults)
			if col != "" { // the new value, as the database writes it
				find := reflect.New(m.typ()).Elem()
				find.Set(reflect.ValueOf(vs[0]).Elem())
				if f := find.FieldByIndex(cols[col].Index); col == "slug" || cols["slug"].Name == "" {
					f.Set(to)
				}
				if row := got.find(m, find); row != nil {
					stored = row.vals[col]
				}
			}
		}
		for i, row := range direct {
			switch {
			case w.deletes() && softly && w.soft():
				if got != nil {
					if now := got.find(m, reflect.ValueOf(vs[i]).Elem()); now != nil && now.vals["deleted_at"] != "NULL" {
						row.vals["deleted_at"] = now.vals["deleted_at"]
					} else {
						return fmt.Errorf("%s: the row isn't deleted softly", what)
					}
				}
			case w.deletes():
				want.delete(t, row)
			default:
				want.set(t, row, col, stored)
			}
		}
		cause := want.refused(live)
		switch {
		case ran != nil && cause == nil && want.early && errors.Is(ran, liteorm.ErrForeignKey):
			r.stats["actions: refused at once"]++
			refused = true
		case ran != nil && cause == nil && want.itself && col != "" && r.tr.innodb && errors.Is(ran, liteorm.ErrForeignKey):
			r.stats["actions: a key that its own table refers to"]++
			refused = true
		case ran != nil && want.itself && r.tr.innodb && strings.Contains(ran.Error(), "Error 6575"): // of MySQL 9
			r.stats["actions: a tree that is too deep"]++
			refused = true
		case ran != nil && cause == nil:
			return fmt.Errorf("%s: %w, where the foreign keys allow it", what, ran)
		case ran != nil:
			if !errors.Is(ran, liteorm.ErrForeignKey) && !errors.Is(ran, liteorm.ErrNotNull) && !errors.Is(ran, liteorm.ErrUnique) {
				return fmt.Errorf("%s: %w, where %w was due", what, ran, cause)
			}
			r.stats["actions: refused"]++
			refused = true
		case cause != nil:
			return fmt.Errorf("%s succeeds, where %w was due", what, cause)
		default:
			a, b := got.list(), want.list()
			if d, e := onlyIn(a, b), onlyIn(b, a); len(d)+len(e) > 0 {
				if r.tr.name == "mysql" && w.deletes() && skipsAction(refs) {
					r.stats["actions: one that MySQL 9 skips"]++
					return errUndo
				}
				return fmt.Errorf("%s: the tables hold\n    %s\n  and should hold\n    %s", what, strings.Join(d, "\n    "), strings.Join(e, "\n    "))
			}
			if int(n) != len(vs) && (!want.met || n < 1 || int(n) > len(vs)) {
				return fmt.Errorf("%s returns %d rows, %d match", what, n, len(vs))
			}
			for k, n := range want.fired {
				r.stats["actions: "+k] += n
			}
			r.stats["actions: done by "+string(w)]++
		}
		return errUndo
	})
	if errors.Is(err, errUndo) || refused && errors.Is(err, liteorm.ErrTransactionLost) {
		return nil
	}
	return err
}

// TestRandomActions takes tables whose foreign keys have actions through versions of their
// models, as TestRandomWorlds does, and deletes rows and changes keys after each step, through
// LiteORM and by plain SQL. Every row of every table is compared with a model in memory of what
// the actions do. The variables are those of TestRandom.
func TestRandomActions(t *testing.T) {
	first, count, size, ops := envInt("LITEORM_RANDOM_SEED", 1), envInt("LITEORM_RANDOM_SEEDS", len(actionWorlds)), envInt("LITEORM_RANDOM_STEPS", 2), envInt("LITEORM_RANDOM_OPS", 8)
	keep := os.Getenv("LITEORM_RANDOM_KEEP") != ""
	second := targets(t)
	for i, tg := range targets(t) {
		t.Run(tg.traits.name, func(t *testing.T) {
			ctx := context.Background()
			r := &worldRun{tr: &tg.traits, ddl: &ddlObserver{}, stats: map[string]int{}, acts: ops}
			var err error
			if r.db, err = tg.open(ctx, time.Now, liteorm.WithObserver(r.ddl)); err != nil {
				t.Fatal(err)
			}
			defer r.db.Close()
			if r.fresh, err = second[i].open(ctx, time.Now); err != nil {
				t.Fatal(err)
			}
			defer r.fresh.Close()
			for seed := uint64(first); seed < uint64(first+count); seed++ {
				world := firstActionWorld + int(seed)%len(actionWorlds)
				g := newGenerator(seed)
				steps := g.worldSteps(world, size)
				for i := range steps {
					steps[i].rows = 3
					if steps[i].mode == worldEach || !steps[i].missing { // have to go by the order
						steps[i].shuffle = 0
					}
				}
				if g.chance(70) { // SQLite has the constraints of new tables only
					steps[0].version = 1 + g.IntN(2)
				}
				err := r.run(ctx, world, steps)
				if err == nil {
					continue
				}
				steps, err = r.shrink(ctx, world, steps, err)
				t.Errorf("%s: seed %d, world %d, %d steps after shrinking: %v\n%s", tg.traits.name, seed, world, len(steps), steps, err)
				if !keep {
					break
				}
			}
			for _, k := range slices.Sorted(maps.Keys(r.stats)) {
				t.Logf("%6d %s", r.stats[k], k)
			}
		})
	}
}
