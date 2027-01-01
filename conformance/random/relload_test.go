package random_test

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// tape is what an operation takes its choices from. Zero is the simplest choice, and what
// an empty tape gives, so that a shorter tape or one with zeros is a simpler operation.
type tape struct {
	vals []uint16
	at   int
}

func (t *tape) n(k int) int {
	if k <= 1 || t.at >= len(t.vals) {
		return 0
	}
	v := int(t.vals[t.at]) % k
	t.at++
	return v
}

// one is true in one of k cases.
func (t *tape) one(k int) bool { return t.n(k) == k-1 && k > 1 }

func oneOf[E any](t *tape, list ...E) E { return list[t.n(len(list))] }

// loadWhere is a condition on the rows of a load or of a view: SQL and what it says.
type loadWhere struct {
	sql  string
	args []any
	ok   func(r row) truth
}

// orderBy is a term of an order on a column of a model.
type orderBy struct {
	col   int
	desc  bool
	nulls int // 0 for the default, 1 for first and 2 for last
	raw   bool
}

// compare orders two rows by terms.
func compareBy(terms []orderBy, a, b row) int {
	for _, t := range terms {
		if c := t.compare(a[t.col], b[t.col]); c != 0 {
			return c
		}
	}
	return 0
}

func (t orderBy) compare(x, y val) int {
	if x == nil || y == nil {
		if x == nil && y == nil {
			return 0
		}
		first := t.nulls == 1 || t.nulls == 0 && !t.desc
		if (x == nil) == first {
			return -1
		}
		return 1
	}
	c := compareVals(x, y)
	if t.desc {
		c = -c
	}
	return c
}

// colNamed is a typed column of the Go type that a column of these models is named with.
func relOrder(s *schema, t orderBy, table string) query.OrderTerm {
	c := &s.cols[t.col]
	if t.raw {
		dir := " ASC"
		if t.desc {
			dir = " DESC"
		}
		return query.RawOrderTerm(cmp.Or(table, s.table) + "." + c.name + dir)
	}
	var term query.OrderTerm
	if c.kind == kindString {
		term = typedOrder(query.Col[string](c.name), t.desc, table)
	} else {
		term = typedOrder(query.Col[int64](c.name), t.desc, table)
	}
	switch t.nulls {
	case 1:
		term = term.NullsFirst()
	case 2:
		term = term.NullsLast()
	}
	return term
}

func typedOrder[V any](c query.Column[V], desc bool, table string) query.OrderTerm {
	if table != "" {
		c = c.Of(table)
	}
	if desc {
		return query.Desc(c)
	}
	return query.Asc(c)
}

func (t orderBy) String() string {
	return fmt.Sprintf("{col %d desc %t nulls %d raw %t}", t.col, t.desc, t.nulls, t.raw)
}

// loadPath is a path to load with its options.
type loadPath struct {
	rels    []*relation
	where   []loadWhere
	order   []orderBy
	deleted bool
}

func (p loadPath) path() string {
	names := make([]string, len(p.rels))
	for i, r := range p.rels {
		names[i] = r.field
	}
	return strings.Join(names, ".")
}

func (p loadPath) options() []orm.LoadOption {
	var out []orm.LoadOption
	for _, w := range p.where {
		out = append(out, orm.LoadWhere(w.sql, w.args...))
	}
	target := p.rels[len(p.rels)-1].target
	for _, t := range p.order {
		out = append(out, orm.LoadOrderBy(relOrder(target.schema, t, "")))
	}
	if p.deleted {
		out = append(out, orm.LoadIncludeDeleted())
	}
	return out
}

func (p loadPath) String() string {
	s := strconv.Quote(p.path())
	for _, w := range p.where {
		s += fmt.Sprintf(" where(%q, %v)", w.sql, w.args)
	}
	for _, t := range p.order {
		s += fmt.Sprintf(" order(%s %s)", p.rels[len(p.rels)-1].target.cols[t.col].name, t)
	}
	if p.deleted {
		s += " deleted"
	}
	return s
}

// planned is what several paths ask of one relation.
type planned struct {
	rel     *relation
	where   []loadWhere
	order   []orderBy
	deleted bool
	next    []*planned
}

