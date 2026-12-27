package random_test

import (
	"fmt"
	"slices"

	"liteorm.org/dialect"
)

// expectation is what an operation has to give back.
type expectation struct {
	outcome
	alts  []errClass // other errors that are as right; the tables then stay as they are
	oneOf bool       // the one row returned is any of rows

	loose  bool // the rows come in any order, and some values are open
	stored bool // the rows are in table afterward
	table  string
}

func fail(class errClass, alts ...errClass) expectation {
	return expectation{outcome: outcome{class: class}, alts: alts}
}

// expect says what o has to give back and makes its changes in memory. After an error
// the caller drops the state.
func (st *state) expect(o *op) expectation {
	s := o.schema
	if o.isOrm() && s.soft < 0 && o.scope == deletedRows {
		return fail(errRefused)
	}
	paging := len(o.order) > 0 || o.limit >= 0 || o.offset >= 0
	switch o.verb {
	case ormCreate, queryInsert:
		return st.insert(o, o.rows, true)
	case ormCreateBatch:
		return st.insert(o, o.rows, st.traits.batchKeys)
	case queryInsertMany:
		e := st.insert(o, o.rows, true)
		e.structs = nil
		return e
	case ormCreateIfAbsent, queryInsertIfAbsent, ormUpsert, queryUpsert, ormUpsertBatch, queryUpsertMany, ormBatchIfAbsent, queryManyIfAbsent:
		return st.upsert(o)
	case ormSave:
		return st.save(o, paging)
	case ormUpdate, ormUpdateOnly, queryRepoUpdate:
		if paging && o.isOrm() {
			return fail(errRefused)
		}
		return st.update(o)
	case ormDelete, ormForceDelete, ormRestore:
		if paging {
			return fail(errRefused)
		}
		return st.deleteOne(o)
	case queryRepoDelete:
		i := st.byKey(s, o.keys[0])
		if i < 0 {
			return fail(errNoRows)
		}
		t := st.tables[s.table]
		t.rows = slices.Delete(t.rows, i, i+1)
		return expectation{}
	case ormDeleteMatching:
		if paging || o.sel != nil || o.omit != nil || s.soft >= 0 && o.scope != liveRows {
			return fail(errRefused, errUnfiltered)
		}
		if unfiltered(o.clauses) {
			return fail(errUnfiltered)
		}
		hit := st.matching(o, o.clauses, true)
		t := st.tables[s.table]
		if s.soft < 0 {
			t.remove(hit)
		} else {
			for _, i := range hit {
				st.softDelete(s, t.rows[i])
			}
		}
		return expectation{outcome: outcome{n: int64(len(hit))}}
	case ormFirstOrCreate, ormFirstOrInit:
		clauses := slices.Clone(o.clauses)
		for _, c := range o.conds {
			clauses = append(clauses, clause{byFilter, c})
		}
		found := st.sorted(st.pick(s, st.matching(o, clauses, true)), o.order)
		if len(found) > 0 {
			return expectation{outcome: outcome{ok: o.verb == ormFirstOrInit, structs: found[:1]}}
		}
		if o.verb == ormFirstOrInit {
			return expectation{outcome: outcome{ok: false, structs: []row{o.rows[0].clone()}}}
		}
		e := st.insert(o, o.rows, true)
		e.ok = true
		return e
	case ormGet:
		i := st.byKey(s, o.keys[0])
		if i < 0 || !slices.Contains(st.matching(o, o.clauses, true), i) {
			return fail(errNoRows)
		}
		return expectation{outcome: outcome{rows: st.pick(s, []int{i})}}
	case queryGet:
		i := st.byKey(s, o.keys[0])
		if i < 0 {
			return fail(errNoRows)
		}
		return expectation{outcome: outcome{rows: st.pick(s, []int{i})}}
	case ormGetMany:
		var hit []int
		for _, i := range st.matching(o, o.clauses, true) {
			if slices.ContainsFunc(o.keys, func(k row) bool { return st.byKey(s, k) == i }) {
				hit = append(hit, i)
			}
		}
		return expectation{outcome: outcome{rows: st.pick(s, hit)}}
	case queryUpdate, queryUpdateReturning:
		return st.updateWhere(o)
	case queryDelete, queryDeleteReturning:
		if unfiltered(o.clauses) {
			return fail(errUnfiltered, errRefused)
		}
		if o.verb == queryDeleteReturning && !st.traits.features.Has(dialect.FeatReturning) && !st.traits.features.Has(dialect.FeatOutput) {
			return fail(errRefused)
		}
		hit := st.matching(o, o.clauses, false)
		gone := st.pick(s, hit)
		st.tables[s.table].remove(hit)
		if o.verb == queryDeleteReturning {
			return expectation{outcome: outcome{rows: gone}}
		}
		return expectation{outcome: outcome{n: int64(len(hit))}}
	}
	return st.read(o)
}

