package random_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

// insertFrom is an INSERT of the rows of a query. The conflict columns, DoUpdate, the Set of
// the conflict and DoNothing are those of its operation.
type insertFrom struct {
	src    *source
	into   []give
	on     conflictOn
	filter *cond // on the existing row
	newer  *newer
}

type conflictOn int

const (
	noConflict  conflictOn = iota // no OnConflict
	onTarget                      // OnConflict with columns
	onAnyUnique                   // OnConflict without
)

// newer is the condition of an update that compares a column of the existing row with the
// proposed one.
type newer struct {
	col int
	op  string
}

// base is what the FROM of a source has.
type base int

const (
	ownTable     base = iota
	otherTable        // From, with a table that has the same columns
	commonTable       // WithCTE and From
	derivedTable      // FromSubquery
)

// source is the query that an insert reads its rows from.
type source struct {
	schema        *schema
	base          base
	other         *schema  // the table of otherTable
	inner         *op      // the query of commonTable and derivedTable
	clauses       []clause // conditions on the rows of the schema
	join          *join    // another table beside it
	group         int      // the column of GroupBy, or -1
	distinctOn    int      // the column of DistinctOn, which the order begins with, or -1
	having        int      // COUNT(*) is at least that, 0 for no Having
	setKind       string   // Union and so on, with arms
	arms          [][]clause
	distinct      bool
	order         []orderTerm
	limit, offset int // -1 for none
}

// join is a join of a table by the equality of two columns.
type join struct {
	schema  *schema
	left    bool
	derived bool // a JoinSub under the name "other", with the conditions sub
	sub     []clause
	col     int // of the source
	jcol    int
	args    bool // the columns are arguments of the condition
}

// give is an assignment of the insert.
type give struct {
	col     int
	how     string // see value
	val     val
	pointer bool // To of a pointer
	c       int  // the column of the source that the expression reads
	joined  bool // that is one of the joined table
	of      bool // it is named with its table
	noise   int  // which text that holds a ? but no parameter goes with the expression
}

// The expressions of give.how besides "to" and "null". The last ones are aggregates.
const (
	giveCol      = "?"
	giveAdd      = "? + ?"
	giveCoalesce = "COALESCE(?, ?)"
	giveAppend   = "append"
	giveCount    = "COUNT(*)"
	giveCountCol = "COUNT(?)"
	giveSum      = "SUM(?)"
	giveSumZero  = "COALESCE(SUM(?), ?)"
	giveMin      = "MIN(?)"
	giveMax      = "MAX(?)"
)

func (g *give) aggregate() bool {
	return slices.Contains([]string{giveCount, giveCountCol, giveSum, giveSumZero, giveMin, giveMax}, g.how)
}

// bindsCol tells whether the expression reads the column c.
func (g *give) bindsCol() bool { return g.how != "to" && g.how != "null" && g.how != giveCount }

func (g *give) bindsVal() bool {
	return g.how == "to" || g.how == giveAdd || g.how == giveCoalesce || g.how == giveAppend || g.how == giveSumZero
}

func (f *insertFrom) aggregates() bool {
	return slices.ContainsFunc(f.into, func(g give) bool { return g.aggregate() })
}

// rowsOf is the schema that the conditions of the source are written for.
func (s *source) rowsOf() *schema {
	// A column of the model's own table is one of the other table then, unless a join has
	// the name of the first in its text.
	joined := s.join != nil && s.join.derived && (s.join.schema == s.schema || slices.ContainsFunc(s.join.sub, func(c clause) bool { return c.cond.queries(s.schema) }))
	switch s.base {
	case otherTable:
		return s.schema.named(s.other.table, joined)
	case commonTable:
		return s.schema.named("picked", joined)
	case derivedTable:
		return s.schema.named("picked", true)
	}
	return s.schema
}

func (j *join) name() string {
	if j.derived {
		return "other"
	}
	return j.schema.table
}

func (s *source) paging() *op {
	return &op{schema: s.schema, order: s.order, limit: s.limit, offset: s.offset}
}

// rowsFrom builds the query.
func (m modelOf[T]) rowsFrom(sess liteorm.Session, src *source) (query.Subquery, string) {
	sel := fmt.Sprintf("query.Select[%s](db)", m.name())
	b, text := query.Select[T](sess), sel
	s := src.rowsOf()
	switch src.base {
	case otherTable:
		b, text = b.From(src.other.table), fmt.Sprintf("%s.From(%q)", text, src.other.table)
	case commonTable:
		inner, t := m.builder(sess, src.inner, src.inner.clauses, true)
		b, text = b.WithCTE("picked", inner).From("picked"), text+".WithCTE(\"picked\", "+t+").From(\"picked\")"
	case derivedTable:
		inner, t := m.builder(sess, src.inner, src.inner.clauses, true)
		b, text = query.FromSubquery[T](sess, "picked", inner), fmt.Sprintf("query.FromSubquery[%s](db, \"picked\", %s)", m.name(), t)
	}
	if j := src.join; j != nil {
		kind, kindText := query.InnerJoin, "query.InnerJoin"
		if j.left {
			kind, kindText = query.LeftJoin, "query.LeftJoin"
		}
		quote := func(name string) string { return string(sess.Dialect().QuoteIdent(nil, name)) }
		own, joined := &s.cols[j.col], &j.schema.cols[j.jcol]
		on, args, lits := quote(j.name())+"."+quote(joined.name)+" = "+quote(s.rowsName())+"."+quote(own.name), []any(nil), ""
		if j.args {
			on = "? = ?"
			args = []any{query.Col[any](joined.name).Of(j.name()).Unvalidated(), query.Col[any](own.name)}
			lits = fmt.Sprintf(", query.Col[any](%q).Of(%q).Unvalidated(), query.Col[any](%q)", joined.name, j.name(), own.name)
		}
		if j.derived {
			sub, t := models[j.schema.table].rowsFrom(sess, &source{schema: j.schema, clauses: j.sub, group: -1, distinctOn: -1, limit: -1, offset: -1})
			b, text = b.JoinSub(kind, j.name(), sub, on, args...), fmt.Sprintf("%s.JoinSub(%s, %q, %s, %s%s)", text, kindText, j.name(), t, quoteGo(on), lits)
		} else if j.left {
			b, text = b.LeftJoin(j.name(), on, args...), fmt.Sprintf("%s.LeftJoin(%q, %s%s)", text, j.name(), quoteGo(on), lits)
		} else {
			b, text = b.InnerJoin(j.name(), on, args...), fmt.Sprintf("%s.InnerJoin(%q, %s%s)", text, j.name(), quoteGo(on), lits)
		}
	}
	b, text = m.narrow(sess, b, text, s, src.clauses, src.join != nil)
	if src.group >= 0 {
		col, t := query.Col[any](s.cols[src.group].name), fmt.Sprintf("query.Col[any](%q)", s.cols[src.group].name)
		if src.join != nil {
			col, t = col.Of(s.ownName()), fmt.Sprintf("%s.Of(%q)", t, s.ownName())
		}
		b, text = b.GroupBy(col.Expr()), text+".GroupBy("+t+".Expr())"
		if src.having > 0 {
			b, text = b.Having("COUNT(*) >= ?", src.having), fmt.Sprintf("%s.Having(\"COUNT(*) >= ?\", %d)", text, src.having)
		}
	}
	for _, arm := range src.arms {
		other, t := m.builder(sess, src.paging(), arm, false)
		b, text = combine(b, other, src.setKind), text+"."+src.setKind+"("+t+")"
	}
	if src.distinct {
		b, text = b.Distinct(), text+".Distinct()"
	}
	if src.distinctOn >= 0 {
		name := s.cols[src.distinctOn].name
		b, text = b.DistinctOn(query.Col[any](name).Expr()), fmt.Sprintf("%s.DistinctOn(query.Col[any](%q).Expr())", text, name)
	}
	b, text = m.page(b, text, src.paging())
	return b, text
}