func planOf(paths []loadPath) *planned {
	root := &planned{}
	for _, p := range paths {
		at := root
		for _, rel := range p.rels {
			i := slices.IndexFunc(at.next, func(c *planned) bool { return c.rel == rel })
			if i < 0 {
				i = len(at.next)
				at.next = append(at.next, &planned{rel: rel})
			}
			at = at.next[i]
			at.deleted = at.deleted || p.deleted
		}
		at.where, at.order = append(at.where, p.where...), append(at.order, p.order...)
	}
	return root
}

func (p *planned) child(rel *relation) *planned {
	for _, c := range p.next {
		if c.rel == rel {
			return c
		}
	}
	return nil
}

// sameKey tells whether two columns that a relation joins on are equal.
func sameKey(a, b val) bool {
	if a == nil || b == nil {
		return false
	}
	return keyOf(a) == keyOf(b)
}

func keyOf(v val) val {
	if u, ok := v.(uint64); ok {
		return int64(u)
	}
	return v
}

// related gives the rows of the target that belong to an owner with the key.
func (st *state) related(rel *relation, key val) []row {
	var out []row
	targets := st.tables[rel.target.table].rows
	if rel.link == nil {
		for _, r := range targets {
			if sameKey(r[rel.targetCol], key) && (rel.poly < 0 || r[rel.poly] == rel.polyVal) {
				out = append(out, r)
			}
		}
		return out
	}
	for _, l := range st.tables[rel.link.table].rows {
		if !sameKey(l[rel.linkOwner], key) {
			continue
		}
		for _, r := range targets {
			if sameKey(r[rel.targetCol], l[rel.linkTarget]) {
				out = append(out, r)
			}
		}
	}
	return out
}

func (s *schema) live(r row) bool { return s.soft < 0 || r[s.soft] == nil }

// asRead is r as a struct holds it, where a field that can't hold NULL is zero.
func (s *schema) asRead(r row) row {
	out := r.clone()
	for i, v := range out {
		if v == nil {
			out[i] = s.cols[i].zero()
		}
	}
	return out
}

// loadCheck compares what a load has put into structs with the state.
type loadCheck struct {
	st         *state
	nullAsZero bool
	taken      map[uintptr]string // the structs that a parent has already
}

// check looks at the relation fields of v, a struct of m, after the load of plan.
func (c *loadCheck) check(m *relModel, v reflect.Value, plan *planned, at string) error {
	for _, rel := range m.rels {
		fv, path := v.FieldByIndex(rel.index), at+"."+rel.field
		p := plan.child(rel)
		if p == nil {
			if !fv.IsZero() {
				return fmt.Errorf("%s is set, and no path loads it", path)
			}
			continue
		}
		if err := c.field(rel, p, m.load(v)[rel.ownerCol], fv, path); err != nil {
			return err
		}
	}
	return nil
}

func (c *loadCheck) field(rel *relation, p *planned, key val, fv reflect.Value, path string) error {
	var want []row
	if owner := &rel.owner.cols[rel.ownerCol]; !c.nullAsZero || owner.notnull || !owner.isZero(key) {
		for _, r := range c.st.related(rel, key) {
			if (p.deleted || rel.target.live(r)) && !slices.ContainsFunc(p.where, func(w loadWhere) bool { return w.ok(r) != yes }) {
				want = append(want, r)
			}
		}
	}
	var got []reflect.Value
	if rel.many() {
		if fv.IsNil() {
			return fmt.Errorf("%s is nil after a load", path)
		}
		for i := range fv.Len() {
			got = append(got, fv.Index(i))
		}
		if len(got) != len(want) {
			return fmt.Errorf("%s has %d rows, want %d\n%s", path, len(got), len(want), diffRows(want, c.rowsOf(rel, got)))
		}
	} else {
		if fv.Kind() == reflect.Pointer && !fv.IsNil() || fv.Kind() == reflect.Struct && !fv.IsZero() {
			got = append(got, fv)
		}
		if min(len(want), 1) != len(got) {
			return fmt.Errorf("%s has %d rows, want one of %d\n%s", path, len(got), len(want), diffRows(want, c.rowsOf(rel, got)))
		}
	}
	left := slices.Clone(want)
	var before row
	for i, g := range got {
		at := path
		if rel.many() {
			at = fmt.Sprintf("%s[%d]", path, i)
		}
		if g.Kind() == reflect.Pointer {
			if g.IsNil() {
				return fmt.Errorf("%s is nil", at)
			}
			g = g.Elem()
		}
		if was, ok := c.taken[g.Addr().Pointer()]; ok && g.Kind() == reflect.Struct && fv.Kind() != reflect.Struct {
			return fmt.Errorf("%s and %s are one struct", at, was)
		}
		c.taken[g.Addr().Pointer()] = at
		read := rel.target.load(g)
		j := slices.IndexFunc(left, func(w row) bool { return sameRow(rel.target.asRead(w), read) })
		if j < 0 {
			return fmt.Errorf("%s is no row that belongs there\n%s", at, diffRows(want, c.rowsOf(rel, got)))
		}
		if before != nil && compareBy(p.order, before, left[j]) > 0 {
			return fmt.Errorf("%s is out of order\n%s", at, diffRows(want, c.rowsOf(rel, got)))
		}
		before = left[j]
		if !rel.many() && slices.ContainsFunc(left, func(w row) bool { return compareBy(p.order, w, before) < 0 }) {
			return fmt.Errorf("%s isn't the first row of the order\n%s", at, diffRows(want, c.rowsOf(rel, got)))
		}
		left = slices.Delete(left, j, j+1)
		if seen := g.FieldByName("Seen"); seen.IsValid() && seen.Int() != 1 {
			return fmt.Errorf("%s: the AfterFind hook ran %d times", at, seen.Int())
		}
		if err := c.check(rel.target, g, p, at); err != nil {
			return err
		}
	}
	return nil
}

