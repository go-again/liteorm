package random_test

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"liteorm.org/dialect"
)

// traits are the documented differences between the backends that the model in memory has
// to know. Everything else must be the same everywhere.
type traits struct {
	name          string
	features      dialect.Feature
	likeFoldsCase bool // LIKE ignores the case of ASCII letters (SQLite)
	padsSpace     bool // a comparison pads the shorter text with spaces (SQL Server)
	utf16Like     bool // an underscore in LIKE is half of a character beyond U+FFFF (SQL Server)
	anyConflict   bool // an upsert acts on a conflict with any unique key (MySQL, MariaDB)
	updatesOnce   bool // an upsert that meets a row the statement has written is an error (Postgres)
	batchKeys     bool // a batch reads the generated keys back
	fullUnique    bool // a unique index covers the rows deleted softly too (MariaDB)
	typedParams   bool // a parameter has the type of its column, and a number that doesn't fit is an error (Postgres)
	noSelfQuery   bool // a write takes no subquery on the table it writes (MySQL)
	nullIsNext    bool // a NULL for an auto-increment column is the next number (SQLite, MySQL, MariaDB)
	losesMin      bool // see insertFrom.losesMin (MySQL)
	noRetype      bool // the type of a column can't be changed in place, nor one be added with the time as its default (SQLite)
	// innodb refuses a change of a key that goes on to rows of the same table, and a delete that
	// goes on through several levels of a tree to other tables (MySQL 9, MariaDB).
	innodb bool
}

func (t *traits) compare(a, b val) int {
	if t.padsSpace {
		if x, ok := a.(string); ok {
			if y, ok := b.(string); ok {
				n := max(len(x), len(y))
				return strings.Compare(x+strings.Repeat(" ", n-len(x)), y+strings.Repeat(" ", n-len(y)))
			}
		}
	}
	if x, ok := a.(blob); ok && t.padsSpace { // with zero bytes, as its text with spaces
		return strings.Compare(strings.TrimRight(string(x), "\x00"), strings.TrimRight(string(b.(blob)), "\x00"))
	}
	return compareVals(a, b)
}

// table holds the rows of a model in the order of their inserts.
type table struct {
	s    *schema
	rows []row
}

// state is the database in memory.
type state struct {
	tables map[string]*table
	traits *traits
	now    time.Time
}

func (st *state) clone() *state {
	out := *st
	out.tables = maps.Clone(st.tables)
	for k, t := range out.tables {
		c := &table{s: t.s, rows: make([]row, len(t.rows))}
		for i, r := range t.rows {
			c.rows[i] = r.clone()
		}
		out.tables[k] = c
	}
	return &out
}

// conflicts gives the row that r would conflict with, for each unique key that has one.
func (t *table) conflicts(tr *traits, r row, except int) map[int]int {
	out := map[int]int{}
	for u, key := range t.s.uniques {
		key.liveOnly = key.liveOnly && !tr.fullUnique
		if key.liveOnly && r[t.s.soft] != nil {
			continue
		}
		for i, o := range t.rows {
			if i == except || key.liveOnly && o[t.s.soft] != nil {
				continue
			}
			same := true
			for _, c := range key.cols {
				if _, ok := r[c].(pending); ok || r[c] == nil || o[c] == nil {
					same = false
					break
				}
				if _, ok := o[c].(pending); ok {
					same = false
					break
				}
				same = same && tr.compare(r[c], o[c]) == 0
			}
			if same {
				out[u] = i
			}
		}
	}
	return out
}

// reconcile checks a table against the rows read from the database and learns from them the
// keys that the database chose.
func (t *table) reconcile(got []row) error {
	if len(got) != len(t.rows) {
		return fmt.Errorf("table %s has %d rows, want %d\n%s", t.s.table, len(got), len(t.rows), diffRows(t.rows, got))
	}
	left := slices.Clone(got)
	take := func(want row) int {
		return slices.IndexFunc(left, func(g row) bool { return sameRow(want, g) })
	}
	for _, exact := range []bool{true, false} {
		for i, want := range t.rows {
			if exact == slices.ContainsFunc(want, isOpen) {
				continue
			}
			j := take(want)
			if j < 0 {
				return fmt.Errorf("table %s differs\n%s", t.s.table, diffRows(t.rows, got))
			}
			t.rows[i] = left[j]
			left = slices.Delete(left, j, j+1)
		}
	}
	return nil
}