// column gives a column of the source as an argument of an expression.
func (s *source) column(g *give) (query.Column[any], string) {
	if g.joined {
		name := s.join.schema.cols[g.c].name
		return query.Col[any](name).Of(s.join.name()).Unvalidated(), fmt.Sprintf("query.Col[any](%q).Of(%q).Unvalidated()", name, s.join.name())
	}
	rows := s.rowsOf()
	col, text := query.Col[any](rows.cols[g.c].name), fmt.Sprintf("query.Col[any](%q)", rows.cols[g.c].name)
	if g.of {
		col, text = col.Of(rows.ownName()), fmt.Sprintf("%s.Of(%q)", text, rows.ownName())
	}
	return col, text
}

// give builds an assignment of the insert.
func (m modelOf[T]) give(sess liteorm.Session, src *source, g *give) (query.Assignment, string) {
	switch c := &m.s.cols[g.col]; c.kind {
	case kindInt:
		return giveTo[int64](m.s, sess, src, g)
	case kindUint:
		return giveTo[uint64](m.s, sess, src, g)
	case kindFloat:
		return giveTo[float64](m.s, sess, src, g)
	case kindString:
		return giveTo[string](m.s, sess, src, g)
	case kindBool:
		return giveTo[bool](m.s, sess, src, g)
	case kindTime:
		return giveTo[time.Time](m.s, sess, src, g)
	case kindBytes:
		return giveTo[[]byte](m.s, sess, src, g)
	default:
		if c.null {
			return giveTo[*Meta](m.s, sess, src, g)
		}
		return giveTo[Meta](m.s, sess, src, g)
	}
}

func giveTo[V any](s *schema, sess liteorm.Session, src *source, g *give) (query.Assignment, string) {
	if g.pointer && g.how == "to" {
		return giveAs[*V](s, sess, src, g)
	}
	return giveAs[V](s, sess, src, g)
}

func giveAs[V any](s *schema, sess liteorm.Session, src *source, g *give) (query.Assignment, string) {
	c, t := &s.cols[g.col], reflect.TypeFor[V]()
	col, text := query.Col[V](c.name), fmt.Sprintf("query.Col[%s](%q)", typeName(t), c.name)
	switch g.how {
	case "to":
		var v V
		toGo(c.kind, reflect.ValueOf(&v).Elem(), g.val)
		return col.To(v), text + ".To(" + goField(c.kind, t, g.val) + ")"
	case "null":
		return col.ToNull(), text + ".ToNull()"
	}
	var args []any
	var lits string
	if g.bindsCol() {
		from, t := src.column(g)
		args, lits = append(args, from), ", "+t
	}
	if g.bindsVal() {
		args, lits = append(args, arg(g.val)), lits+", "+goArg(g.val)
	}
	expr := g.how
	if expr == giveAppend {
		switch f := sess.Dialect().Features(); {
		case f.Has(dialect.FeatMerge):
			expr = "? + ?"
		case f.Has(dialect.FeatOnDuplicateKey):
			expr = "CONCAT(?, ?)"
		default:
			expr = "? || ?"
		}
	}
	switch g.noise {
	case 1:
		expr = "/* why? */ " + expr
	case 2:
		expr += " -- really?"
	case 3:
		expr = "CASE WHEN 'what''s ?' <> '' THEN " + expr + " END"
	}
	return col.ToExpr(expr, args...), text + ".ToExpr(" + quoteGo(expr) + lits + ")"
}

func (m modelOf[T]) runInsertFrom(ctx context.Context, sess liteorm.Session, o *op, out *outcome, list func([]T, error)) {
	f := o.from
	sub, text := models[f.src.schema.table].rowsFrom(sess, f.src)
	b := query.InsertFrom[T](sess, sub)
	out.code = fmt.Sprintf("query.InsertFrom[%s](db, %s)", m.name(), text)
	for i := range f.into {
		a, t := m.give(sess, f.src, &f.into[i])
		b, out.code = b.Set(a), out.code+".Set("+t+")"
	}
	if f.on != noConflict {
		oc, t := m.conflict(o)
		if f.filter != nil {
			p, pt := f.filter.predicate(m.s, sess, false)
			oc, t = oc.Filter(p), t+".Filter("+pt+")"
		}
		if n := f.newer; n != nil {
			col, cond := query.Col[any](m.s.cols[n.col].name), "? "+n.op+" ?"
			oc = oc.Filter(query.RawPredicate(cond, col, col.Proposed()))
			t += fmt.Sprintf(".Filter(query.RawPredicate(%q, query.Col[any](%q), query.Col[any](%[2]q).Proposed()))", cond, m.s.cols[n.col].name)
		}
		b, out.code = b.OnConflict(oc), out.code+".OnConflict("+t+")"
	}
	if o.verb == queryInsertFromReturning {
		out.code += ".Returning(ctx)"
		list(b.Returning(ctx))
		return
	}
	out.code += ".Exec(ctx)"
	out.n, out.err = b.Exec(ctx)
}

// The model in memory.

// sourceRow is a row of the source: one of its own, with one of the joined table, or those
// of a group.
type sourceRow struct {
	own, joined row
	members     []sourceRow
}

// proposal is a row that the insert proposes. Rows with one rank come in any order.
type proposal struct {
	vals row // of the assignments
	key  row // what the order of the source compares
	r    row // of the table
	rank int
}

// possible is an outcome that an operation may have, with the state it leaves.
type possible struct {
	want expectation
	next *state
}