func (c *loadCheck) rowsOf(rel *relation, got []reflect.Value) []row {
	var out []row
	for _, g := range got {
		if g.Kind() == reflect.Pointer {
			if g.IsNil() {
				continue
			}
			g = g.Elem()
		}
		out = append(out, rel.target.load(g))
	}
	return out
}

// where makes a condition on the columns of s, whose rows go by the name of its table.
func (t *tape) where(s *schema, qualified bool) loadWhere {
	name := func(i int) string {
		if qualified || s.cols[i].name == "rank" { // a word of SQL that MySQL takes after a dot only
			return s.table + "." + s.cols[i].name
		}
		return s.cols[i].name
	}
	rank, qty, nam := s.col("rank"), s.col("qty"), s.col("name")
	n := int64(t.n(4))
	cmpTo := func(i int, op string) func(r row) truth {
		return func(r row) truth { return compareSQL(r[i], op, n) }
	}
	switch t.n(5) {
	case 1:
		return loadWhere{name(rank) + " > ?", []any{n}, cmpTo(rank, ">")}
	case 2:
		return loadWhere{name(rank) + " IS NULL OR " + name(qty) + " = ?", []any{n}, func(r row) truth {
			return max(truthOf(r[rank] == nil), compareSQL(r[qty], "=", n))
		}}
	case 3:
		return loadWhere{"NOT " + name(rank) + " = ?", []any{n}, func(r row) truth { return yes - compareSQL(r[rank], "=", n) }}
	case 4:
		list := relWords[:n]
		return loadWhere{name(nam) + " IN ?", []any{list}, func(r row) truth { return truthOf(slices.Contains(list, r[nam].(string))) }}
	}
	return loadWhere{name(qty) + " <= ?", []any{n}, cmpTo(qty, "<=")}
}

// compareSQL compares as SQL does, where NULL gives neither yes nor no.
func compareSQL(a val, op string, b val) truth {
	if a == nil || b == nil {
		return unknown
	}
	c := compareVals(a, b)
	switch op {
	case "=":
		return truthOf(c == 0)
	case "<>":
		return truthOf(c != 0)
	case "<":
		return truthOf(c < 0)
	case "<=":
		return truthOf(c <= 0)
	case ">":
		return truthOf(c > 0)
	}
	return truthOf(c >= 0)
}

// placed is the placement of NULLs that an order by c asks for: the one place of the models
// where a field that has no NULL is that of a nullable column, for which Postgres keeps its
// own order unless the term says one.
func placed(c colAt, nulls int) int {
	if nulls == 0 && c.src.table == "rel_desks" && c.column().name == "org_id" {
		return 1
	}
	return nulls
}

