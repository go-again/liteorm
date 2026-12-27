package random_test

import (
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// generator makes the operations of one seed.
type generator struct {
	*rand.Rand
	serial int
}

func newGenerator(seed uint64) *generator {
	return &generator{Rand: rand.New(rand.NewPCG(seed, 0x11fe0))}
}

func (g *generator) chance(percent int) bool { return g.IntN(100) < percent }

// farKey is a key that no other operation gives, and that the numbers which the database
// assigns don't reach, not even after thousands of programs.
func (g *generator) farKey() int64 {
	g.serial++
	return int64(1_000_000 * g.serial)
}

func pickOne[T any](g *generator, list ...T) T { return list[g.IntN(len(list))] }

// weighted picks an index by its weight.
func (g *generator) weighted(weights ...int) int {
	total := 0
	for _, w := range weights {
		total += w
	}
	n := g.IntN(total)
	for i, w := range weights {
		if n < w {
			return i
		}
		n -= w
	}
	panic("unreachable")
}

var words = []string{
	"", "a", "b", "ab", "abc", "B", "Zz", "none", "a'b", `a"b`, `back\slash`, "100%", "1_0", "a?b", "??", "x y", " lead", "trail ",
	"ümläut", "日本", "😀", "-- c", "/* c */", "[x]", "~", "a\nb", "\t", "$1", "@p1", ":n", "NULL", "`", ";",
}

var likes = []string{"%", "a%", "%b", "_", "%a%", "__", "", "%?%", "a_%", "%😀", "none", "%o%"}

func (g *generator) word() string { return pickOne(g, words...) }

var times = []time.Time{
	time.Date(2024, 2, 29, 23, 59, 59, 999999000, time.UTC),
	time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC),
	time.Date(1999, 12, 31, 12, 30, 0, 500000000, time.UTC),
	time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
	time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
	time.Date(1969, 12, 31, 23, 59, 59, 1000, time.UTC),
	time.Date(1600, 1, 1, 0, 0, 0, 10000, time.UTC),
}

// value makes a value for a column that isn't NULL.
func (g *generator) value(s *schema, i int) val {
	c := &s.cols[i]
	switch c.kind {
	case kindInt:
		if s.small(i) || c.pk {
			return int64(g.IntN(9) - 2)
		}
		bits := numberType(c).Bits()
		lo, hi := int64(math.MinInt64)>>(64-bits), int64(math.MaxInt64)>>(64-bits)
		return pickOne(g, lo, lo+1, -1, 0, 1, hi-1, hi)
	case kindUint:
		hi := uint64(math.MaxUint64) >> (64 - numberType(c).Bits())
		return pickOne(g, 0, 1, hi/2, hi/2+1, hi-1, hi)
	case kindFloat:
		if s.small(i) {
			return float64(g.IntN(17)-4) / 4
		}
		if numberType(c).Bits() == 32 {
			return pickOne(g, 0, 1.5, -0.25, 1<<24, 0.0009765625, float64(float32(0.1)), math.MaxFloat32, math.SmallestNonzeroFloat32)
		}
		return pickOne(g, 0, 0.1, -1e300, 1e-300, 123456789.125, 1<<53, math.MaxFloat64, -math.MaxFloat64, 0.30000000000000004)
	case kindString:
		if c.size == 0 && !s.small(i) && s.table == "rnd_edges" && g.chance(5) {
			return strings.Repeat("x", 250)
		}
		return g.word()
	case kindBool:
		return g.chance(50)
	case kindTime:
		return pickOne(g, times...)
	case kindBytes:
		return pickOne(g, blob(""), blob("\x00"), blob("a?'\\"), blob("\xff\xfe\x00\x01"), blob("text"))
	case kindJSON:
		return pickOne(g, jsonText(`{"a":0,"b":null}`), jsonText(`{"a":1,"b":[]}`), jsonText(`{"a":-5,"b":["x","it's ?"]}`))
	}
	panic("unknown kind")
}