// rows gives the rows of the source before its Distinct, order and limit, each with what an
// order compares.
func (st *state) sourceRows(f *insertFrom) (rows []sourceRow, refused bool) {
	src, s := f.src, f.src.schema
	var from []row
	switch src.base {
	case ownTable:
		from = st.tables[s.table].rows
	case otherTable:
		from = st.tables[src.other.table].rows
	default:
		from = page(st.sorted(st.pick(s, st.matching(src.inner, src.inner.clauses, false)), src.inner.order), src.inner.limit, src.inner.offset)
	}
	var own []row
	for _, r := range from {
		if st.inView(src.clauses, r) {
			own = append(own, r.clone())
		}
	}
	if len(src.arms) > 0 {
		e := st.setOperation(&op{schema: s, setKind: src.setKind, arms: src.arms, limit: -1, offset: -1}, own)
		if e.class != noError {
			return nil, true
		}
		own = e.rows
	}
	for _, r := range own {
		j := src.join
		if j == nil {
			rows = append(rows, sourceRow{own: r})
			continue
		}
		met := false
		for _, o := range st.tables[j.schema.table].rows {
			if (!j.derived || st.inView(j.sub, o)) && r[j.col] != nil && o[j.jcol] != nil && st.traits.compare(r[j.col], o[j.jcol]) == 0 {
				rows, met = append(rows, sourceRow{own: r, joined: o.clone()}), true
			}
		}
		if !met && j.left {
			rows = append(rows, sourceRow{own: r, joined: make(row, len(j.schema.cols))})
		}
	}
	if src.group < 0 {
		if f.aggregates() {
			rows = []sourceRow{{own: make(row, len(s.cols)), members: rows}}
		}
		return rows, false
	}
	var groups []sourceRow
	for _, r := range rows {
		k := r.own[src.group]
		i := slices.IndexFunc(groups, func(g sourceRow) bool { return st.traits.same(g.own[src.group], k) })
		if i < 0 {
			i = len(groups)
			key := make(row, len(s.cols))
			key[src.group] = k
			groups = append(groups, sourceRow{own: key})
		}
		groups[i].members = append(groups[i].members, r)
	}
	return slices.DeleteFunc(groups, func(g sourceRow) bool { return len(g.members) < src.having }), false
}

// same tells whether GROUP BY and DISTINCT take two values for one.
func (tr *traits) same(a, b val) bool {
	return (a == nil) == (b == nil) && (a == nil || tr.compare(a, b) == 0)
}

// value gives what an assignment gives for a row of the source.
func (st *state) value(g *give, r *sourceRow) val {
	of := func(r *sourceRow) val {
		if g.joined {
			return r.joined[g.c]
		}
		return r.own[g.c]
	}
	switch g.how {
	case "to":
		return g.val
	case "null":
		return nil
	case giveCol:
		return of(r)
	case giveAdd:
		return add(of(r), g.val, 1)
	case giveAppend:
		if v := of(r); v != nil {
			return v.(string) + g.val.(string)
		}
		return nil
	case giveCoalesce:
		if v := of(r); v != nil {
			return v
		}
		return g.val
	case giveCount:
		return int64(len(r.members))
	}
	vals := make([]val, len(r.members))
	for i := range r.members {
		vals[i] = of(&r.members[i])
	}
	sum, _, least, most, n := st.aggregates(vals)
	switch g.how {
	case giveCountCol:
		return n
	case giveSum:
		return sum
	case giveSumZero:
		if sum == nil {
			return g.val
		}
		return sum
	case giveMin:
		return least
	case giveMax:
		return most
	}
	panic("unknown expression " + g.how)
}

// proposals gives the rows that the insert proposes, in their order. It isn't sure when a
// limit cuts between rows that the order doesn't tell apart. With beside the order goes by
// those columns of the joined table, see ordersBeside.
func (st *state) proposals(o *op, beside []int) (out []proposal, refused, sure bool) {
	f, src, s := o.from, o.from.src, o.schema
	rows, refused := st.sourceRows(f)
	if refused {
		return nil, true, true
	}
	for i := range rows {
		p := proposal{key: rows[i].own, vals: make(row, len(f.into)), r: make(row, len(s.cols))}
		if len(beside) > 0 {
			p.key = p.key.clone()
			for _, c := range beside {
				p.key[c] = rows[i].joined[c]
			}
		}
		for c := range s.cols {
			if s.cols[c].auto {
				p.r[c] = pending{}
			} else {
				p.r[c] = s.cols[c].def
			}
		}
		for j := range f.into {
			g := &f.into[j]
			p.vals[j] = st.value(g, &rows[i])
			p.r[g.col] = p.vals[j]
			if p.vals[j] == nil && s.cols[g.col].auto && st.traits.nullIsNext {
				p.r[g.col] = pending{}
			}
		}
		if src.distinct && slices.ContainsFunc(out, func(o proposal) bool { return slices.EqualFunc(o.vals, p.vals, st.traits.same) }) {
			continue
		}
		out = append(out, p)
	}
	if len(src.order) > 0 {
		slices.SortStableFunc(out, func(a, b proposal) int { return st.traits.compareRows(src.order, a.key, b.key) })
		for i := 1; i < len(out); i++ {
			out[i].rank = out[i-1].rank
			if st.traits.compareRows(src.order, out[i-1].key, out[i].key) != 0 {
				out[i].rank++
			}
		}
	}
	sure = true
	if on := src.distinctOn; on >= 0 {
		var firsts []proposal
		for i, p := range out {
			if i > 0 && st.traits.same(out[i-1].key[on], p.key[on]) {
				first := &firsts[len(firsts)-1]
				sure = sure && (first.rank != p.rank || slices.EqualFunc(first.vals, p.vals, sameVal))
				continue
			}
			firsts = append(firsts, p)
		}
		out = firsts
	}
	from, to := 0, len(out)
	if src.offset > 0 {
		from = min(src.offset, to)
	}
	if src.limit >= 0 {
		to = min(from+src.limit, to)
	}
	for _, at := range []int{from, to} {
		if at == 0 || at == len(out) || from == to || out[at-1].rank != out[at].rank {
			continue
		}
		for i := range out {
			sure = sure && (out[i].rank != out[at].rank || slices.EqualFunc(out[i].vals, out[at].vals, sameVal))
		}
	}
	return out[from:to], false, sure
}

// tooMany is a number of rows that a source doesn't have here, so that the tables stay small.
const tooMany = 60

// insertsFrom gives the outcomes that an insert from a query may have, none when there are
// too many to tell: rows with one key are taken in the order of the source, and in any
// without one.
func (st *state) insertsFrom(o *op) []possible {
	if st.refusesInsertFrom(o) {
		return st.refused()
	}
	out := st.insertsProposed(o, nil)
	if beside := o.from.ordersBeside(); len(out) > 0 && st.traits.ordersBeside && len(beside) > 0 {
		more := st.insertsProposed(o, beside)
		if len(more) == 0 {
			return nil
		}
		out = append(out, more...)
	}
	return out
}