// order makes the terms of an order on the columns of s that all the models have.
func (t *tape) order(s *schema, most int) []orderBy {
	var out []orderBy
	for range t.n(most + 1) {
		o := orderBy{col: s.col(oneOf(t, "rank", "qty", "name")), desc: t.one(2), nulls: t.n(3)}
		if s.cols[o.col].name != "rank" && t.one(4) {
			o.raw, o.nulls = true, 0
		}
		if s.table == "rel_desks" && t.one(2) {
			o = orderBy{col: s.col("org_id"), desc: o.desc, nulls: 1 + t.n(2)} // see placed
		}
		if !slices.ContainsFunc(out, func(x orderBy) bool { return x.col == o.col }) { // SQL Server takes a column once
			out = append(out, o)
		}
	}
	return out
}

// paths makes the paths of a load from m.
func (t *tape) paths(m *relModel, most int) []loadPath {
	var out []loadPath
	for range 1 + t.n(most) {
		var p loadPath
		at := m
		if len(out) > 0 && t.one(2) { // on from another path
			prev := out[t.n(len(out))]
			p.rels = slices.Clone(prev.rels[:1+t.n(len(prev.rels))])
			at = p.rels[len(p.rels)-1].target
		}
		for n := 1 + t.n(3); n > 0 && len(p.rels) < 3; n-- {
			rel := at.rels[t.n(len(at.rels))]
			p.rels, at = append(p.rels, rel), rel.target
		}
		last := p.rels[len(p.rels)-1]
		for range t.n(3) {
			p.where = append(p.where, t.where(last.target.schema, last.link != nil || t.one(2)))
		}
		p.order = t.order(last.target.schema, 2)
		p.deleted = t.one(3)
		if slices.ContainsFunc(out, func(o loadPath) bool { return o.path() == p.path() }) {
			p.order = nil // the terms add up, and a column may come once
		}
		out = append(out, p)
	}
	return out
}

// loadStep loads relations on structs that the program has already.
func (r *relRunner) loadStep(ctx context.Context, sess liteorm.Session, t *tape) error {
	m := relModels[t.n(len(relModels))]
	style := t.n(5) // 0 LoadPath, 1 and 2 Preloader, 3 LoadOne, 4 Load
	paths := t.paths(m, map[bool]int{true: 3, false: 1}[style > 0 && style < 4])
	if style == 4 {
		paths[0].rels = paths[0].rels[:1]
		target := paths[0].rels[0].target
		paths[0].where, paths[0].order = nil, nil
		for range t.n(3) {
			paths[0].where = append(paths[0].where, t.where(target.schema, true))
		}
		paths[0].order = t.order(target.schema, 2)
	}
	stored := r.st.tables[m.table].rows
	var rows []row
	switch t.n(3) {
	case 0:
		rows = slices.Clone(stored)
	default:
		for range t.n(5) {
			if len(stored) > 0 {
				rows = append(rows, stored[t.n(len(stored))])
			}
		}
	}
	if style != 3 && t.one(12) { // more than one statement can bind, few of them in the table
		for i := range 700 + 100*t.n(14) {
			rows = append(rows, r.stranger(m, i))
		}
		rel := paths[0].rels[0]
		for _, x := range stored { // in the first statement and in the last
			if len(r.st.related(rel, x[rel.ownerCol])) > 0 || t.one(4) {
				rows = slices.Insert(rows, t.n(2)*len(rows), x)
			}
		}
	}
	parents := reflect.MakeSlice(reflect.SliceOf(m.typ), len(rows), len(rows))
	for i, x := range rows {
		m.store(parents.Index(i), m.asRead(x))
	}
	stale := len(rows) > 0 && t.one(4) // the parents were loaded before
	if stale {
		_ = m.preload(ctx, sess, parents, paths, false)
	}
	r.logf("%s: load %v on %d %s (style %d, again %t): %s", sessName(sess), paths, len(rows), m.typ.Name(), style, stale, showKeys(m, rows))
	var err error
	switch style {
	case 0:
		err = m.loadPath(ctx, sess, parents, paths[0])
	case 4:
		err = paths[0].rels[0].loadField(ctx, sess, parents, paths[0].options())
	default:
		err = m.preload(ctx, sess, parents, paths, style == 3)
	}
	if err != nil {
		return err
	}
	c := &loadCheck{st: r.st, nullAsZero: r.nullAsZero, taken: map[uintptr]string{}}
	plan := planOf(paths)
	if len(rows) == 0 {
		return nil
	}
	for i := range rows {
		if got := m.load(parents.Index(i)); !sameRow(m.asRead(rows[i]), got) {
			return fmt.Errorf("the load changed a parent: %s", showRow(got))
		}
		if err := c.check(m, parents.Index(i), plan, fmt.Sprintf("%s[%d]", m.typ.Name(), i)); err != nil {
			return err
		}
	}
	return nil
}

