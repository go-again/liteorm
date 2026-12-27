package random_test

import (
	"context"
	"slices"
	"time"
)

// shrink looks for a shorter sequence that fails in the same way.
func (r *runner) shrink(ctx context.Context, ops []*op, f *failure) ([]*op, *failure) {
	key := f.key()
	deadline := time.Now().Add(20 * time.Second)
	fails := func(try []*op) bool {
		if time.Now().After(deadline) {
			return false
		}
		g, err := r.run(ctx, try, true)
		if err != nil || g == nil || g.key() != key {
			return false
		}
		f = g
		return true
	}
	if !fails(ops) {
		return ops, f // it needs the rows or the keys of the sequences before it
	}
	for again := true; again; {
		again = false
		for n := max(len(ops)/2, 1); n > 0; n /= 2 {
			for i := 0; i+n <= len(ops); {
				try := slices.Concat(ops[:i], ops[i+n:])
				if fails(try) {
					ops, again = try, true
					continue
				}
				i += n
			}
		}
		for i := range ops {
			for _, simpler := range ops[i].simpler() {
				try := slices.Clone(ops)
				try[i] = simpler
				if fails(try) {
					ops, again = try, true
					break
				}
			}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	// The kept failure is of the last sequence that failed.
	if g, err := r.run(ctx, ops, true); err == nil && g != nil {
		f = g
	}
	return ops, f
}

// simpler gives versions of o with one thing less.
func (o *op) simpler() []*op {
	var out []*op
	add := func(change func(c *op)) {
		c := *o
		change(&c)
		out = append(out, &c)
	}
	if o.cancel > 0 {
		add(func(c *op) { c.cancel = 0 })
	}
	if o.verb == transaction {
		for i := range o.body {
			add(func(c *op) { c.body = without(o.body, i) })
			for _, b := range o.body[i].simpler() {
				add(func(c *op) { c.body = slices.Clone(o.body); c.body[i] = b })
			}
		}
		return out
	}
	if o.from != nil {
		for _, f := range o.from.simpler(o.schema) {
			add(func(c *op) { c.from = f })
		}
		if o.from.on == onAnyUnique || o.nothing {
			add(func(c *op) {
				f := *o.from
				f.on, c.from, c.nothing, c.target = noConflict, &f, false, nil
			})
		}
	}
	for i := range o.clauses {
		add(func(c *op) { c.clauses = without(o.clauses, i) })
		for _, s := range o.clauses[i].cond.simpler() {
			add(func(c *op) { c.clauses = slices.Clone(o.clauses); c.clauses[i].cond = s })
		}
	}
	for i := range o.arms {
		if len(o.arms) > 1 {
			add(func(c *op) { c.arms, c.setKinds = without(o.arms, i), without(o.setKinds, i) })
		}
		for j := range o.arms[i] {
			add(func(c *op) { c.arms = slices.Clone(o.arms); c.arms[i] = without(o.arms[i], j) })
			for _, s := range o.arms[i][j].cond.simpler() {
				add(func(c *op) {
					c.arms = slices.Clone(o.arms)
					c.arms[i] = slices.Clone(o.arms[i])
					c.arms[i][j].cond = s
				})
			}
		}
	}
	for i := range o.conds {
		if len(o.conds) > 1 {
			add(func(c *op) { c.conds = without(o.conds, i) })
		}
		for _, s := range o.conds[i].simpler() {
			add(func(c *op) { c.conds = slices.Clone(o.conds); c.conds[i] = s })
		}
	}
	for i := range o.sets {
		if len(o.sets) > 1 {
			add(func(c *op) { c.sets = without(o.sets, i) })
		}
	}
	for i := range o.update {
		if len(o.update) > 1 {
			add(func(c *op) { c.update = without(o.update, i) })
		}
	}
	for i := range o.order {
		if len(o.order) > len(o.schema.keys) {
			add(func(c *op) { c.order = without(o.order, i) })
		}
	}
	if o.limit >= 0 {
		add(func(c *op) { c.limit = -1 })
	}
	if o.offset >= 0 {
		add(func(c *op) { c.offset = -1 })
	}
	if o.omit != nil {
		add(func(c *op) { c.omit = nil })
	}
	if o.sel != nil {
		add(func(c *op) { c.sel = nil })
	}
	if o.scope != liveRows {
		add(func(c *op) { c.scope = liveRows })
	}
	for i := range o.keys {
		if len(o.keys) > 1 {
			add(func(c *op) { c.keys = without(o.keys, i) })
		}
	}
	for i := range o.rows {
		if len(o.rows) > 1 {
			add(func(c *op) { c.rows = without(o.rows, i) })
		}
		for j := range o.rows[i] {
			col := &o.schema.cols[j]
			if _, ref := o.rows[i][j].(valueRef); ref || col.pk || o.schema.unique(j) || col.isZero(o.rows[i][j]) {
				continue
			}
			add(func(c *op) {
				c.rows = slices.Clone(o.rows)
				c.rows[i] = o.rows[i].clone()
				c.rows[i][j] = col.zero()
			})
		}
	}
	return out
}

func without[T any](list []T, i int) []T {
	return slices.Delete(slices.Clone(list), i, i+1)
}

// simpler gives the parts of a condition and versions of it with one part less.
func (c *cond) simpler() []*cond {
	var out []*cond
	add := func(change func(n *cond)) {
		n := *c
		change(&n)
		out = append(out, &n)
	}
	out = append(out, c.subs...)
	for i := range c.subs {
		if len(c.subs) > 1 {
			add(func(n *cond) { n.subs = without(c.subs, i) })
		}
		for _, s := range c.subs[i].simpler() {
			add(func(n *cond) { n.subs = slices.Clone(c.subs); n.subs[i] = s })
		}
	}
	if c.noise != 0 {
		add(func(n *cond) { n.noise = 0 })
	}
	if c.form != 0 && !slices.Contains(c.vals, nil) {
		add(func(n *cond) { n.form = 0 })
	}
	if c.neg {
		add(func(n *cond) { n.neg = false })
	}
	for i := range c.vals {
		if c.kind == condIn {
			add(func(n *cond) { n.vals = without(c.vals, i) })
		}
	}
	if c.icond != nil {
		add(func(n *cond) { n.icond = nil })
		for _, s := range c.icond.simpler() {
			add(func(n *cond) { n.icond = s })
		}
	}
	return out
}
