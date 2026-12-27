package random_test

import (
	"context"
	"errors"
	"fmt"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

// writeStep updates or deletes the rows of a model that a condition picks, which may read
// other tables.
func (r *relRunner) writeStep(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	m := relModels[t.n(len(relModels))]
	tab := r.st.tables[m.table]
	r.on = sess
	j := &joinRun{relRunner: r, t: t, base: &joinSrc{schema: m.schema, name: m.table, model: m, rows: tab.rows}}
	j.sources = []*joinSrc{j.base}
	if name := r.target.traits.name; name == "mysql" || name == "mariadb" {
		j.written = m.table // a server error there
	}
	del, how := t.one(3), t.n(4)
	rels := slices.DeleteFunc(slices.Clone(m.rels), func(rel *relation) bool {
		// SQL Server takes the table itself in a FROM for the one to write, whatever its alias.
		return rel.link != nil || rel.targetCol != rel.target.keys[0] || rel.target == m && r.target.traits.name == "mssql"
	})
	if len(rels) == 0 || !r.target.traits.features.Has(dialect.FeatUpdateFrom) {
		how %= 3
	}
	j.beside = !del && how == 3
	all := colAt{j.base, j.base.col("qty")} // one that keeps a condition on nothing from being refused
	conds := []pred{{query.Col[int64]("qty").Of(m.table).Ge(0), func(e env) truth { return compareSQL(e.at(all), ">=", int64(0)) }, "qty >= 0"}}
	for range 1 + t.n(2) {
		conds = append(conds, j.condition(j.base, j.sources, 2))
	}
	var ps []query.Predicate
	var text []string
	for _, c := range conds {
		ps, text = append(ps, c.p), append(text, c.text)
	}
	picked := func(x row) bool {
		return !slices.ContainsFunc(conds, func(c pred) bool { return c.ok(env{{j.base, x}}) != yes })
	}

	if del {
		byRepo := t.one(2)
		r.logf("%s: delete from %s where %q by a repo %t", sessName(sess), m.table, text, byRepo)
		if byRepo && m.soft >= 0 {
			after, want := slices.Clone(tab.rows), int64(0)
			for i, x := range after {
				if m.live(x) && picked(x) {
					after[i], want = x.clone(), want+1
					after[i][m.soft] = r.st.now
				}
			}
			n, err := m.deleteMatching(ctx, sess, ps)
			if err == nil && n != want {
				err = fmt.Errorf("DeleteMatching returns %d, want %d", n, want)
			}
			tab.rows = after
			return noError, err
		}
		left := slices.DeleteFunc(slices.Clone(tab.rows), picked)
		do := m.deleteWhere
		if byRepo {
			do = m.deleteMatching
		}
		n, err := do(ctx, sess, ps)
		if want := int64(len(tab.rows) - len(left)); err == nil && n != want {
			err = fmt.Errorf("Delete returns %d, want %d", n, want)
		}
		tab.rows = left
		return noError, err
	}

	qty, rank := query.Col[int64]("qty"), query.Col[int64]("rank")
	n := int64(t.n(4))
	var set []query.Assignment
	var from, on, what string
	next := func(x row) row { return x }
	change := func(col string, to func(x row) val) {
		was := next
		next = func(x row) row { x = was(x).clone(); x[m.col(col)] = to(x); return x }
	}
	switch how {
	case 0:
		set, what = []query.Assignment{qty.To(n)}, fmt.Sprintf("qty = %d", n)
		change("qty", func(row) val { return n })
	case 1:
		set, what = []query.Assignment{query.Col[*int64]("rank").ToNull(), qty.Inc(1)}, "rank = NULL, qty = qty + 1"
		change("rank", func(row) val { return nil })
		change("qty", func(x row) val { return x[m.col("qty")].(int64) + 1 })
	case 2:
		set, what = []query.Assignment{rank.Inc(n)}, fmt.Sprintf("rank = rank + %d", n)
		change("rank", func(x row) val {
			if v, ok := x[m.col("rank")].(int64); ok {
				return v + n
			}
			return nil
		})
	case 3: // from the row that a foreign key names
		rel := rels[t.n(len(rels))]
		o := &joinSrc{schema: rel.target.schema, name: "o", model: rel.target, rows: r.st.tables[rel.target.table].rows}
		from, on = rel.target.table+" AS o", j.sql(colAt{o, rel.targetCol})+" = "+j.sql(colAt{j.base, rel.ownerCol})
		set, what = []query.Assignment{rank.ToRaw("o.rank"), qty.ToRaw("? + o.qty", qty)}, "rank = o.rank, qty = qty + o.qty from "+from+" on "+on
		other := func(x row) row {
			i := slices.IndexFunc(o.rows, func(y row) bool { return sqlEqual(y[rel.targetCol], x[rel.ownerCol]) == yes })
			if i < 0 {
				return nil
			}
			return o.rows[i]
		}
		was := picked
		picked = func(x row) bool { return other(x) != nil && was(x) }
		next = func(x row) row {
			y := other(x)
			x = x.clone()
			x[m.col("rank")], x[m.col("qty")] = y[o.col("rank")], x[m.col("qty")].(int64)+y[o.col("qty")].(int64)
			return x
		}
	}
	r.logf("%s: update %s set %s where %q", sessName(sess), m.table, what, text)
	after, want := slices.Clone(tab.rows), int64(0)
	for i, x := range after {
		if picked(x) {
			after[i], want = next(x), want+1
		}
	}
	var got int64
	var err error
	if r.target.traits.features.Has(dialect.FeatReturning) || r.target.traits.features.Has(dialect.FeatOutput) {
		var back []row
		if back, err = m.updateReturning(ctx, sess, set, from, on, ps); err == nil {
			got = int64(len(back))
			for _, x := range back {
				if !slices.ContainsFunc(after, func(y row) bool { return sameRow(m.asRead(y), x) }) {
					return noError, fmt.Errorf("Returning gives %s, which no row is", showRow(x))
				}
			}
		}
	} else {
		got, err = m.updateWhere(ctx, sess, set, from, on, ps)
	}
	if err == nil && got != want {
		err = fmt.Errorf("Update returns %d, want %d", got, want)
	}
	tab.rows = after
	return noError, err
}

// compoundStep reads a union, an intersection or a difference of two queries on one model.
func (r *relRunner) compoundStep(ctx context.Context, sess liteorm.Session, t *tape) error {
	m := relModels[t.n(len(relModels))]
	r.on = sess
	op := oneOf(t, "union all", "union", "intersect", "except")
	if (op == "intersect" || op == "except") && !r.target.traits.features.Has(dialect.FeatIntersectExcept) {
		op = "union"
	}
	key := m.keys[0]
	var text []string
	var first *joinRun
	arm := func() (joinBuilder, []row) {
		j := &joinRun{relRunner: r, t: t, base: &joinSrc{schema: m.schema, name: m.table, model: m, rows: r.st.tables[m.table].rows}}
		if first == nil {
			first = j
		}
		j.sources = []*joinSrc{j.base}
		if t.one(2) {
			j.addJoin()
			for _, s := range j.sources[1:] {
				if s.kind == query.RightJoin || s.kind == query.FullJoin {
					s.kind = query.LeftJoin
				}
			}
		}
		b := m.selection(sess)
		j.join(b, sess)
		var conds []pred
		shown := []string{}
		for range t.n(3) {
			c := j.condition(j.base, j.sources, 1)
			conds, shown = append(conds, c), append(shown, c.text)
			b.filter(c.p)
		}
		text = append(text, fmt.Sprintf("%v filter %q", j.sources[1:], shown))
		var rows []row
		for _, e := range j.joined() {
			if !slices.ContainsFunc(conds, func(c pred) bool { return c.ok(e) != yes }) {
				rows = append(rows, e[0].row)
			}
		}
		return b, rows
	}
	b, rows := arm()
	other, more := arm()
	b.compound(op, other)
	has := func(in []row, x row) bool {
		return slices.ContainsFunc(in, func(y row) bool { return sameKey(y[key], x[key]) })
	}
	var all []row
	add := func(in []row, keep func(x row) bool) {
		for _, x := range in {
			if op == "union all" || !has(all, x) && keep(x) {
				all = append(all, x)
			}
		}
	}
	switch op {
	case "union", "union all":
		add(rows, func(row) bool { return true })
		add(more, func(row) bool { return true })
	case "intersect":
		add(rows, func(x row) bool { return has(more, x) })
	case "except":
		add(rows, func(x row) bool { return !has(more, x) })
	}

	terminal := oneOf(t, "all", "count", "pluck", "into", "exists", "iter")
	distinct := (terminal == "pluck" || terminal == "into") && t.one(3)
	if distinct {
		b.distinct()
	}
	name := oneOf(t, "rank", "qty")
	var order []orderBy
	var shown []string
	for _, o := range t.order(m.schema, 2) {
		if distinct && m.cols[o.col].name != name {
			continue
		}
		if o.raw = false; r.target.traits.name == "mssql" { // it sorts a compound by its columns alone
			o.nulls = 0
			if m.cols[o.col].name == "org_id" {
				continue
			}
		}
		order = append(order, o)
		c := columnOf{name: m.cols[o.col].name, text: m.cols[o.col].kind == kindString}
		b.orderBy(c.order(o.desc, o.nulls))
		shown = append(shown, fmt.Sprintf("%v desc %t nulls %d", c, o.desc, o.nulls))
	}
	limit, offset := -1, 0
	if t.one(3) { // Count and Exists leave out a page
		limit = t.n(5)
		b.limit(limit)
	}
	if t.one(5) {
		offset = t.n(4)
		b.offset(offset)
	}
	r.logf("%s: %s %s of a %s of %q order %q limit %d offset %d distinct %t", sessName(sess), terminal, name, op, text, shown, limit, offset, distinct)

	base := first.base
	at := func(x row) val { return x[m.col(name)] }
	var keyed []keyedRow
	for _, x := range all {
		k := keyedRow{out: m.asRead(x), sort: x}
		switch terminal {
		case "pluck":
			k.out = row{at(x)}
		case "into":
			k.out = row{at(x), at(x)}
		}
		if distinct && slices.ContainsFunc(keyed, func(o keyedRow) bool { return sameRow(o.out, k.out) }) {
			continue
		}
		keyed = append(keyed, k)
	}
	var got []row
	var err error
	switch terminal {
	case "count":
		n, err := b.count(ctx)
		if err == nil && n != int64(len(all)) {
			err = fmt.Errorf("Count is %d, want %d", n, len(all))
		}
		return err
	case "exists":
		found, err := b.found(ctx)
		if err == nil && found != (len(all) > 0) {
			err = fmt.Errorf("Exists is %t, and there are %d rows", found, len(all))
		}
		return err
	case "all":
		got, err = b.all(ctx)
	case "iter":
		got, err = b.each(ctx)
	case "pluck":
		got, err = b.pluck(ctx, colAt{base, m.col(name)}, columnOf{name: name})
	case "into":
		got, err = b.into(ctx, []item{
			{name: name, e: columnOf{name: name}.expr},
			{name: "a", e: func() query.Expr { return query.RawExpr(quotedName(sess, name) + " AS a") }},
		})
	}
	if err != nil {
		if errors.Is(err, liteorm.ErrUnsupported) {
			return fmt.Errorf("unexpected: %w", err)
		}
		return err
	}
	return checkList(keyed, func(a, b row) int { return compareBy(order, a, b) }, offset, limit, got)
}