// refused is the outcome of an insert that is an error before anything runs.
func (st *state) refused() []possible {
	return []possible{{want: fail(errRefused, errUnfiltered), next: st.clone()}}
}

// ordersBeside gives the columns that meet a bug of MySQL 8.4 and 9.7. When a table is
// joined with a derived table of itself, and a column of that is selected but not the one of
// the same name beside it, an ORDER BY of the latter goes by the former.
func (f *insertFrom) ordersBeside() (cols []int) {
	j := f.src.join
	if j == nil || !j.derived || j.schema.table != f.src.schema.table {
		return nil
	}
	for _, t := range f.src.order {
		if slices.ContainsFunc(f.into, func(g give) bool { return g.how == giveCol && g.joined && g.c == t.col }) {
			cols = append(cols, t.col)
		}
	}
	return cols
}

// insertsProposed gives the outcomes of insertsFrom for one order of the source.
func (st *state) insertsProposed(o *op, beside []int) []possible {
	rows, refused, sure := st.proposals(o, beside)
	switch {
	case refused:
		return st.refused()
	case st.traits.nullKeys && slices.ContainsFunc(rows, func(p proposal) bool {
		return slices.ContainsFunc(o.schema.keys, func(k int) bool { return p.r[k] == nil })
	}):
		return nil // it stores the row, and nothing can read the table then
	case !sure || len(rows) > tooMany || len(rows)+len(st.tables[o.schema.table].rows) > 2*tooMany:
		return nil
	}
	orders := st.orders(o, rows, 120)
	var out []possible
	seen := map[string]bool{}
	for _, order := range orders {
		for _, others := range []bool{false, true} {
			next := st.clone()
			want, met := next.store(o, order, others)
			if want.skipped {
				return nil
			}
			if others && !met {
				continue
			}
			key := string(want.class) + showVal(want.n)
			for _, r := range append(next.tables[o.schema.table].rows, want.rows...) {
				key += showRow(r)
			}
			if !seen[key] {
				seen[key] = true
				if st.traits.losesMin && o.from.losesMin(o.schema) {
					want.alts = append(slices.Clone(want.alts), errEmptyTime)
				}
				out = append(out, possible{want, next})
			}
		}
	}
	return out
}

// losesMin tells whether the insert may meet a bug of MySQL 8.4 and 9.7: when a table is
// given a row of several aggregates over itself, the MIN or MAX of a DATETIME column with an
// index, as that of the soft delete, is an empty text, which a DATETIME column refuses.
func (f *insertFrom) losesMin(s *schema) bool {
	aggregates, lost := 0, false
	for i := range f.into {
		g := &f.into[i]
		if g.aggregate() {
			aggregates++
			lost = lost || (g.how == giveMin || g.how == giveMax) && !g.joined && g.c == s.soft
		}
	}
	return lost && aggregates > 1 && f.src.schema.table == s.table
}

// refusesInsertFrom tells whether the insert is an error before anything runs.
func (st *state) refusesInsertFrom(o *op) bool {
	s, f, feat := o.schema, o.from, st.traits.features
	if f.src.distinctOn >= 0 && !feat.Has(dialect.FeatDistinctOn) {
		return true
	}
	named := map[int]bool{}
	for i := range f.into {
		g := &f.into[i]
		c := &s.cols[g.col]
		if named[g.col] || c.auto && !c.omitzero || (g.how == "null" || g.how == "to" && g.val == nil) && (!c.null || c.notnull) {
			return true
		}
		named[g.col] = true
	}
	if o.verb == queryInsertFromReturning && !feat.Has(dialect.FeatReturning) && !feat.Has(dialect.FeatOutput) {
		return true
	}
	if f.on == noConflict {
		return false
	}
	if f.on == onAnyUnique {
		return !feat.Has(dialect.FeatInsertOnConflict)
	}
	if slices.ContainsFunc(o.target, func(c int) bool { return !named[c] }) {
		return true
	}
	if o.nothing {
		return false
	}
	if slices.ContainsFunc(o.update, func(c int) bool { return !named[c] }) || slices.ContainsFunc(o.sets, func(a assignment) bool { return a.how == "proposed" && !named[a.col] }) {
		return true
	}
	if len(o.update)+len(o.sets) == 0 && len(o.updatedByDefault()) == 0 {
		return true
	}
	if feat.Has(dialect.FeatSequentialSet) && readEachOther(o.sets) {
		return true
	}
	if f.newer != nil && !named[f.newer.col] || f.filter != nil && f.newer == nil && unfiltered([]clause{{cond: f.filter}}) {
		return true
	}
	return (f.filter != nil || f.newer != nil) && !feat.Has(dialect.FeatInsertOnConflict) && !feat.Has(dialect.FeatMerge)
}

// updatedByDefault gives the columns that a conflict updates without DoUpdate and Set.
func (o *op) updatedByDefault() []int {
	var out []int
	for _, g := range o.from.into {
		c := &o.schema.cols[g.col]
		if !slices.Contains(o.target, g.col) && !c.pk && !c.noUpdate && (!c.created || c.updated) {
			out = append(out, g.col)
		}
	}
	return out
}

// orders gives the orders in which the rows may come and that can make a difference, or nil
// when there are more than most. Rows make one when they meet each other or one row of the
// table.
func (st *state) orders(o *op, rows []proposal, most int) [][]proposal {
	t := st.tables[o.schema.table]
	part := make([]int, len(rows))
	hits := make([]map[int]int, len(rows))
	for i := range rows {
		part[i] = i
		hits[i] = t.conflicts(st.traits, rows[i].r, -1)
	}
	changesKeys := slices.ContainsFunc(append(append(slices.Clone(o.update), o.updatedByDefault()...), columnsOfSets(o.sets)...), o.schema.unique) && o.from.on == onTarget && !o.nothing
	meets := func(i, j int) bool {
		for _, a := range hits[i] {
			for _, b := range hits[j] {
				if a == b {
					return true
				}
			}
		}
		pair := &table{s: o.schema, rows: []row{rows[i].r}}
		return changesKeys && len(hits[i])+len(hits[j]) > 0 || len(pair.conflicts(st.traits, rows[j].r, -1)) > 0
	}
	for i := range rows {
		for j := range i {
			if part[i] != part[j] && meets(i, j) {
				old := part[i]
				for k := range part {
					if part[k] == old {
						part[k] = part[j]
					}
				}
			}
		}
	}
	type place struct{ part, rank int }
	places := map[place][]int{}
	var keys []place
	for i := range rows {
		k := place{part[i], rows[i].rank}
		if places[k] == nil {
			keys = append(keys, k)
		}
		places[k] = append(places[k], i)
	}
	total := 1
	for _, at := range places {
		for n := 2; n <= len(at); n++ {
			if total *= n; total > most {
				return nil
			}
		}
	}
	out := [][]proposal{rows}
	for _, k := range keys {
		at := places[k]
		if len(at) < 2 {
			continue
		}
		var more [][]proposal
		for _, base := range out {
			permute(len(at), func(p []int) {
				next := slices.Clone(base)
				for i, j := range p {
					next[at[i]] = base[at[j]]
				}
				more = append(more, next)
			})
		}
		out = more
	}
	return out
}