func (o *op) isOrm() bool { return len(o.verb) < 6 || o.verb[:6] != "query." }

func unfiltered(clauses []clause) bool {
	return !slices.ContainsFunc(clauses, func(c clause) bool {
		value, known := c.cond.constant()
		return !value || !known
	})
}

func (t *table) remove(idx []int) {
	var kept []row
	for i, r := range t.rows {
		if !slices.Contains(idx, i) {
			kept = append(kept, r)
		}
	}
	t.rows = kept
}

// byKey finds the row with a key.
func (st *state) byKey(s *schema, key row) int {
	return slices.IndexFunc(st.tables[s.table].rows, func(r row) bool {
		for i, c := range s.keys {
			if key[i] == nil || st.traits.compare(key[i], r[c]) != 0 {
				return false
			}
		}
		return true
	})
}

func (s *schema) keyOf(r row) row {
	k := make(row, len(s.keys))
	for i, c := range s.keys {
		k[i] = r[c]
	}
	return k
}

// written tells whether a write names the column, by the Only and Omit of its view.
func (o *op) written(c int) bool {
	if o.sel != nil && !slices.Contains(o.sel, c) {
		return false
	}
	return !slices.Contains(o.omit, c)
}

// prepare gives the row that an insert of r stores, what the struct holds afterward and
// which columns the insert writes.
func (st *state) prepare(o *op, r row, stampUpdate bool) (stored, after row, wrote []int, class errClass) {
	s := o.schema
	stored, after = r.clone(), r.clone()
	for i := range s.cols {
		c := &s.cols[i]
		zero := c.isZero(r[i])
		if o.isOrm() && (c.created || c.updated) && (zero || c.updated && stampUpdate) {
			stored[i], after[i] = st.now, st.now
			zero = false
		}
		switch {
		case c.auto && (!c.omitzero || zero || !o.written(i) && o.omit != nil):
			stored[i], after[i] = pending{}, pending{}
			continue
		case !c.pk && !o.written(i), c.noCreate:
			stored[i] = c.def
			if c.noCreate {
				after[i] = anything{}
			}
		case zero && c.hasDef && c.omitzero:
			stored[i], after[i] = c.def, c.def
			wrote = append(wrote, i)
		default:
			wrote = append(wrote, i)
		}
		if stored[i] == nil && c.notnull {
			class = errNotNull
		}
	}
	return stored, after, wrote, class
}

func (st *state) insert(o *op, rows []row, keysBack bool) expectation {
	s := o.schema
	t := st.tables[s.table]
	var e expectation
	for _, r := range rows {
		stored, after, _, class := st.prepare(o, r, false)
		hit := t.conflicts(st.traits, stored, -1)
		if class != noError {
			if len(hit) > 0 {
				return fail(class, errUnique)
			}
			return fail(class)
		}
		if len(hit) > 0 {
			// A later row of the batch could break another rule first.
			return fail(errUnique, errNotNull)
		}
		t.rows = append(t.rows, stored)
		if a := s.auto(); a >= 0 && !keysBack && isOpen(after[a]) {
			after[a] = r[a]
		}
		e.structs = append(e.structs, after)
	}
	return e
}

func (st *state) targetKey(o *op) int {
	return slices.IndexFunc(o.schema.uniques, func(u uniqueKey) bool {
		return len(u.cols) == len(o.target) && !slices.ContainsFunc(u.cols, func(c int) bool { return !slices.Contains(o.target, c) })
	})
}