func isOpen(v val) bool {
	switch v.(type) {
	case pending, anything, average:
		return true
	}
	return false
}

func diffRows(want, got []row) string {
	left := slices.Clone(got)
	var b strings.Builder
	for _, w := range want {
		if i := slices.IndexFunc(left, func(g row) bool { return sameRow(w, g) }); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		fmt.Fprintf(&b, "  want %s\n", showRow(w))
	}
	for _, g := range left {
		fmt.Fprintf(&b, "  got  %s\n", showRow(g))
	}
	return b.String()
}

func showRow(r row) string {
	parts := make([]string, len(r))
	for i, v := range r {
		parts[i] = showVal(v)
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// matching gives the indexes of the rows that a view shows.
func (st *state) matching(o *op, clauses []clause, scoped bool) []int {
	t := st.tables[o.schema.table]
	var out []int
	for i, r := range t.rows {
		if scoped && !inScope(o, r) || !st.inView(clauses, r) {
			continue
		}
		out = append(out, i)
	}
	return out
}

func inScope(o *op, r row) bool {
	if o.schema.soft < 0 {
		return true
	}
	switch o.scope {
	case liveRows:
		return r[o.schema.soft] == nil
	case deletedRows:
		return r[o.schema.soft] != nil
	}
	return true
}

func (st *state) inView(clauses []clause, r row) bool {
	for _, c := range clauses {
		if st.eval(c.cond, r) != yes {
			return false
		}
	}
	return true
}

// sorted orders rows by the terms of o.
func (st *state) sorted(rows []row, order []orderTerm) []row {
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b row) int { return st.traits.compareRows(order, a, b) })
	return out
}

// compareRows compares two rows by the terms of an order.
func (tr *traits) compareRows(order []orderTerm, a, b row) int {
	for _, t := range order {
		x, y := a[t.col], b[t.col]
		if x == nil || y == nil {
			if x == nil && y == nil {
				continue
			}
			first := !t.desc // where NULLs go
			if t.nulls != 0 {
				first = t.nulls == 1
			}
			if (x == nil) == first {
				return -1
			}
			return 1
		}
		c := tr.compare(x, y)
		if t.desc {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return 0
}

func page(rows []row, limit, offset int) []row {
	if offset > 0 {
		rows = rows[min(offset, len(rows)):]
	}
	if limit >= 0 {
		rows = rows[:min(limit, len(rows))]
	}
	return rows
}

func (st *state) pick(s *schema, idx []int) []row {
	out := make([]row, len(idx))
	for i, j := range idx {
		out[i] = st.tables[s.table].rows[j].clone()
	}
	return out
}

func sumOf(vals []val) val {
	var out val
	for _, v := range vals {
		switch v := v.(type) {
		case nil:
		case int64:
			n, _ := out.(int64)
			out = n + v
		case uint64:
			n, _ := out.(uint64)
			out = n + v
		case float64:
			n, _ := out.(float64)
			out = n + v
		}
	}
	return out
}

func toFloat(v val) val {
	switch v := v.(type) {
	case int64:
		return float64(v)
	case uint64:
		return float64(v)
	}
	return v
}

// aggregates gives the sum, the mean, the least and the greatest of the values and how many
// of them aren't NULL.
func (st *state) aggregates(vals []val) (sum, mean, least, most val, n int64) {
	sum = sumOf(vals)
	for _, v := range vals {
		if v == nil {
			continue
		}
		n++
		if least == nil || st.traits.compare(v, least) < 0 {
			least = v
		}
		if most == nil || st.traits.compare(v, most) > 0 {
			most = v
		}
	}
	if f, ok := toFloat(sum).(float64); ok {
		mean = average(f / float64(n))
	}
	return sum, mean, least, most, n
}

func sortRows(rows []row) []row {
	return slices.SortedStableFunc(slices.Values(rows), func(a, b row) int {
		for i := range a {
			if a[i] == nil || b[i] == nil {
				if c := cmp.Compare(boolInt(a[i] != nil), boolInt(b[i] != nil)); c != 0 {
					return c
				}
				continue
			}
			if isOpen(a[i]) || isOpen(b[i]) {
				continue
			}
			if c := compareVals(a[i], b[i]); c != 0 {
				return c
			}
		}
		return 0
	})
}