func columnsOfSets(sets []assignment) []int {
	out := make([]int, len(sets))
	for i, a := range sets {
		out[i] = a.col
	}
	return out
}

// permute calls f with each order of the first n numbers, the given one first.
func permute(n int, f func(p []int)) {
	p := make([]int, 0, n)
	var next func()
	next = func() {
		if len(p) == n {
			f(p)
			return
		}
		for i := range n {
			if !slices.Contains(p, i) {
				p = append(p, i)
				next()
				p = p[:len(p)-1]
			}
		}
	}
	next()
}

// updated gives an existing row after its update with the values that p proposes, and
// whether the conditions let it happen.
func (st *state) updated(o *op, old, p row) (row, bool) {
	f := o.from
	if f.filter != nil && st.eval(f.filter, old) != yes {
		return nil, false
	}
	if n := f.newer; n != nil && (old[n.col] == nil || p[n.col] == nil || !holds(n.op, st.traits.compare(old[n.col], p[n.col]))) {
		return nil, false
	}
	update := o.update
	if len(update)+len(o.sets) == 0 {
		update = o.updatedByDefault()
	}
	fresh := old.clone()
	for _, c := range update {
		fresh[c] = p[c]
	}
	for _, a := range o.sets {
		if a.how == "proposed" {
			fresh[a.col] = add(old[a.col], p[a.col], 1)
			continue
		}
		fresh[a.col] = assigned(a, old)
	}
	return fresh, true
}

// store inserts the rows in their order, or all at once where the statement is a MERGE. When
// a row meets its conflict target and another unique key as well, others says that the
// other key counts, and met that there was such a row.
func (st *state) store(o *op, rows []proposal, others bool) (e expectation, met bool) {
	s, f := o.schema, o.from
	t := st.tables[s.table]
	var errs []errClass
	broken := func(r row) bool {
		for i, v := range r {
			if v == nil && s.cols[i].notnull {
				errs = append(errs, errNotNull)
				return true
			}
		}
		return false
	}
	target := -1
	if f.on == onTarget {
		target = st.targetKey(o)
	}
	var n int64
	var returned []row
	twice := false // a row counts more than once
	put := func(at int, r row) {
		if at == len(t.rows) {
			t.rows = append(t.rows, r)
		} else {
			t.rows[at] = r
		}
		n++
		returned = append(returned, r.clone())
	}
	if st.traits.features.Has(dialect.FeatMerge) && f.on != noConflict {
		before := &table{s: s, rows: slices.Clone(t.rows)}
		changed := map[int]bool{}
		var given []int // rows of the source that no row of the table meets
		for i, p := range rows {
			at, found := before.conflicts(st.traits, p.r, -1)[target]
			switch {
			case found && o.nothing:
			case found:
				fresh, ok := st.updated(o, before.rows[at], p.r)
				if !ok {
					continue
				}
				if changed[at] {
					errs = append(errs, errTwice)
				}
				changed[at] = true
				broken(fresh)
				put(at, fresh)
			case o.nothing && slices.ContainsFunc(given, func(j int) bool {
				one := &table{s: s, rows: []row{rows[j].r}}
				_, same := one.conflicts(st.traits, p.r, -1)[target]
				return same
			}):
			default:
				given = append(given, i)
				broken(p.r)
				changed[len(t.rows)] = true
				put(len(t.rows), p.r.clone())
			}
		}
		for at := range changed {
			if len(t.conflicts(st.traits, t.rows[at], at)) > 0 {
				errs = append(errs, errUnique)
			}
		}
	} else {
		touched := map[int]bool{}
		for _, p := range rows {
			if broken(p.r) {
				continue
			}
			hits := t.conflicts(st.traits, p.r, -1)
			at, found := hits[target]
			switch {
			case f.on == noConflict:
			case f.on == onAnyUnique, st.traits.anyConflict:
				for u := range s.uniques { // the primary key counts first
					if at, found = hits[u]; found {
						break
					}
				}
				hits = nil
			case found && len(hits) > 1:
				if met = true; !others {
					hits = nil
				}
			case found:
				hits = nil
			}
			switch {
			case len(hits) > 0:
				errs = append(errs, errUnique)
			case !found:
				touched[len(t.rows)] = true
				put(len(t.rows), p.r.clone())
			case o.nothing || f.on == onAnyUnique:
			case touched[at] && st.traits.updatesOnce:
				errs = append(errs, errTwice)
			default:
				if a := s.auto(); a >= 0 && t.rows[at][a] == (pending{}) && f.filter.reads(a) {
					return expectation{outcome: outcome{skipped: true}}, met // on a key of this statement
				}
				fresh, ok := st.updated(o, t.rows[at], p.r)
				if !ok {
					continue
				}
				if broken(fresh) {
					continue
				}
				if len(t.conflicts(st.traits, fresh, at)) > 0 {
					errs = append(errs, errUnique)
					continue
				}
				twice = twice || touched[at]
				touched[at] = true
				put(at, fresh)
			}
		}
	}
	if len(errs) > 0 {
		return fail(errs[0], errs[1:]...), met
	}
	if st.traits.anyConflict && slices.ContainsFunc(s.cols, func(c column) bool {
		return c.notnull && !c.auto && !c.hasDef && !slices.ContainsFunc(f.into, func(g give) bool { return s.cols[g.col].name == c.name })
	}) {
		e.alts = []errClass{errNotNull} // MySQL looks for the columns before it has a row
	}
	if o.verb == queryInsertFromReturning {
		e.rows, e.loose, e.stored, e.table = returned, true, !twice, s.table
		if e.rows == nil {
			e.rows = []row{}
		}
		return e, met
	}
	e.n = n
	return e, met
}

// The generator.

// gives tells whether the values of a column of from, a source, fit into the column i of s.
func (s *schema) takes(i int, from *schema, c int) bool {
	dst, src := &s.cols[i], &from.cols[c]
	if dst.kind != src.kind {
		return false
	}
	edge := from.typ == reflect.TypeFor[Edge]()
	number := func() bool { return !edge || src.pk && src.kind == kindInt }
	bits := func(c *column) int { return numberType(c).Bits() }
	switch dst.kind {
	case kindInt:
		if s.small(i) || dst.pk {
			return number()
		}
		return bits(dst) == 64 || edge && bits(dst) >= bits(src)
	case kindUint:
		return bits(dst) >= bits(src)
	case kindFloat:
		if s.small(i) {
			return number()
		}
		return bits(dst) == 64 || edge && bits(src) == 32
	case kindString:
		return !edge || s.typ == from.typ
	}
	return true
}