func showKeys(m *relModel, rows []row) string {
	var b strings.Builder
	for i, r := range rows {
		if i == 12 {
			b.WriteString(" …")
			break
		}
		for j, k := range m.keys {
			b.WriteString([]string{" ", "/"}[min(j, 1)] + showVal(r[k]))
		}
	}
	return b.String()
}

func sessName(sess liteorm.Session) string {
	if _, ok := sess.(*liteorm.Tx); ok {
		return "tx"
	}
	return "db"
}

// relView is a read by a repository with the relations of its rows.
type relView struct {
	how    int // 0 Find, 1 First, 2 Get, 3 GetMany, 4 FindInBatches
	scope  deleted
	where  []loadWhere
	order  []orderBy
	limit  int // -1 for none
	keys   []val
	batch  int
	paths  []loadPath
	goKeys []any
}

func (c relRepo[T]) find(ctx context.Context, sess liteorm.Session, v *relView) (reflect.Value, error) {
	repo := orm.NewRepo[T](sess)
	switch v.scope {
	case allRows:
		repo = repo.IncludeDeleted()
	case deletedRows:
		repo = repo.OnlyDeleted()
	}
	for _, w := range v.where {
		repo = repo.Where(w.sql, w.args...)
	}
	for _, o := range v.order {
		repo = repo.OrderBy(relOrder(c.m.schema, o, ""))
	}
	if v.limit >= 0 {
		repo = repo.Limit(v.limit)
	}
	for _, p := range v.paths {
		repo = repo.Preload(p.path(), p.options()...)
	}
	var out []T
	var err error
	one := func(x T, e error) {
		if e == nil {
			out = []T{x}
		}
		err = e
	}
	switch v.how {
	case 0:
		out, err = repo.Find(ctx)
	case 1:
		one(repo.First(ctx))
	case 2:
		one(repo.Get(ctx, v.goKeys...))
	case 3:
		out, err = repo.GetMany(ctx, v.goKeys...)
	case 4:
		err = repo.FindInBatches(ctx, v.batch, func(b []T) error { out = append(out, b...); return nil })
	}
	return reflect.ValueOf(out), err
}