// cell makes the value of a field in a new row.
func (g *generator) cell(s *schema, i int) val {
	c := &s.cols[i]
	switch {
	case c.softDelete:
		if g.chance(4) {
			return g.value(s, i)
		}
		return nil
	case c.created || c.updated:
		if g.chance(80) {
			return c.zero()
		}
	case c.auto && c.omitzero:
		if g.chance(80) {
			return int64(0)
		}
		return g.farKey()
	case c.auto:
		if g.chance(90) {
			return int64(0)
		}
		return int64(77)
	case c.pk && c.kind == kindInt:
		return int64(g.IntN(6))
	case c.null && g.chance(30):
		return nil
	case c.hasDef && g.chance(30):
		return c.zero()
	}
	if s.unique(i) && c.kind == kindString && g.chance(65) {
		g.serial++
		return pickOne(g, "u", "U-", "ß") + string(rune('a'+g.serial%26)) + strings.Repeat("z", g.serial/26)
	}
	return g.value(s, i)
}

func (s *schema) unique(i int) bool {
	return slices.ContainsFunc(s.uniques, func(u uniqueKey) bool { return slices.Contains(u.cols, i) })
}

func (g *generator) newRow(s *schema) row {
	r := make(row, len(s.cols))
	for i := range s.cols {
		r[i] = g.cell(s, i)
	}
	return r
}

func (g *generator) newRows(s *schema, n int) []row {
	out := make([]row, n)
	for i := range out {
		out[i] = g.newRow(s)
	}
	return out
}

// changedRow is a stored row with some of its fields changed.
func (g *generator) changedRow(s *schema) row {
	r := make(row, len(s.cols))
	n := g.IntN(1000)
	for i := range s.cols {
		r[i] = valueRef{n, i}
		if !s.cols[i].pk && g.chance(35) {
			r[i] = g.cell(s, i)
		}
	}
	if g.chance(8) {
		for _, k := range s.keys {
			r[k] = g.missingKey(s, k)
		}
	}
	return r
}

func (g *generator) missingKey(s *schema, k int) val {
	if s.cols[k].kind == kindInt {
		return int64(987654)
	}
	return "missing"
}

func (g *generator) key(s *schema) row {
	n := g.IntN(1000)
	k := make(row, len(s.keys))
	missing := g.chance(10)
	for i, c := range s.keys {
		k[i] = valueRef{n, c}
		if missing {
			k[i] = g.missingKey(s, c)
		}
	}
	return k
}

// operand is a value to compare a column with: often one that a row holds.
// With wide it may be one that no value of the field reaches.
func (g *generator) operand(s *schema, i int, wide bool) val {
	if wide && g.chance(10) {
		switch s.cols[i].kind {
		case kindInt:
			return pickOne[int64](g, math.MinInt64, math.MaxInt64, 1<<53+1, -129, 128, 1<<31, -1<<31-1)
		case kindUint:
			return pickOne[uint64](g, math.MaxInt64, 256, 1<<32)
		case kindString:
			return strings.Repeat("x", pickOne(g, 256, 4001, 9000))
		}
	}
	if g.chance(60) || s.cols[i].pk {
		return valueRef{g.IntN(1000), i}
	}
	return g.value(s, i)
}