// few makes the conditions of a source, mostly none, so that some rows are left.
func (g *generator) few(s *schema) []clause { return g.clauses(s, g.weighted(6, 3, 1)) }

func (g *generator) source(target *schema) *source {
	src := &source{schema: pickOne(g, modelList...).describe(), group: -1, distinctOn: -1, limit: -1, offset: -1}
	if g.chance(30) {
		src.schema = target
	}
	s := src.schema
	src.clauses = g.few(s)
	src.base = base(g.weighted(10, 0, 3, 3))
	tag, archive := models["rnd_tags"].describe(), models["rnd_archive"].describe()
	if other := map[*schema]*schema{tag: archive, archive: tag}[s]; other != nil && g.chance(25) {
		src.base, src.other = otherTable, other
	}
	if src.base == commonTable || src.base == derivedTable {
		src.inner = &op{schema: s, clauses: g.few(s), limit: -1, offset: -1}
		if g.chance(25) {
			src.inner.order, src.inner.limit = g.order(s), g.IntN(8)
		}
	}
	switch g.weighted(8, 4, 3, 1, 3) {
	case 1:
		src.join = g.join(src)
	case 2:
		if g.chance(30) {
			src.join = g.join(src)
		}
		src.group = pickOne(g, s.pickCols(func(i int, c *column) bool {
			return c.kind == kindInt || c.kind == kindString || c.kind == kindBool || c.kind == kindTime
		})...)
		src.having = g.IntN(3)
	case 3:
		src.group = -2 // aggregates over all the rows
	case 4:
		src.setKind = pickOne(g, "Union", "UnionAll", "Intersect", "Except")
		for range 1 + g.IntN(2) {
			src.arms = append(src.arms, g.few(s))
		}
		if src.setKind == "Intersect" || src.setKind == "Except" {
			src.arms = src.arms[:1]
		}
	}
	src.distinct = src.group == -1 && g.chance(20)
	if src.group == -1 && src.join == nil && !src.distinct && g.chance(8) {
		src.distinctOn = pickOne(g, s.pickCols(func(i int, c *column) bool { return !c.pk && c.kind != kindJSON && c.kind != kindBytes })...)
	}
	// A correlated subquery on a table that the source reads under another name, or beside
	// its own, can't tell the two apart.
	reads := func(inner *schema) bool {
		return inner == s || inner == src.other || src.join != nil && !src.join.derived && inner == src.join.schema
	}
	for _, c := range src.clauses {
		c.cond.uncorrelate(reads)
	}
	return src
}

// uncorrelate replaces the EXISTS on the tables that reads names by an IN.
func (c *cond) uncorrelate(reads func(inner *schema) bool) {
	if c.kind == condExists && reads(c.inner) {
		c.kind = condSub
	}
	for _, s := range c.subs {
		s.uncorrelate(reads)
	}
}

func (g *generator) join(src *source) *join {
	j := &join{schema: pickOne(g, modelList...).describe(), left: g.chance(40), derived: g.chance(30), args: g.chance(50)}
	if j.schema == src.schema || j.schema == src.other {
		j.derived = true
	}
	if j.derived {
		j.sub = g.few(j.schema)
	}
	kind := pickOne(g, kindInt, kindInt, kindInt, kindBool, kindString)
	cols := func(s *schema) []int {
		return s.pickCols(func(i int, c *column) bool { return c.kind == kind && (kind != kindInt || numberType(c).Bits() == 64) })
	}
	if len(cols(src.schema)) == 0 || len(cols(j.schema)) == 0 {
		kind = kindString
	}
	j.col, j.jcol = pickOne(g, cols(src.schema)...), pickOne(g, cols(j.schema)...)
	return j
}

// newKey makes the assignment of the column i of s, one of its key, with values that differ
// from row to row and from those there are, or false.
func (g *generator) newKey(s *schema, i int, src *source) (give, bool) {
	c, from := &s.cols[i], src.schema
	out := give{col: i, how: giveAppend}
	at := slices.IndexFunc(s.keys, func(k int) bool { return k == i })
	cols := from.pickCols(func(j int, o *column) bool {
		return o.notnull && o.kind == c.kind && s.takes(i, from, j) && (o.pk || from.unique(j))
	})
	if src.group != -1 || at >= len(cols) {
		return out, false
	}
	out.c = cols[at]
	switch {
	case c.kind == kindString:
		g.serial++
		out.val = "+" + string(rune('a'+g.serial%26)) + string(rune('a'+g.serial/26%26))
	case at == 0:
		g.serial++
		out.how, out.val = giveAdd, int64(100*g.serial)
	default:
		out.how = giveCol
	}
	return out, true
}