func (st *state) upsert(o *op) expectation {
	s := o.schema
	t := st.tables[s.table]
	absent := o.verb == ormCreateIfAbsent || o.verb == queryInsertIfAbsent
	batchIfAbsent := o.verb == ormBatchIfAbsent || o.verb == queryManyIfAbsent
	nothing := o.nothing || absent || batchIfAbsent
	var stores int64
	if !nothing && o.isOrm() && len(o.clauses) > 0 {
		return fail(errRefused)
	}
	if !nothing && st.traits.features.Has(dialect.FeatSequentialSet) && readEachOther(o.sets) {
		return fail(errRefused)
	}
	target := st.targetKey(o)
	var e expectation
	for _, r := range o.rows {
		stored, after, wrote, class := st.prepare(o, r, false)
		for _, c := range o.target {
			if !slices.Contains(wrote, c) {
				return fail(errRefused)
			}
		}
		if class != noError {
			return expectation{outcome: outcome{skipped: true}}
		}
		update := o.update
		if len(update) == 0 && len(o.sets) == 0 {
			for _, c := range wrote {
				if !slices.Contains(o.target, c) && !s.cols[c].pk && !s.cols[c].noUpdate && (!s.cols[c].created || s.cols[c].updated) {
					update = append(update, c)
				}
			}
			if len(update) == 0 && !nothing {
				return fail(errRefused)
			}
		}
		hit := t.conflicts(st.traits, stored, -1)
		at, found := hit[target]
		delete(hit, target)
		if len(hit) > 0 && (found || st.traits.anyConflict) {
			// Which key counts first differs between the backends.
			return expectation{outcome: outcome{skipped: true}}
		}
		switch {
		case len(hit) > 0:
			return fail(errUnique)
		case !found:
			t.rows = append(t.rows, stored)
			e.ok = true
			stores++
		case nothing:
			e.ok = false
			if a := s.auto(); a >= 0 {
				after[a] = r[a]
			}
		default:
			old := t.rows[at]
			fresh := old.clone()
			for _, c := range update {
				fresh[c] = stored[c]
				if s.cols[c].updated && o.isOrm() {
					fresh[c] = st.now
				}
			}
			for _, a := range o.sets {
				if a.how == "proposed" {
					fresh[a.col] = add(old[a.col], stored[a.col], 1)
					continue
				}
				fresh[a.col] = assigned(a, old)
			}
			if len(t.conflicts(st.traits, fresh, at)) > 0 {
				return fail(errUnique)
			}
			for i, v := range fresh {
				if v == nil && s.cols[i].notnull {
					return fail(errNotNull)
				}
			}
			t.rows[at] = fresh
			if a := s.auto(); a >= 0 {
				after[a] = fresh[a]
				if sameRow(old, fresh) && st.traits.anyConflict {
					after[a] = anything{}
				}
			}
		}
		e.structs = append(e.structs, after)
	}
	if !absent {
		e.ok = nil
	}
	if batchIfAbsent {
		e.n = stores
	}
	if o.verb == ormUpsertBatch || o.verb == queryUpsertMany || batchIfAbsent {
		e.structs = nil
	}
	return e
}

func assigned(a assignment, old row) val {
	switch a.how {
	case "null":
		return nil
	case "inc":
		return add(old[a.col], a.val, 1)
	case "dec":
		return add(old[a.col], a.val, -1)
	case "expr":
		return add(old[a.c2], a.val, 1)
	}
	return a.val
}

// readEachOther tells whether no order of sets has each one read its column before another
// has changed it, as a server needs that runs them one after another.
func readEachOther(sets []assignment) bool {
	rest := slices.Clone(sets)
	for len(rest) > 0 {
		next := slices.IndexFunc(rest, func(a assignment) bool {
			return !slices.ContainsFunc(rest, func(o assignment) bool { return o.how == "expr" && o.c2 == a.col && o.col != a.col })
		})
		if next < 0 {
			return true
		}
		rest = slices.Delete(rest, next, next+1)
	}
	return false
}