func (g *generator) cond(s *schema, depth int, raw bool) *cond {
	if !raw && g.chance(20) {
		raw = true
	}
	c := &cond{raw: raw}
	if raw && g.chance(15) {
		c.noise = 1 + g.IntN(5)
	}
	if depth > 0 && g.chance(55) {
		c.kind = []condKind{condAnd, condOr, condNot}[g.weighted(3, 5, 2)]
		n := []int{0, 1, 2, 3}[g.weighted(1, 3, 12, 4)]
		if c.kind == condNot {
			n = 1
		}
		for range n {
			c.subs = append(c.subs, g.cond(s, depth-1, raw))
		}
		if n == 0 {
			c.noise = 0
		}
		return c
	}
	comparable := s.pickCols(func(i int, c *column) bool { return c.kind != kindJSON })
	c.col = pickOne(g, comparable...)
	col := &s.cols[c.col]
	c.form = g.weighted(6, 2, 2, 4)
	if g.chance(40) {
		c.zone = pickOne(g, 2, -5, 14)
	}
	c.neg = g.chance(35)
	kinds := []condKind{condCmp, condNull, condIn, condLike, condCols, condSub, condExists}
	c.kind = kinds[g.weighted(10, 4, 6, 4, 2, 2, 2)]
	switch c.kind {
	case condCmp:
		c.op = pickOne(g, "=", "<>", "<", "<=", ">", ">=")
		if col.kind == kindBool || col.kind == kindBytes {
			c.op = pickOne(g, "=", "<>")
		}
		c.vals = []val{g.operand(s, c.col, raw || c.form < 3)}
		if g.chance(4) && col.kind != kindBytes && (raw || c.form == 1 || c.form == 2) {
			c.vals[0] = nil
		}
	case condIn:
		n := []int{0, 1, 2, 3, 40}[g.weighted(3, 4, 6, 4, 1)]
		for range n {
			c.vals = append(c.vals, g.operand(s, c.col, raw || c.form < 3))
		}
		if n > 0 && g.chance(15) && col.kind != kindBytes && (raw || c.form == 1 || c.form == 2) {
			c.vals[g.IntN(n)] = nil
		}
		if n == 0 {
			c.noise = 0
		}
	case condLike:
		texts := s.pickCols(func(i int, c *column) bool { return c.kind == kindString })
		c.col = pickOne(g, texts...)
		c.vals = []val{pickOne(g, likes...)}
		if !raw && g.chance(70) {
			c.like = pickOne(g, likePrefix, likeSuffix, likeContains)
			c.vals[0] = g.word()
		}
	case condCols:
		same := s.pickCols(func(i int, o *column) bool { return o.kind == col.kind })
		c.col2 = pickOne(g, same...)
		c.op = pickOne(g, "=", "<>", "<", ">=")
		if col.kind == kindBool || col.kind == kindBytes {
			c.op = pickOne(g, "=", "<>")
		}
		if !raw {
			c.op = "="
		}
	case condSub, condExists:
		c.inner = pickOne(g, modelList...).describe()
		numbers := func(s *schema) []int {
			return s.pickCols(func(i int, c *column) bool { return c.kind == kindInt && numberType(c).Bits() == 64 })
		}
		c.col, c.icol = pickOne(g, numbers(s)...), pickOne(g, numbers(c.inner)...)
		if c.inner == s {
			c.kind = condSub
		}
		c.form = 0
		if g.chance(75) {
			c.icond = g.cond(c.inner, depth-1, raw)
		}
	}
	return c
}

func (g *generator) clauses(s *schema, n int) []clause {
	var out []clause
	for range n {
		cl := clause{kind: pickOne(g, byWhere, byFilter, byScope)}
		cl.cond = g.cond(s, 2, cl.kind == byWhere)
		out = append(out, cl)
	}
	return out
}

func (g *generator) order(s *schema) []orderTerm {
	var out []orderTerm
	cols := s.pickCols(func(i int, c *column) bool { return c.kind != kindJSON && c.kind != kindBytes && !c.pk })
	for range g.IntN(3) {
		c := pickOne(g, cols...)
		if slices.ContainsFunc(out, func(t orderTerm) bool { return t.col == c }) {
			continue
		}
		out = append(out, orderTerm{col: c, desc: g.chance(50), nulls: g.weighted(3, 1, 1)})
	}
	for _, k := range s.keys {
		out = append(out, orderTerm{col: k, desc: g.chance(30)})
	}
	return out
}

func (g *generator) subset(cols []int) []int {
	var out []int
	for _, c := range cols {
		if g.chance(50) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		out = []int{pickOne(g, cols...)}
	}
	return out
}

// omittable are the columns that an insert can leave out and a read still gives back.
func (s *schema) omittable() []int {
	return s.pickCols(func(i int, c *column) bool { return !c.pk && (c.null || c.hasDef) })
}