// give makes the assignment of the column i of s.
func (g *generator) give(s *schema, i int, src *source) give {
	c := &s.cols[i]
	out := give{col: i, how: "to", val: g.cell(s, i), of: g.chance(20)}
	if c.created || c.updated || c.auto {
		out.val = g.value(s, i)
	}
	if c.auto && c.omitzero {
		out.val = g.farKey()
	}
	if g.chance(20) {
		out.val = valueRef{g.IntN(1000), i}
	}
	grouped := src.group != -1
	expr := 75
	if s.unique(i) || slices.Contains(s.keys, i) {
		expr = 85
	}
	from := func(joined, notnull bool, ok func(from *schema, c int) bool) []int {
		o := src.schema
		if joined {
			o = src.join.schema
		}
		return o.pickCols(func(j int, sc *column) bool {
			return (!notnull || sc.notnull && (!joined || !src.join.left)) && ok(o, j)
		})
	}
	pick := func(hows []string, ok func(from *schema, c int) bool) bool {
		joined := src.join != nil && g.chance(40)
		cols := from(joined, c.notnull && !c.auto && g.chance(93), ok)
		if len(cols) == 0 {
			return false
		}
		out.c, out.joined = pickOne(g, cols...), joined
		if same := slices.IndexFunc(src.schema.cols, func(o column) bool { return o.name == c.name }); !joined && g.chance(40) && slices.Contains(cols, same) {
			out.c = same
		}
		out.how = pickOne(g, hows...)
		return true
	}
	fits := func(from *schema, j int) bool { return s.takes(i, from, j) }
	number := s.small(i) || c.pk && c.kind == kindInt
	done := false
	if g.chance(expr) && (!c.auto || !c.omitzero) {
		switch {
		case grouped:
			switch g.weighted(3, 6) {
			case 0:
				if src.group >= 0 && fits(src.schema, src.group) && (!c.notnull || src.schema.cols[src.group].notnull || g.chance(10)) {
					out.how, out.c, done = giveCol, src.group, true
				}
			case 1:
				if c.kind == kindInt && numberType(c).Bits() == 64 && !c.auto && g.chance(40) {
					out.how, done = giveCount, true
					if g.chance(50) {
						done = pick([]string{giveCountCol}, func(*schema, int) bool { return true })
					}
				} else if number {
					done = pick([]string{giveSum, giveSumZero, giveMin, giveMax}, fits)
					if done && c.notnull && out.how != giveSumZero && src.group == -2 && g.chance(80) {
						out.how = giveSumZero // there may be no row
					}
				} else if c.kind != kindJSON && c.kind != kindBytes && c.kind != kindBool {
					done = pick([]string{giveMin, giveMax}, fits)
				}
			}
		case c.notnull && g.chance(20) && c.kind != kindJSON:
			done = pick([]string{giveCoalesce}, func(from *schema, j int) bool {
				return fits(from, j) && !from.cols[j].notnull && (c.kind != kindInt && c.kind != kindUint || numberType(c) == numberType(&from.cols[j])) // a server may give the value the type of the column
			})
		}
		if !done && !grouped {
			hows := []string{giveCol, giveCol}
			if number {
				hows = append(hows, giveAdd)
			}
			if c.kind == kindString && s.typ != reflect.TypeFor[Edge]() {
				hows = append(hows, giveAppend)
			}
			done = pick(hows, fits)
		}
	}
	if c.auto && c.omitzero && !grouped {
		switch {
		case src.schema == s && g.chance(50):
			out.how, out.c, done = giveCol, i, true
		case g.chance(60):
			null := g.chance(40) // which some backends replace by the next number
			small := func(from *schema, j int) bool { return from != s && from.cols[j].kind == kindInt && from.small(j) }
			done = null && pick([]string{giveAdd}, func(from *schema, j int) bool { return small(from, j) && !from.cols[j].notnull }) ||
				pick([]string{giveAdd}, small)
		}
		if out.how == giveAdd {
			out.val = g.farKey()
			return out
		}
	}
	switch out.how {
	case giveAdd, giveCoalesce:
		out.val = g.value(s, i)
	case giveSumZero:
		out.val = (&column{kind: c.kind, typ: reflect.TypeFor[string]()}).zero()
	case giveAppend:
		g.serial++
		out.val = "+" + string(rune('a'+g.serial%26))
	}
	if done {
		if g.chance(12) {
			out.noise = 1 + g.IntN(3)
		}
		return out
	}
	out.joined = false
	if out.val == nil || c.null && g.chance(10) {
		out.how, out.val = "null", nil
	}
	out.pointer = c.kind != kindJSON && c.kind != kindBytes && g.chance(25)
	return out
}

// insertFrom makes an insert from a query into the table of o.
func (g *generator) insertFrom(o *op) {
	s := o.schema
	f := &insertFrom{src: g.source(s)}
	o.from = f
	var keys []uniqueKey
	for _, u := range s.uniques {
		if c := &s.cols[u.cols[0]]; !u.primary || !c.auto || c.omitzero {
			keys = append(keys, u)
		}
	}
	switch f.on = conflictOn(g.weighted(30, 60, 10)); {
	case f.on == onTarget && len(keys) == 0:
		f.on = noConflict
	case f.on == onTarget:
		o.target = pickOne(g, keys...).cols
	case f.on == onAnyUnique:
		o.nothing = true
	}
	fresh := g.chance(60)
	for _, i := range g.Perm(len(s.cols)) {
		c := &s.cols[i]
		percent := 65
		switch {
		case c.auto && !c.omitzero:
			percent = 1
		case slices.Contains(o.target, i):
			percent = 98
		case c.auto:
			percent = 35
		case c.notnull && !c.hasDef:
			percent = 98
		}
		if g.chance(percent) {
			a := g.give(s, i, f.src)
			if c.pk && !c.auto && !slices.Contains(o.target, i) && fresh {
				if key, ok := g.newKey(s, i, f.src); ok {
					a = key
				}
			}
			f.into = append(f.into, a)
		}
	}
	if len(f.into) == 0 {
		f.into = append(f.into, g.give(s, s.pickCols(func(i int, c *column) bool { return !c.auto })[0], f.src))
	}
	if g.chance(1) {
		f.into = append(f.into, f.into[0])
	}
	g.pageSource(f)
	if f.on != onTarget {
		return
	}
	named := func(i int) bool { return slices.ContainsFunc(f.into, func(g give) bool { return g.col == i }) }
	cols := s.pickCols(func(i int, c *column) bool {
		return !c.pk && !c.noUpdate && !slices.Contains(o.target, i) && (named(i) || g.chance(2))
	})
	form := g.weighted(8, 3, 3, 3, 2)
	if form == 0 {
		o.nothing = true
		return
	}
	if (form == 2 || form == 4) && len(cols) > 0 {
		o.update = g.subset(cols)
	}
	if form == 3 || form == 4 {
		o.sets = slices.DeleteFunc(g.assignments(s, true), func(a assignment) bool {
			return slices.Contains(o.target, a.col) || slices.Contains(o.update, a.col) || a.how == "proposed" && !named(a.col) && !g.chance(3)
		})
	}
	if g.chance(20) {
		for range 20 {
			if c := g.cond(s, 1, false); !c.hasRaw() && !c.queries(s) {
				f.filter = c
				break
			}
		}
	}
	if g.chance(20) {
		if cols := s.pickCols(func(i int, c *column) bool { return c.kind != kindJSON && c.kind != kindBytes && named(i) }); len(cols) > 0 {
			f.newer = &newer{col: pickOne(g, cols...), op: pickOne(g, "<", "<>", ">=", "=")}
			if s.cols[f.newer.col].kind == kindBool {
				f.newer.op = "<>"
			}
		}
	}
}

// pageSource gives the source an order and a limit.
func (g *generator) pageSource(f *insertFrom) {
	src := f.src
	limit := 40
	switch {
	case src.distinctOn >= 0:
		src.order = slices.DeleteFunc(g.order(src.schema), func(t orderTerm) bool { return t.col == src.distinctOn })
		src.order = slices.Insert(src.order, 0, orderTerm{col: src.distinctOn, desc: g.chance(50)})
	case src.group == -2 && f.aggregates() || g.chance(40):
		return
	case src.group >= 0:
		src.order = []orderTerm{{col: src.group, desc: g.chance(50), nulls: g.weighted(3, 1, 1)}}
	case src.distinct:
		// The order can only have what is selected.
		for _, i := range f.into {
			if i.how != giveCol || i.joined || i.noise == 3 {
				continue
			}
			if c := &src.schema.cols[i.c]; c.kind != kindJSON && c.kind != kindBytes && !slices.ContainsFunc(src.order, func(t orderTerm) bool { return t.col == i.c }) {
				src.order = append(src.order, orderTerm{col: i.c, desc: g.chance(50)})
			}
		}
		if len(src.order) == 0 {
			return
		}
	default:
		src.order = g.order(src.schema)
	}
	if src.join != nil {
		limit = 20
	}
	if g.chance(limit) {
		src.limit = g.IntN(8)
	}
	if g.chance(limit / 2) {
		src.offset = g.IntN(3)
	}
}