func add(a, b val, sign int) val {
	if a == nil || b == nil {
		return nil
	}
	switch a := a.(type) {
	case int64:
		return a + int64(sign)*b.(int64)
	case float64:
		return a + float64(sign)*b.(float64)
	}
	panic(fmt.Sprintf("can't add to a %T", a))
}

func (st *state) save(o *op, paging bool) expectation {
	s := o.schema
	if paging {
		return fail(errRefused)
	}
	key := s.keyOf(o.rows[0])
	for i, c := range s.keys {
		if s.cols[c].isZero(key[i]) {
			return st.insert(o, o.rows, true)
		}
	}
	i := st.byKey(s, key)
	if i >= 0 {
		return st.update(o)
	}
	if a := s.auto(); a >= 0 && !s.cols[a].omitzero {
		return fail(errNoRows)
	}
	t := st.tables[s.table]
	stored, after, _, class := st.prepare(o, o.rows[0], true)
	if class != noError {
		return fail(class, errUnique)
	}
	if len(t.conflicts(st.traits, stored, -1)) > 0 {
		return fail(errUnique)
	}
	t.rows = append(t.rows, stored)
	return expectation{outcome: outcome{structs: []row{after}}}
}

func (st *state) update(o *op) expectation {
	s := o.schema
	t := st.tables[s.table]
	v := o.rows[0]
	i := st.byKey(s, s.keyOf(v))
	if i < 0 || o.isOrm() && !slices.Contains(st.matching(o, o.clauses, true), i) {
		return fail(errNoRows)
	}
	fresh, after := t.rows[i].clone(), v.clone()
	for c := range s.cols {
		col := &s.cols[c]
		if col.updated && o.isOrm() {
			after[c] = st.now
		}
		if col.pk || col.noUpdate || o.isOrm() && !o.written(c) || o.verb == ormUpdateOnly && len(o.update) > 0 && !slices.Contains(o.update, c) {
			continue
		}
		fresh[c] = after[c]
		if fresh[c] == nil && col.notnull {
			return fail(errNotNull, errUnique)
		}
	}
	if len(t.conflicts(st.traits, fresh, i)) > 0 {
		return fail(errUnique)
	}
	t.rows[i] = fresh
	return expectation{outcome: outcome{structs: []row{after}}}
}

func (st *state) softDelete(s *schema, r row) {
	r[s.soft] = st.now
	if s.updated >= 0 {
		r[s.updated] = st.now
	}
}

func (st *state) deleteOne(o *op) expectation {
	s := o.schema
	t := st.tables[s.table]
	v := o.rows[0]
	if o.verb == ormRestore && s.soft < 0 {
		return fail(errRefused)
	}
	i := st.byKey(s, s.keyOf(v))
	anyState := o.verb == ormForceDelete || o.verb == ormRestore
	if i < 0 || !st.inView(o.clauses, t.rows[i]) || !anyState && !inScope(o, t.rows[i]) {
		return fail(errNoRows)
	}
	after := v.clone()
	switch {
	case o.verb == ormRestore:
		fresh := t.rows[i].clone()
		fresh[s.soft], after[s.soft] = nil, nil
		if s.updated >= 0 {
			fresh[s.updated], after[s.updated] = st.now, st.now
		}
		if len(t.conflicts(st.traits, fresh, i)) > 0 {
			return fail(errUnique)
		}
		t.rows[i] = fresh
	case o.verb == ormDelete && s.soft >= 0:
		st.softDelete(s, t.rows[i])
		st.softDelete(s, after)
	default:
		t.rows = slices.Delete(t.rows, i, i+1)
	}
	return expectation{outcome: outcome{structs: []row{after}}}
}