func (g *generator) assignments(s *schema, proposed bool) []assignment {
	var out []assignment
	cols := s.pickCols(func(i int, c *column) bool {
		return !c.pk && !c.noUpdate && c.kind != kindJSON && c.kind != kindBytes
	})
	for _, i := range g.Perm(len(cols))[:1+g.IntN(3)] {
		c := &s.cols[cols[i]]
		a := assignment{col: cols[i], how: "to", val: g.value(s, cols[i])}
		switch {
		case c.null && g.chance(25):
			a.how, a.val = "null", nil
		case s.small(a.col) && !s.unique(a.col) && g.chance(60):
			a.how = pickOne(g, "inc", "dec", "expr")
			if proposed && g.chance(50) {
				a.how, a.val = "proposed", nil
			}
			if a.how == "expr" {
				same := s.pickCols(func(i int, o *column) bool { return o.kind == c.kind && s.small(i) && !o.pk })
				a.c2 = pickOne(g, same...)
			}
		}
		out = append(out, a)
	}
	return out
}

func (g *generator) op(depth int) *op {
	if depth > 0 && g.chance(10) {
		o := &op{verb: transaction, limit: -1, offset: -1, fail: g.chance(40)}
		for range 1 + g.IntN(5) {
			o.body = append(o.body, g.op(depth-1))
		}
		return o
	}
	s := pickOne(g, modelList...).describe()
	o := &op{schema: s, limit: -1, offset: -1, stop: -1}
	o.scope = []deleted{liveRows, allRows, deletedRows}[g.weighted(7, 2, 1)]
	if s.soft < 0 && g.chance(80) {
		o.scope = liveRows
	}
	view := func(max int) { o.clauses = g.clauses(s, g.IntN(max+1)) }
	paging := func(percent int) {
		if g.chance(percent) {
			o.order = g.order(s)
			if g.chance(40) {
				o.limit = g.IntN(6)
			}
			if g.chance(30) {
				o.offset = g.IntN(4)
			}
		}
	}
	narrow := func(cols []int) {
		if len(cols) == 0 {
			return
		}
		switch g.weighted(80, 10, 10) {
		case 1:
			o.omit = g.subset(cols)
		case 2:
			for i := range s.cols {
				if !slices.Contains(cols, i) || g.chance(50) {
					o.sel = append(o.sel, i)
				}
			}
		}
	}
	writable := s.pickCols(func(i int, c *column) bool { return !c.pk })
	number := func() bool {
		cols := s.pickCols(func(i int, c *column) bool { return s.small(i) && !c.pk })
		if len(cols) == 0 {
			return false
		}
		o.col = pickOne(g, cols...)
		return true
	}
	conflict := func() {
		var keys []uniqueKey
		for _, u := range s.uniques {
			if !u.primary || !s.cols[u.cols[0]].auto {
				keys = append(keys, u)
			}
		}
		if len(keys) == 0 {
			o.verb, o.rows, o.update, o.sets, o.nothing = ormCreate, o.rows[:1], nil, nil, false
			return
		}
		o.target = pickOne(g, keys...).cols
		if g.chance(50) {
			// Meet a stored row.
			n := g.IntN(1000)
			for _, c := range o.target {
				o.rows[0][c] = valueRef{n, c}
			}
		}
	}
	update := func() {
		cols := s.pickCols(func(i int, c *column) bool { return !c.pk && !c.noUpdate && !slices.Contains(o.target, i) })
		switch g.weighted(4, 3, 2, 3) {
		case 1:
			o.update = g.subset(cols)
		case 2:
			o.sets = g.assignments(s, true)
			o.sets = slices.DeleteFunc(o.sets, func(a assignment) bool { return slices.Contains(o.target, a.col) })
		case 3:
			o.nothing = true
		}
	}
	verbs := []struct {
		weight int
		verb   verb
	}{
		{14, ormCreate}, {8, ormCreateBatch}, {4, ormCreateIfAbsent}, {8, ormSave}, {8, ormUpdate}, {5, ormUpdateOnly}, {6, ormDelete},
		{3, ormForceDelete}, {4, ormRestore}, {4, ormDeleteMatching}, {4, ormFirstOrCreate}, {2, ormFirstOrInit}, {7, ormUpsert}, {5, ormUpsertBatch},
		{4, ormGet}, {3, ormGetMany}, {8, ormFind}, {4, ormFirst}, {4, ormCount}, {3, ormExists}, {4, ormFindInBatches},
		{4, queryInsert}, {5, queryInsertMany}, {2, queryInsertIfAbsent}, {4, queryRepoUpdate}, {2, queryRepoDelete}, {2, queryGet}, {3, queryFind},
		{4, queryUpsert}, {3, queryUpsertMany}, {4, ormBatchIfAbsent}, {4, queryManyIfAbsent}, {7, queryUpdate}, {4, queryUpdateReturning}, {3, queryDelete}, {2, queryDeleteReturning},
		{8, queryAll}, {3, queryFirst}, {3, queryCount}, {3, queryExists}, {4, queryIter}, {3, queryPluck}, {2, querySum}, {2, queryAvg}, {2, queryMin},
		{2, queryMax}, {2, queryCountCol}, {4, queryGroup}, {5, querySet}, {2, queryCTE}, {2, queryDerived}, {4, queryRaw},
		{12, queryInsertFrom}, {6, queryInsertFromReturning},
	}
	weights := make([]int, len(verbs))
	for i, v := range verbs {
		weights[i] = v.weight
	}
	o.verb = verbs[g.weighted(weights...)].verb
	switch o.verb {
	case ormCreate:
		o.rows = g.newRows(s, 1)
		narrow(s.omittable())
		if g.chance(15) {
			view(1)
		}
	case queryInsert:
		o.rows = g.newRows(s, 1)
	case ormCreateBatch, queryInsertMany:
		o.rows = g.newRows(s, 1+g.IntN(6))
		o.batch = g.IntN(4)
		if o.verb == ormCreateBatch {
			narrow(s.omittable())
		}
	case ormCreateIfAbsent, queryInsertIfAbsent:
		o.rows = g.newRows(s, 1)
		conflict()
	case ormUpsert, queryUpsert:
		o.rows = g.newRows(s, 1)
		update()
		conflict()
		o.update = slices.DeleteFunc(o.update, func(c int) bool { return slices.Contains(o.target, c) })
		o.sets = slices.DeleteFunc(o.sets, func(a assignment) bool { return slices.Contains(o.target, a.col) })
		if o.verb == ormUpsert && g.chance(25) {
			view(1)
		}
	case ormUpsertBatch, queryUpsertMany:
		o.rows = g.newRows(s, 1+g.IntN(5))
		o.batch = g.IntN(4)
		update()
		conflict()
		o.update = slices.DeleteFunc(o.update, func(c int) bool { return slices.Contains(o.target, c) })
		o.sets = slices.DeleteFunc(o.sets, func(a assignment) bool { return slices.Contains(o.target, a.col) })
		if o.verb == ormUpsertBatch && g.chance(25) {
			view(1)
		}
	case ormBatchIfAbsent, queryManyIfAbsent:
		o.rows = g.newRows(s, 1+g.IntN(5))
		o.batch = g.IntN(4)
		conflict()
	case ormSave:
		o.rows = []row{g.changedRow(s)}
		if g.chance(25) {
			o.rows = g.newRows(s, 1)
		}
		view(1)
		if g.chance(3) {
			paging(100)
		}
	case ormUpdate:
		o.rows = []row{g.changedRow(s)}
		narrow(writable)
		view(2)
		if g.chance(3) {
			paging(100)
		}
	case ormUpdateOnly:
		o.rows = []row{g.changedRow(s)}
		o.update = g.subset(s.pickCols(func(i int, c *column) bool { return !c.pk && !c.noUpdate }))
		view(1)
	case queryRepoUpdate:
		o.rows = []row{g.changedRow(s)}
	case ormDelete, ormForceDelete, ormRestore:
		o.rows = []row{g.changedRow(s)}
		view(2)
		if g.chance(3) {
			paging(100)
		}
	case queryRepoDelete, queryGet:
		o.keys = []row{g.key(s)}
	case ormGet:
		o.keys = []row{g.key(s)}
		view(2)
		paging(20)
	case ormGetMany:
		if len(s.keys) > 1 {
			o.verb = ormFind
			break
		}
		for range g.IntN(5) {
			o.keys = append(o.keys, g.key(s))
		}
		view(1)
	case ormDeleteMatching:
		view(2)
		if len(o.clauses) == 0 && g.chance(70) {
			o.clauses = g.clauses(s, 1)
		}
	case ormFirstOrCreate, ormFirstOrInit:
		o.rows = g.newRows(s, 1)
		view(1)
		for range 1 + g.IntN(2) {
			o.conds = append(o.conds, g.cond(s, 1, false))
		}
		o.order = g.order(s)
	case ormFind, ormFirst, queryAll, queryFirst, queryDerived, ormCount, ormExists, queryCount, queryExists:
		view(3)
		paging(60)
		if o.verb == queryDerived && (o.limit < 0 && o.offset < 0) {
			o.order = nil // SQL Server takes no order in a derived table without a limit
		}
	case ormFindInBatches:
		if len(s.keys) > 1 {
			o.verb = ormFind
			break
		}
		o.batch = 1 + g.IntN(4)
		view(2)
		paging(40)
	case queryFind:
		o.clauses = g.clauses(s, g.IntN(3))
	case queryIter:
		view(2)
		paging(80)
		o.stop = g.IntN(6) - 1
		if o.stop > 0 && len(o.order) == 0 {
			o.order = g.order(s)
		}
	case queryUpdate, queryUpdateReturning:
		o.sets = g.assignments(s, false)
		o.clauses = g.clauses(s, 1+g.IntN(2))
	case queryDelete, queryDeleteReturning:
		o.clauses = g.clauses(s, 1+g.IntN(2))
	case queryPluck, queryCountCol:
		o.col = g.IntN(len(s.cols))
		if s.cols[o.col].kind == kindJSON {
			o.col = 0
		}
		view(2)
		paging(70)
	case querySum, queryAvg:
		view(2)
		if !number() {
			o.verb = queryCount
		}
	case queryMin, queryMax:
		view(2)
		o.col = pickOne(g, s.pickCols(func(i int, c *column) bool {
			return c.kind == kindInt || c.kind == kindFloat || c.kind == kindString || c.kind == kindTime
		})...)
	case queryGroup:
		view(2)
		if !number() {
			o.verb = queryCount
			break
		}
		o.col2 = pickOne(g, s.pickCols(func(i int, c *column) bool { return c.kind == kindInt || c.kind == kindString })...)
		o.stop = g.IntN(3)
	case querySet:
		view(2)
		for range 1 + g.IntN(3) {
			o.arms, o.setKinds = append(o.arms, g.clauses(s, g.IntN(3))), append(o.setKinds, g.setKind())
		}
		o.distinct, o.counted = g.chance(40), g.chance(25)
		paging(70)
		for i := range o.order {
			o.order[i].nulls = 0
		}
	case queryRaw:
		for range g.IntN(3) {
			o.clauses = append(o.clauses, clause{kind: byWhere, cond: g.cond(s, 2, true)})
		}
		o.stop = g.IntN(len(boolForms) + 1)
	case queryInsertFrom, queryInsertFromReturning:
		g.insertFrom(o)
	case queryCTE:
		view(1)
		if slices.ContainsFunc(o.clauses, func(c clause) bool { return c.cond.has(condExists) }) {
			o.clauses = nil // a correlated subquery names the table, which isn't the source here
		}
		o.arms = [][]clause{g.clauses(s, 1+g.IntN(2))}
		paging(60)
	}
	return o
}

// has tells whether a condition of kind k is in c.
func (c *cond) has(k condKind) bool {
	return c.kind == k || slices.ContainsFunc(c.subs, func(s *cond) bool { return s.has(k) })
}

// setKind returns a set operation.
func (g *generator) setKind() string { return pickOne(g, "Union", "UnionAll", "Intersect", "Except") }