// findStep reads rows by a repository, with their relations.
func (r *relRunner) findStep(ctx context.Context, sess liteorm.Session, t *tape) error {
	m := relModels[t.n(len(relModels))]
	v := &relView{how: t.n(5), limit: -1, batch: 1 + t.n(3)}
	if m.soft >= 0 {
		v.scope = oneOf(t, liveRows, liveRows, allRows, deletedRows)
	}
	for range t.n(2) {
		v.where = append(v.where, t.where(m.schema, t.one(2)))
	}
	v.paths = t.paths(m, 3)
	stored := r.st.tables[m.table].rows
	var want []row
	for _, x := range stored {
		if (v.scope == allRows || m.live(x) == (v.scope == liveRows)) && !slices.ContainsFunc(v.where, func(w loadWhere) bool { return w.ok(x) != yes }) {
			want = append(want, x)
		}
	}
	key := m.keys[0]
	var ids []row // a part for each key column
	id := func(x row) row {
		var out row
		for _, k := range m.keys {
			out = append(out, x[k])
		}
		return out
	}
	switch v.how {
	case 0, 1:
		v.order = t.order(m.schema, 2)
		if v.how == 0 && t.one(3) {
			v.limit = t.n(4)
		}
	case 2, 3:
		if v.how == 3 && t.one(2) || len(stored) == 0 {
			ids = append(ids, id(r.stranger(m, 0)))
		}
		for n := 1 + (v.how-2)*t.n(4); n > 0 && len(stored) > 0 && len(ids) < 4; n-- {
			ids = append(ids, id(stored[t.n(len(stored))]))
		}
		if v.how == 2 {
			ids = ids[:1]
		}
		want = slices.DeleteFunc(want, func(x row) bool {
			return !slices.ContainsFunc(ids, func(y row) bool { return slices.EqualFunc(y, id(x), sameKey) })
		})
	case 4:
		if len(m.keys) == 1 && m.cols[key].kind != kindInt && m.cols[key].kind != kindUint {
			v.how = 0 // the order of the others is the server's
			break
		}
		v.order = []orderBy{{col: key}}
	}
	for _, id := range ids {
		for i, k := range id {
			c := &m.cols[m.keys[i]]
			x := reflect.New(c.typ).Elem()
			toGo(c.kind, x, k)
			v.keys, v.goKeys = append(v.keys, k), append(v.goKeys, x.Interface())
		}
	}
	how := []string{"Find", "First", "Get", "GetMany", "FindInBatches"}[v.how]
	r.logf("%s: %s.%s scope %v where %v order %v limit %d keys %v batch %d preload %v", sessName(sess), m.typ.Name(), how, v.scope, v.where, v.order, v.limit, v.keys, v.batch, v.paths)
	order := v.order
	if v.how == 4 {
		v.order = nil
	}
	got, err := m.find(ctx, sess, v)
	if len(m.keys) > 1 && v.how >= 3 { // they go by a key of one column
		return expectClass(err, errRefused)
	}
	if v.how == 1 || v.how == 2 {
		if len(want) == 0 {
			if classify(err) != errNoRows {
				return fmt.Errorf("the error is %v, want ErrNoRows", err)
			}
			return nil
		}
		v.limit = 1
	}
	if err != nil {
		return err
	}
	rows := make([]row, got.Len())
	for i := range rows {
		rows[i] = m.load(got.Index(i))
	}
	keyed := make([]keyedRow, len(want))
	for i, w := range want {
		keyed[i] = keyedRow{out: m.asRead(w), sort: w}
	}
	if err := checkList(keyed, func(a, b row) int { return compareBy(order, a, b) }, 0, v.limit, rows); err != nil {
		return err
	}
	c := &loadCheck{st: r.st, nullAsZero: r.nullAsZero, taken: map[uintptr]string{}}
	for i := range rows {
		at := fmt.Sprintf("%s[%d]", m.typ.Name(), i)
		if seen := got.Index(i).FieldByName("Seen"); seen.IsValid() && seen.Int() != 1 {
			return fmt.Errorf("%s: the AfterFind hook ran %d times", at, seen.Int())
		}
		if err := c.check(m, got.Index(i), planOf(v.paths), at); err != nil {
			return err
		}
	}
	return nil
}

// keyedRow is a row of a result and what it is sorted by.
type keyedRow struct{ out, sort row }

// checkList checks the rows of a query that has an order, an offset and a limit, -1 for none.
// Rows that are equal to the order may come in any, and a page may have any of them.
func checkList(want []keyedRow, compare func(a, b row) int, offset, limit int, got []row) error {
	want = slices.Clone(want)
	slices.SortStableFunc(want, func(a, b keyedRow) int { return compare(a.sort, b.sort) })
	first := min(offset, len(want))
	last := len(want)
	if limit >= 0 {
		last = min(last, first+limit)
	}
	show := func() string {
		rows := make([]row, len(want))
		for i, w := range want {
			rows[i] = w.out
		}
		return diffRows(rows, got)
	}
	if len(got) != last-first {
		return fmt.Errorf("the result has %d rows, want %d of %d from %d\n%s", len(got), last-first, len(want), first, show())
	}
	for i := first; i < last; {
		// The rows that are equal to the one at i, some of which may be before or after the page.
		from, to := i, i+1
		for from > 0 && compare(want[from-1].sort, want[i].sort) == 0 {
			from--
		}
		for to < len(want) && compare(want[to].sort, want[i].sort) == 0 {
			to++
		}
		left := slices.Clone(want[from:to])
		for ; i < min(to, last); i++ {
			j := slices.IndexFunc(left, func(w keyedRow) bool { return sameRow(w.out, got[i-first]) })
			if j < 0 {
				return fmt.Errorf("row %d of the result is %s, which doesn't belong there\n%s", i-first, showRow(got[i-first]), show())
			}
			left = slices.Delete(left, j, j+1)
		}
	}
	return nil
}