func (st *state) updateWhere(o *op) expectation {
	s := o.schema
	if len(o.sets) == 0 {
		return fail(errRefused, errUnfiltered)
	}
	if unfiltered(o.clauses) {
		return fail(errUnfiltered, errRefused)
	}
	if st.traits.features.Has(dialect.FeatSequentialSet) && readEachOther(o.sets) {
		return fail(errRefused)
	}
	if o.verb == queryUpdateReturning && !st.traits.features.Has(dialect.FeatReturning) && !st.traits.features.Has(dialect.FeatOutput) {
		return fail(errRefused)
	}
	t := st.tables[s.table]
	hit := st.matching(o, o.clauses, false)
	fresh := st.pick(s, hit)
	for j, i := range hit {
		for _, a := range o.sets {
			fresh[j][a.col] = assigned(a, t.rows[i])
			if fresh[j][a.col] == nil && s.cols[a.col].notnull {
				return fail(errNotNull, errUnique)
			}
		}
	}
	for j, i := range hit {
		t.rows[i] = fresh[j]
	}
	for j, i := range hit {
		if len(t.conflicts(st.traits, fresh[j], i)) > 0 {
			return fail(errUnique)
		}
	}
	if o.verb == queryUpdateReturning {
		return expectation{outcome: outcome{rows: st.pick(s, hit)}}
	}
	return expectation{outcome: outcome{n: int64(len(hit))}}
}

func (st *state) read(o *op) expectation {
	s := o.schema
	all := st.pick(s, st.matching(o, o.clauses, o.isOrm()))
	paged := page(st.sorted(all, o.order), o.limit, o.offset)
	total := o.totalOrder()
	switch o.verb {
	case ormFind, queryAll, queryFind, queryDerived, queryRaw:
		return expectation{outcome: outcome{rows: paged, ordered: total && o.verb != queryDerived}}
	case ormFirst, queryFirst:
		// First has a limit of its own, which takes the place of the view's.
		paged = page(st.sorted(all, o.order), -1, o.offset)
		if len(paged) == 0 {
			return fail(errNoRows)
		}
		if total {
			return expectation{outcome: outcome{rows: paged[:1]}}
		}
		return expectation{outcome: outcome{rows: paged}, oneOf: true}
	case ormCount, queryCount:
		return expectation{outcome: outcome{n: int64(len(all))}}
	case ormExists, queryExists:
		return expectation{outcome: outcome{ok: len(all) > 0}}
	case ormFindInBatches:
		byKey := make([]orderTerm, len(s.keys))
		for i, c := range s.keys {
			byKey[i] = orderTerm{col: c}
		}
		return expectation{outcome: outcome{rows: page(st.sorted(all, byKey), o.limit, o.offset), ordered: true}}
	case queryIter:
		if o.stop > 0 {
			paged = paged[:min(len(paged), o.stop)]
		}
		return expectation{outcome: outcome{rows: paged, ordered: total}}
	case queryPluck:
		rows := make([]row, len(paged))
		for i, r := range paged {
			rows[i] = row{r[o.col]}
		}
		return expectation{outcome: outcome{rows: rows, ordered: total}}
	case querySum, queryAvg, queryMin, queryMax, queryCountCol:
		vals := make([]val, len(all))
		for i, r := range all {
			vals[i] = r[o.col]
		}
		sum, mean, least, most, n := st.aggregates(vals)
		out := map[verb]val{querySum: sum, queryAvg: mean, queryMin: least, queryMax: most, queryCountCol: n}[o.verb]
		if out == nil {
			out = s.cols[o.col].zero()
			if o.verb == queryAvg {
				out = 0.0
			}
		}
		return expectation{outcome: outcome{n: out}}
	case queryGroup:
		return st.group(o, all)
	case querySet:
		return st.setOperation(o, all)
	case queryCTE:
		picked := st.pick(s, st.matching(o, o.arms[0], false))
		var rows []row
		for _, r := range picked {
			if st.inView(o.clauses, r) {
				rows = append(rows, r)
			}
		}
		return expectation{outcome: outcome{rows: page(st.sorted(rows, o.order), o.limit, o.offset), ordered: total}}
	}
	panic("no expectation for " + o.verb)
}

// totalOrder tells whether the order of o leaves no two rows equal.
func (o *op) totalOrder() bool {
	return !slices.ContainsFunc(o.schema.keys, func(k int) bool {
		return !slices.ContainsFunc(o.order, func(t orderTerm) bool { return t.col == k })
	})
}