// reads tells whether c is on the column i.
func (c *cond) reads(i int) bool {
	return c != nil && (c.col == i || c.kind == condCols && c.col2 == i || slices.ContainsFunc(c.subs, func(s *cond) bool { return s.reads(i) }))
}

func (c *cond) hasRaw() bool {
	return c != nil && (c.raw || c.icond.hasRaw() || slices.ContainsFunc(c.subs, (*cond).hasRaw))
}

// resolveFrom gives f with the values that its references stand for now.
func (st *state) resolveFrom(f *insertFrom, target *schema, cell func(v val, s *schema, i int) val) *insertFrom {
	if f == nil {
		return nil
	}
	clauses := func(s *schema, in []clause) []clause {
		out := make([]clause, len(in))
		for i, c := range in {
			out[i] = clause{c.kind, st.resolve(c.cond, s)}
		}
		return out
	}
	out, src := *f, *f.src
	out.src = &src
	src.clauses = clauses(src.schema, src.clauses)
	src.arms = slices.Clone(src.arms)
	for i, a := range src.arms {
		src.arms[i] = clauses(src.schema, a)
	}
	if src.inner != nil {
		inner := *src.inner
		inner.clauses = clauses(src.schema, inner.clauses)
		src.inner = &inner
	}
	if src.join != nil {
		j := *src.join
		j.sub = clauses(j.schema, j.sub)
		src.join = &j
	}
	out.into = slices.Clone(f.into)
	for i := range out.into {
		g := &out.into[i]
		g.val = cell(g.val, target, g.col)
		if g.val == nil && g.how == "to" {
			g.how, g.pointer = "null", false
		}
	}
	out.filter = st.resolve(f.filter, target)
	return &out
}

// conds calls f with each group of conditions and the schema of its columns.
func (f *insertFrom) conds(target *schema, yield func(s *schema, list []clause)) {
	yield(f.src.schema, f.src.clauses)
	for _, a := range f.src.arms {
		yield(f.src.schema, a)
	}
	if f.src.inner != nil {
		yield(f.src.schema, f.src.inner.clauses)
	}
	if f.src.join != nil {
		yield(f.src.join.schema, f.src.join.sub)
	}
	if f.filter != nil {
		yield(target, []clause{{cond: f.filter}})
	}
}

// simpler gives versions of the insert with one thing less.
func (f *insertFrom) simpler(target *schema) []*insertFrom {
	var out []*insertFrom
	add := func(change func(f *insertFrom, src *source)) {
		c, src := *f, *f.src
		c.src = &src
		change(&c, &src)
		out = append(out, &c)
	}
	fewer := func(list []clause, set func(f *insertFrom, src *source, list []clause)) {
		for i := range list {
			add(func(f *insertFrom, src *source) { set(f, src, without(list, i)) })
			for _, s := range list[i].cond.simpler() {
				add(func(f *insertFrom, src *source) {
					l := slices.Clone(list)
					l[i].cond = s
					set(f, src, l)
				})
			}
		}
	}
	src := f.src
	if f.filter != nil {
		add(func(f *insertFrom, _ *source) { f.filter = nil })
		for _, s := range f.filter.simpler() {
			add(func(f *insertFrom, _ *source) { f.filter = s })
		}
	}
	if f.newer != nil {
		add(func(f *insertFrom, _ *source) { f.newer = nil })
	}
	if src.base != ownTable {
		add(func(_ *insertFrom, src *source) { src.base, src.inner, src.other = ownTable, nil, nil })
	}
	if src.inner != nil {
		fewer(src.inner.clauses, func(_ *insertFrom, src *source, l []clause) { c := *src.inner; c.clauses = l; src.inner = &c })
		if src.inner.limit >= 0 {
			add(func(_ *insertFrom, src *source) { c := *src.inner; c.order, c.limit = nil, -1; src.inner = &c })
		}
	}
	fewer(src.clauses, func(_ *insertFrom, src *source, l []clause) { src.clauses = l })
	if j := src.join; j != nil {
		if !slices.ContainsFunc(f.into, func(g give) bool { return g.joined }) {
			add(func(_ *insertFrom, src *source) { src.join = nil })
		}
		if j.left {
			add(func(_ *insertFrom, src *source) { c := *j; c.left = false; src.join = &c })
		}
		fewer(j.sub, func(_ *insertFrom, src *source, l []clause) { c := *j; c.sub = l; src.join = &c })
	}
	if src.having > 0 {
		add(func(_ *insertFrom, src *source) { src.having = 0 })
	}
	for i, arm := range src.arms {
		add(func(_ *insertFrom, src *source) { src.arms = without(f.src.arms, i) })
		fewer(arm, func(_ *insertFrom, src *source, l []clause) { src.arms = slices.Clone(f.src.arms); src.arms[i] = l })
	}
	if src.distinct {
		add(func(_ *insertFrom, src *source) { src.distinct = false })
	}
	if src.distinctOn >= 0 {
		add(func(_ *insertFrom, src *source) { src.distinctOn = -1 })
	}
	if len(src.order) > 0 && src.limit < 0 && src.offset < 0 && src.distinctOn < 0 {
		add(func(_ *insertFrom, src *source) { src.order = nil })
	}
	for i := range src.order {
		add(func(_ *insertFrom, src *source) { src.order = without(f.src.order, i) })
	}
	if src.limit >= 0 {
		add(func(_ *insertFrom, src *source) { src.limit = -1 })
	}
	if src.offset >= 0 {
		add(func(_ *insertFrom, src *source) { src.offset = -1 })
	}
	for i, g := range f.into {
		if src.distinct && !g.joined && g.how == giveCol && slices.ContainsFunc(src.order, func(t orderTerm) bool { return t.col == g.c }) {
			continue // the order of a DISTINCT needs it
		}
		if len(f.into) > 1 {
			add(func(c *insertFrom, _ *source) { c.into = without(f.into, i) })
		}
		c := &target.cols[f.into[i].col]
		change := func(g give) {
			add(func(c *insertFrom, _ *source) { c.into = slices.Clone(f.into); c.into[i] = g })
		}
		if g.how != "to" && g.how != "null" {
			change(give{col: g.col, how: "to", val: (&column{kind: c.kind, typ: c.typ}).zero()})
		}
		if g.pointer || g.of || g.noise != 0 {
			g.pointer, g.of, g.noise = false, false, 0
			change(g)
		}
	}
	return out
}