func (st *state) group(o *op, all []row) expectation {
	var keys []val
	groups := map[int][]val{}
	count := map[int]int64{}
	for _, r := range all {
		k := r[o.col2]
		i := slices.IndexFunc(keys, func(o val) bool {
			return (o == nil) == (k == nil) && (o == nil || st.traits.compare(o, k) == 0)
		})
		if i < 0 {
			i = len(keys)
			keys = append(keys, k)
		}
		groups[i] = append(groups[i], r[o.col])
		count[i]++
	}
	var rows []row
	for i, k := range keys {
		if o.stop > 0 && count[i] < int64(o.stop) && count[i] != 1 {
			continue
		}
		sum, mean, least, most, _ := st.aggregates(groups[i])
		rows = append(rows, row{k, count[i], toFloat(sum), mean, toFloat(least), toFloat(most)})
	}
	return expectation{outcome: outcome{rows: rows}}
}

func (st *state) setOperation(o *op, all []row) expectation {
	if (slices.Contains(o.setKinds, "Intersect") || slices.Contains(o.setKinds, "Except")) && !st.traits.features.Has(dialect.FeatIntersectExcept) {
		return fail(errRefused)
	}
	has := func(rows []row, r row) bool {
		return slices.ContainsFunc(rows, func(x row) bool { return sameRow(x, r) })
	}
	once := func(rows []row) (out []row) {
		for _, r := range rows {
			if !has(out, r) {
				out = append(out, r)
			}
		}
		return out
	}
	for i, arm := range o.arms { // each applies to the result of those before
		other := st.pick(o.schema, st.matching(o, arm, false))
		if o.setKinds[i] != "UnionAll" {
			all = once(all)
		}
		switch o.setKinds[i] {
		case "UnionAll":
			all = append(all, other...)
		case "Union":
			all = once(append(all, other...))
		case "Intersect":
			all = slices.DeleteFunc(all, func(r row) bool { return !has(other, r) })
		case "Except":
			all = slices.DeleteFunc(all, func(r row) bool { return has(other, r) })
		}
	}
	if o.distinct {
		all = once(all)
	}
	if o.counted {
		return expectation{outcome: outcome{n: int64(len(all))}}
	}
	return expectation{outcome: outcome{rows: page(st.sorted(all, o.order), o.limit, o.offset), ordered: o.totalOrder()}}
}

// check compares what an operation gave with what it had to give.
func (e *expectation) check(got *outcome) error {
	if got.class != e.class && !slices.Contains(e.alts, got.class) {
		want := string(e.class)
		if want == "" {
			want = "no error"
		}
		return fmt.Errorf("the error is %q (%v), want %s", got.class, got.err, want)
	}
	if got.class != noError {
		return nil
	}
	if e.n != nil && !sameVal(e.n, got.n) {
		return fmt.Errorf("the result is %s, want %s", showVal(got.n), showVal(e.n))
	}
	if e.ok != nil && !sameVal(e.ok, got.ok) {
		return fmt.Errorf("the result is %s, want %s", showVal(got.ok), showVal(e.ok))
	}
	if len(e.structs) > 0 && got.structs != nil {
		for i, w := range e.structs {
			if !sameRow(w, got.structs[i]) {
				return fmt.Errorf("struct %d holds afterward\n  got  %s\n  want %s", i, showRow(got.structs[i]), showRow(w))
			}
		}
	}
	if e.oneOf {
		if !slices.ContainsFunc(e.rows, func(r row) bool { return sameRow(r, got.rows[0]) }) {
			return fmt.Errorf("the row is none of those that match\n  got  %s", showRow(got.rows[0]))
		}
		return nil
	}
	if e.rows == nil && got.rows == nil {
		return nil
	}
	want, have := e.rows, got.rows
	if e.loose {
		if d := diffRows(want, have); d != "" {
			return fmt.Errorf("the rows differ (%d, want %d)\n%s", len(have), len(want), d)
		}
		return nil
	}
	if !e.ordered {
		want, have = sortRows(want), sortRows(have)
	}
	if !slices.EqualFunc(want, have, sameRow) {
		d := diffRows(want, have)
		if d == "" {
			d = "  the same rows in another order\n"
			for i := range want {
				d += fmt.Sprintf("  want %s\n  got  %s\n", showRow(want[i]), showRow(have[i]))
			}
		}
		return fmt.Errorf("the rows differ (%d, want %d)\n%s", len(have), len(want), d)
	}
	return nil
}
