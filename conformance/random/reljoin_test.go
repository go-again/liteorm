package random_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// source is one of the tables that a query reads, by the name it has there.
type joinSrc struct {
	*schema
	name  string
	model *relModel // nil for a join table
	rows  []row
	kind  query.JoinKind
	on    onCond
	how   int      // 0 JoinAs, 1 by the name of the table, 2 JoinSubquery
	sub   *subRead // the subquery of JoinSubquery
}

// env says which row each source of a query has, and those of the queries around it. The row
// of an outer join without a match is nil.
type env []bound

type bound struct {
	src *joinSrc
	row row
}

func (e env) at(c colAt) val {
	for _, s := range slices.Backward(e) {
		if s.src == c.src {
			if s.row == nil {
				return nil
			}
			return s.row[c.col]
		}
	}
	panic("no source " + c.src.name)
}

// colAt is a column of a source.
type colAt struct {
	src *joinSrc
	col int
}

func (c colAt) column() *column { return &c.src.cols[c.col] }
func (c colAt) String() string  { return c.src.name + "." + c.column().name }

// sql is c in raw SQL. The one name that some servers take for a word of SQL is quoted.
func (j *joinRun) sql(c colAt) string {
	if name := c.column().name; name == "key" {
		return c.src.name + "." + quotedName(j.on, name)
	}
	return c.String()
}

// onCond is a raw condition of a join.
type onCond struct {
	sql  string
	args []any
	ok   func(e env) truth
}

// pred is a condition on the rows of a query.
type pred struct {
	p    query.Predicate
	ok   func(e env) truth
	text string
}

// subRead is a select of the rows of a model, for JoinSubquery.
type subRead struct {
	where []loadWhere
	order []orderBy
	limit int
}

// joinBuilder is a query.SelectBuilder without its type.
type joinBuilder interface {
	joinAs(kind query.JoinKind, alias, table, on string, args []any)
	joinTable(kind query.JoinKind, table, on string, args []any)
	joinSub(kind query.JoinKind, alias string, sub query.Subquery, on string, args []any)
	where(frag string, args ...any)
	filter(ps ...query.Predicate)
	having(frag string, args ...any)
	orderBy(ts ...query.OrderTerm)
	groupBy(es ...query.Expr)
	project(cols ...string)
	distinct()
	compound(op string, other joinBuilder)
	limit(n int)
	offset(n int)
	subquery() query.Subquery
	exists() query.Predicate
	existsAs(alias string) query.Expr

	all(ctx context.Context) ([]row, error)
	each(ctx context.Context) ([]row, error)
	first(ctx context.Context) (row, error)
	count(ctx context.Context) (int64, error)
	found(ctx context.Context) (bool, error)
	pluck(ctx context.Context, c colAt, typed columnOf) ([]row, error)
	into(ctx context.Context, items []item) ([]row, error)
	aggregate(ctx context.Context, fn string, c columnOf) (val, error)
	byRepo(ctx context.Context, sess liteorm.Session, scope deleted, paths []loadPath, count bool, build func(b joinBuilder)) (reflect.Value, int64, error)
}

type selected[T any] struct {
	b *query.SelectBuilder[T]
	s *schema
}

func (c relRepo[T]) selection(sess liteorm.Session) joinBuilder {
	return selected[T]{query.Select[T](sess), c.m.schema}
}

func (c relRepo[T]) fromSub(sess liteorm.Session, alias string, sub query.Subquery) joinBuilder {
	return selected[T]{query.FromSubquery[T](sess, alias, sub), c.m.schema}
}

func (c relRepo[T]) fromCTE(sess liteorm.Session, name string, sub query.Subquery) joinBuilder {
	return selected[T]{query.Select[T](sess).WithCTE(name, sub).From(name), c.m.schema}
}

func (s selected[T]) compound(op string, other joinBuilder) {
	o := other.(selected[T]).b
	switch op {
	case "union":
		s.b.Union(o)
	case "union all":
		s.b.UnionAll(o)
	case "intersect":
		s.b.Intersect(o)
	case "except":
		s.b.Except(o)
	}
}

func (s selected[T]) joinAs(kind query.JoinKind, alias, table, on string, args []any) {
	s.b.JoinAs(kind, alias, table, on, args...)
}

func (s selected[T]) joinTable(kind query.JoinKind, table, on string, args []any) {
	switch kind {
	case query.InnerJoin:
		s.b.InnerJoin(table, on, args...)
	case query.LeftJoin:
		s.b.LeftJoin(table, on, args...)
	case query.RightJoin:
		s.b.RightJoin(table, on, args...)
	case query.FullJoin:
		s.b.FullJoin(table, on, args...)
	case query.CrossJoin:
		s.b.CrossJoin(table)
	}
}

func (s selected[T]) joinSub(kind query.JoinKind, alias string, sub query.Subquery, on string, args []any) {
	s.b.JoinSubquery(kind, alias, sub, on, args...)
}
func (s selected[T]) where(frag string, args ...any)   { s.b.Where(frag, args...) }
func (s selected[T]) filter(ps ...query.Predicate)     { s.b.Filter(ps...) }
func (s selected[T]) having(frag string, args ...any)  { s.b.Having(frag, args...) }
func (s selected[T]) orderBy(ts ...query.OrderTerm)    { s.b.OrderBy(ts...) }
func (s selected[T]) groupBy(es ...query.Expr)         { s.b.GroupBy(es...) }
func (s selected[T]) project(cols ...string)           { s.b.Project(cols...) }
func (s selected[T]) distinct()                        { s.b.Distinct() }
func (s selected[T]) limit(n int)                      { s.b.Limit(n) }
func (s selected[T]) offset(n int)                     { s.b.Offset(n) }
func (s selected[T]) subquery() query.Subquery         { return s.b }
func (s selected[T]) exists() query.Predicate          { return query.Exists(s.b) }
func (s selected[T]) existsAs(alias string) query.Expr { return query.ExistsAs(s.b, alias) }

func (s selected[T]) rows(vs []T, err error) ([]row, error) {
	if err != nil {
		return nil, err
	}
	out := make([]row, len(vs))
	for i := range vs {
		out[i] = s.s.load(reflect.ValueOf(&vs[i]).Elem())
	}
	return out, nil
}

func (s selected[T]) all(ctx context.Context) ([]row, error) { return s.rows(s.b.All(ctx)) }

func (s selected[T]) each(ctx context.Context) ([]row, error) {
	var vs []T
	for v, err := range s.b.Iter(ctx) {
		if err != nil {
			return nil, err
		}
		vs = append(vs, v)
	}
	return s.rows(vs, nil)
}

func (s selected[T]) first(ctx context.Context) (row, error) {
	v, err := s.b.First(ctx)
	if err != nil {
		return nil, err
	}
	return s.s.load(reflect.ValueOf(&v).Elem()), nil
}

func (s selected[T]) count(ctx context.Context) (int64, error) { return s.b.Count(ctx) }
func (s selected[T]) found(ctx context.Context) (bool, error)  { return s.b.Exists(ctx) }

// columnOf is a column as a query names it.
type columnOf struct {
	name  string
	table string // "" for none
	free  bool   // Unvalidated
	text  bool   // a string, and an int64 otherwise
}

func (c columnOf) String() string {
	out := c.name
	if c.table != "" {
		out = c.table + "." + c.name
	}
	if c.free {
		out += " (unvalidated)"
	}
	return out
}

func columnAs[V any](c columnOf) query.Column[V] {
	out := query.Col[V](c.name)
	if c.table != "" {
		out = out.Of(c.table)
	}
	if c.free {
		out = out.Unvalidated()
	}
	return out
}

func (c columnOf) expr() query.Expr {
	if c.text {
		return columnAs[string](c).Expr()
	}
	return columnAs[int64](c).Expr()
}

func (c columnOf) order(desc bool, nulls int) query.OrderTerm {
	var term query.OrderTerm
	if c.text {
		term = typedOrder(columnAs[string](c), desc, c.table)
	} else {
		term = typedOrder(columnAs[int64](c), desc, c.table)
	}
	switch nulls {
	case 1:
		return term.NullsFirst()
	case 2:
		return term.NullsLast()
	}
	return term
}

func (s selected[T]) pluck(ctx context.Context, at colAt, c columnOf) ([]row, error) {
	if c.text {
		return plucked(query.Pluck(ctx, s.b, columnAs[sql.Null[string]](c)))
	}
	return plucked(query.Pluck(ctx, s.b, columnAs[*int64](c)))
}

func plucked[V any](vs []V, err error) ([]row, error) {
	if err != nil {
		return nil, err
	}
	out := make([]row, len(vs))
	for i := range vs {
		k := kindInt
		if _, ok := any(vs[i]).(sql.Null[string]); ok {
			k = kindString
		}
		out[i] = row{fromGo(k, reflect.ValueOf(vs[i]))}
	}
	return out, nil
}

// joinOut is what Into reads. Each item of a query fills one field.
type joinOut struct {
	Rank sql.NullInt64  `db:"rank"`
	Qty  sql.NullInt64  `db:"qty"`
	Name sql.NullString `db:"name"`
	A    sql.NullInt64  `db:"a"`
	B    sql.NullInt64  `db:"b"`
	C    sql.NullInt64  `db:"c"`
	S    sql.NullString `db:"s"`
	E    sql.NullInt64  `db:"e"`
	W    sql.NullInt64  `db:"w"`
}

var joinOutSchema = schemaOf(reflect.TypeFor[joinOutTable]())

// joinOutTable is joinOut as this package reads a model.
type joinOutTable struct {
	Rank sql.NullInt64  `orm:"rank"`
	Qty  sql.NullInt64  `orm:"qty"`
	Name sql.NullString `orm:"name"`
	A    sql.NullInt64  `orm:"a"`
	B    sql.NullInt64  `orm:"b"`
	C    sql.NullInt64  `orm:"c"`
	S    sql.NullString `orm:"s"`
	E    sql.NullInt64  `orm:"e"`
	W    sql.NullInt64  `orm:"w"`
}

func (joinOutTable) TableName() string { return "" }

// item is a part of the select list of Into.
type item struct {
	name string
	e    func() query.Expr
	val  func(group []env) val // of the rows of a group, or of one row
	of   colAt                 // the column, for an item that is one
	as   bool                  // named with AS
	text string
}

func (s selected[T]) into(ctx context.Context, items []item) ([]row, error) {
	es := make([]query.Expr, len(items))
	for i, it := range items {
		es[i] = it.e()
	}
	vs, err := query.Into[T, joinOut](ctx, s.b, es...)
	if err != nil {
		return nil, err
	}
	out := make([]row, len(vs))
	for i := range vs {
		all := joinOutSchema.load(reflect.ValueOf(vs[i]))
		for _, it := range items {
			out[i] = append(out[i], all[joinOutSchema.col(it.name)])
		}
	}
	return out, nil
}

func (s selected[T]) aggregate(ctx context.Context, fn string, c columnOf) (val, error) {
	col := columnAs[int64](c)
	var n int64
	var err error
	switch fn {
	case "sum":
		n, err = query.Sum(ctx, s.b, col)
	case "min":
		n, err = query.Min(ctx, s.b, col)
	case "max":
		n, err = query.Max(ctx, s.b, col)
	case "count":
		n, err = query.CountCol(ctx, s.b, col)
	case "avg":
		f, err := query.Avg(ctx, s.b, col)
		return f, err
	}
	return n, err
}

func (s selected[T]) byRepo(ctx context.Context, sess liteorm.Session, scope deleted, paths []loadPath, count bool, build func(b joinBuilder)) (reflect.Value, int64, error) {
	repo := orm.NewRepo[T](sess)
	switch scope {
	case allRows:
		repo = repo.IncludeDeleted()
	case deletedRows:
		repo = repo.OnlyDeleted()
	}
	repo = repo.Scopes(func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] {
		build(selected[T]{b, s.s})
		return b
	})
	if count {
		n, err := repo.Count(ctx)
		return reflect.Value{}, n, err
	}
	for _, p := range paths {
		repo = repo.Preload(p.path(), p.options()...)
	}
	vs, err := repo.Find(ctx)
	return reflect.ValueOf(vs), 0, err
}

// joinRun makes one query and its result.
type joinRun struct {
	*relRunner
	t       *tape
	base    *joinSrc
	sources []*joinSrc
	outer   bool   // there are rows without one of the base
	written string // the table that a subquery can't read
	beside  bool   // an UPDATE has a FROM
}

// numbers and texts are the columns of a source that a condition takes.
func (s *joinSrc) numbers() []int {
	return s.pickCols(func(_ int, c *column) bool { return c.kind == kindInt })
}

// column picks a column of one of srcs.
func (j *joinRun) column(srcs []*joinSrc, text bool) colAt {
	s := srcs[j.t.n(len(srcs))]
	if text && s.model != nil {
		return colAt{s, s.col("name")}
	}
	cols := s.numbers()
	if s.model != nil && !j.t.one(3) {
		return colAt{s, s.col(oneOf(j.t, "rank", "qty"))}
	}
	if len(cols) == 0 {
		s = srcs[slices.IndexFunc(srcs, func(s *joinSrc) bool { return s.model != nil })]
		return colAt{s, s.col("rank")}
	}
	return colAt{s, cols[j.t.n(len(cols))]}
}

// named says how a query on the base names c. bare allows a name without a table.
func (j *joinRun) named(c colAt, bare bool) columnOf {
	out := columnOf{name: c.column().name, table: c.src.name, text: c.column().kind == kindString}
	if c.src == j.base && bare && j.t.one(2) {
		out.table = ""
	}
	i := slices.IndexFunc(j.base.cols, func(x column) bool { return x.name == out.name })
	if out.free = i < 0 || c.src != j.base && j.t.one(4); i >= 0 && !out.free {
		// The model has another type under that name.
		out.free = (j.base.cols[i].kind == kindString) != out.text || j.base.cols[i].kind == kindUUID
	}
	return out
}

// condition makes a condition on srcs. The query that has it is on own, and columns without
// a table are allowed when it reads nothing else.
func (j *joinRun) condition(own *joinSrc, srcs []*joinSrc, depth int) pred {
	t := j.t
	n := int64(t.n(4))
	kind := t.n(11)
	if depth == 0 {
		kind %= 6
	}
	named := func(c colAt) columnOf {
		out := columnOf{name: c.column().name, table: c.src.name, text: c.column().kind == kindString}
		if c.src == own && t.one(2) && (len(srcs) == 1 && !j.beside || own != j.base) {
			out.table = ""
		}
		i := slices.IndexFunc(own.cols, func(x column) bool { return x.name == out.name })
		out.free = i < 0 || (own.cols[i].kind == kindString) != out.text || own.cols[i].kind == kindUUID
		return out
	}
	switch kind {
	case 0, 1:
		c := j.column(srcs, false)
		name := named(c)
		col := columnAs[int64](name)
		op := oneOf(t, "=", "<>", "<", "<=", ">", ">=")
		p := map[string]func(int64) query.Predicate{"=": col.Eq, "<>": col.Ne, "<": col.Lt, "<=": col.Le, ">": col.Gt, ">=": col.Ge}[op](n)
		return pred{p, func(e env) truth { return compareSQL(e.at(c), op, n) }, fmt.Sprintf("%v %s %d", name, op, n)}
	case 2:
		c := j.column(srcs, t.one(2))
		name := named(c)
		if t.one(2) {
			return pred{columnAs[int64](name).IsNull(), func(e env) truth { return truthOf(e.at(c) == nil) }, fmt.Sprintf("%v is null", name)}
		}
		return pred{columnAs[int64](name).IsNotNull(), func(e env) truth { return truthOf(e.at(c) != nil) }, fmt.Sprintf("%v is not null", name)}
	case 3:
		c := j.column(srcs, true)
		if c.column().kind != kindString {
			break
		}
		name, list := named(c), relWords[:t.n(len(relWords))]
		return pred{columnAs[string](name).In(list...), func(e env) truth {
			out := no
			for _, w := range list {
				out = max(out, compareSQL(e.at(c), "=", w))
			}
			return out
		}, fmt.Sprintf("%v in %q", name, list)}
	case 4:
		a, b := j.column(srcs, false), j.column(srcs, false)
		x, y := named(a), named(b)
		return pred{columnAs[int64](x).EqCol(columnAs[int64](y)), func(e env) truth { return compareSQL(e.at(a), "=", e.at(b)) }, fmt.Sprintf("%v = %v", x, y)}
	case 5:
		c := j.column(srcs, false)
		return pred{query.RawPredicate(j.sql(c)+" = ? OR "+j.sql(c)+" IS NULL", n), func(e env) truth {
			return max(compareSQL(e.at(c), "=", n), truthOf(e.at(c) == nil))
		}, fmt.Sprintf("raw %v = %d or null", c, n)}
	case 6, 7, 8:
		a, b := j.condition(own, srcs, depth-1), j.condition(own, srcs, depth-1)
		switch kind {
		case 6:
			return pred{query.Or(a.p, b.p), func(e env) truth { return max(a.ok(e), b.ok(e)) }, "(" + a.text + " or " + b.text + ")"}
		case 7:
			return pred{query.Not(a.p), func(e env) truth { return yes - a.ok(e) }, "not (" + a.text + ")"}
		}
		return pred{query.And(a.p, b.p), func(e env) truth { return min(a.ok(e), b.ok(e)) }, "(" + a.text + " and " + b.text + ")"}
	case 9:
		return j.existsPred(srcs, depth)
	case 10:
		return j.inPred(own, srcs, depth, named)
	}
	c := colAt{srcs[0], srcs[0].col("qty")}
	name := named(c)
	return pred{columnAs[int64](name).Ge(n), func(e env) truth { return compareSQL(e.at(c), ">=", n) }, fmt.Sprintf("%v >= %d", name, n)}
}

// inner makes a select on another table for a subquery in a condition on srcs, and gives
// the sources that it can name.
func (j *joinRun) inner(srcs []*joinSrc) (*joinSrc, []*joinSrc) {
	i := j.t.n(len(relModels))
	if relModels[i].table == j.written {
		i = (i + 1) % len(relModels)
	}
	m := relModels[i]
	in := &joinSrc{schema: m.schema, name: m.table, model: m, rows: j.st.tables[m.table].rows}
	seen := []*joinSrc{in}
	for _, s := range srcs {
		if s.name != in.name { // its name means the inner table
			seen = append(seen, s)
		}
	}
	return in, seen
}

func (j *joinRun) subRows(in *joinSrc, conds []pred, e env) []env {
	var out []env
	for _, x := range in.rows {
		at := append(slices.Clip(e), bound{in, x})
		if !slices.ContainsFunc(conds, func(c pred) bool { return c.ok(at) != yes }) {
			out = append(out, at)
		}
	}
	return out
}

func (j *joinRun) subConds(in *joinSrc, seen []*joinSrc, depth int) (joinBuilder, []pred, string) {
	b := in.model.selection(j.sess())
	var conds []pred
	var text []string
	if slices.ContainsFunc(seen[1:], func(s *joinSrc) bool { return s.model != nil }) && !j.t.one(3) { // correlated
		a, o := j.column(seen[:1], false), j.column(seen[1:], false)
		left := columnOf{name: a.column().name, free: a.column().name == "id"}
		if j.t.one(2) {
			left.table = in.name
		}
		right := columnOf{name: o.column().name, table: o.src.name, free: true}
		conds = append(conds, pred{columnAs[int64](left).EqCol(columnAs[int64](right)), func(e env) truth { return compareSQL(e.at(a), "=", e.at(o)) }, fmt.Sprintf("%v = %v", left, right)})
	}
	// MariaDB 11.8 can lose an equality of two columns of a derived table next to a NOT EXISTS
	// with two equalities.
	risky := len(conds) > 0 && j.target.traits.name == "mariadb" && slices.ContainsFunc(seen[1:], func(s *joinSrc) bool { return s.sub != nil })
	if j.t.one(2) && !risky {
		conds = append(conds, j.condition(in, seen, depth-1))
	}
	for _, c := range conds {
		b.filter(c.p)
		text = append(text, c.text)
	}
	return b, conds, in.table + " where " + strings.Join(text, " and ")
}

func (j *joinRun) existsPred(srcs []*joinSrc, depth int) pred {
	in, seen := j.inner(srcs)
	b, conds, text := j.subConds(in, seen, depth)
	if j.t.one(2) {
		b.project("1")
	}
	p := b.exists()
	return pred{p, func(e env) truth { return truthOf(len(j.subRows(in, conds, e)) > 0) }, "exists (" + text + ")"}
}

func (j *joinRun) inPred(own *joinSrc, srcs []*joinSrc, depth int, named func(colAt) columnOf) pred {
	in, seen := j.inner(srcs)
	b, conds, text := j.subConds(in, seen, depth)
	item := colAt{in, in.col(oneOf(j.t, "rank", "qty"))}
	b.project(j.sql(item))
	c := j.column(srcs, false)
	name := named(c)
	neg := j.t.one(3)
	p := columnAs[int64](name).InSubquery(b.subquery())
	if neg {
		p = columnAs[int64](name).NotInSubquery(b.subquery())
	}
	return pred{p, func(e env) truth {
		out := no
		for _, x := range j.subRows(in, conds, e) {
			out = max(out, compareSQL(e.at(c), "=", x.at(item)))
		}
		if neg {
			return yes - out
		}
		return out
	}, fmt.Sprintf("%v in (not %t) (%s of %s)", name, neg, item, text)}
}

// addJoin joins another table to those that are there.
func (j *joinRun) addJoin() {
	t := j.t
	var s *joinSrc
	var eq [][2]colAt // the columns that a relation joins on
	before := j.sources
	// A table that a relation of one that is there leads to, or any other.
	var from *joinSrc
	if withModel := slices.DeleteFunc(slices.Clone(before), func(s *joinSrc) bool { return s.model == nil }); !t.one(6) {
		from = withModel[t.n(len(withModel))]
		rel := from.model.rels[t.n(len(from.model.rels))]
		if rel.link != nil {
			s = &joinSrc{schema: rel.link, rows: j.st.tables[rel.link.table].rows}
			eq = append(eq, [2]colAt{{s, rel.linkOwner}, {from, rel.ownerCol}})
		} else {
			s = &joinSrc{schema: rel.target.schema, model: rel.target, rows: j.st.tables[rel.target.table].rows}
			eq = append(eq, [2]colAt{{s, rel.targetCol}, {from, rel.ownerCol}})
		}
	} else {
		m := relModels[t.n(len(relModels))]
		s = &joinSrc{schema: m.schema, model: m, rows: j.st.tables[m.table].rows}
	}
	for _, l := range before { // from a join table on to its other side
		if l.model == nil && t.one(2) {
			var rels []*relation
			for _, m := range relModels {
				for _, rel := range m.rels {
					if rel.link == l.schema {
						rels = append(rels, rel)
					}
				}
			}
			rel := rels[t.n(len(rels))]
			s = &joinSrc{schema: rel.target.schema, model: rel.target, rows: j.st.tables[rel.target.table].rows}
			eq = [][2]colAt{{{s, rel.targetCol}, {l, rel.linkTarget}}}
		}
	}
	s.name = s.table
	taken := slices.ContainsFunc(before, func(o *joinSrc) bool { return o.name == s.table })
	s.how = t.n(3)
	if s.how == 1 && taken {
		s.how = 0
	}
	if s.how == 2 && s.model == nil {
		s.how = 0
	}
	if s.how != 1 {
		s.name = oneOf(t, "x", "j", "sub") + fmt.Sprint(len(before))
	}
	if s.how == 2 {
		j.readSub(s)
	}
	s.kind = oneOf(t, query.InnerJoin, query.LeftJoin, query.LeftJoin, query.InnerJoin, query.RightJoin, query.FullJoin, query.CrossJoin)
	if s.kind == query.FullJoin && !j.target.traits.features.Has(dialect.FeatFullJoin) {
		s.kind = query.LeftJoin
	}
	if s.kind == query.CrossJoin && (len(s.rows) > 12 || len(before) > 1 || s.how == 2 && false) {
		s.kind = query.InnerJoin
	}
	if s.kind != query.CrossJoin {
		if len(eq) == 0 {
			o := before[t.n(len(before))]
			if o.model == nil {
				o = before[0]
			}
			name := oneOf(t, "rank", "qty")
			eq = append(eq, [2]colAt{{s, s.col(name)}, {o, o.col("rank")}})
		}
		a, b := eq[0][0], eq[0][1]
		n := int64(t.n(4))
		if t.one(2) {
			a, b = b, a
		}
		s.on = onCond{j.sql(a) + " = " + j.sql(b), nil, func(e env) truth { return sqlEqual(e.at(a), e.at(b)) }}
		if s.model != nil {
			extra, was := colAt{s, s.col(oneOf(t, "rank", "qty"))}, s.on.ok
			switch t.n(5) {
			case 1:
				s.on = onCond{s.on.sql + " AND " + extra.String() + " > ?", []any{n}, func(e env) truth { return min(was(e), compareSQL(e.at(extra), ">", n)) }}
			case 2:
				if s.kind == query.FullJoin { // Postgres has no FULL JOIN for that
					break
				}
				if s.kind == query.RightJoin && j.target.traits.name == "mysql" { // MySQL 9.7 can lose its matches after a left join
					break
				}
				s.on = onCond{s.on.sql + " AND " + extra.String() + " IS NULL OR " + extra.String() + " = ?", []any{n}, func(e env) truth {
					return max(min(was(e), truthOf(e.at(extra) == nil)), compareSQL(e.at(extra), "=", n))
				}}
			case 3:
				base := colAt{j.base, j.base.col("rank")}
				if s.how != 2 { // the arguments of JoinSubquery take no columns
					col := columnAs[int64](columnOf{name: "rank", table: map[bool]string{true: j.base.name}[t.one(2)]})
					s.on = onCond{s.on.sql + " AND " + extra.String() + " <= ?", []any{col}, func(e env) truth { return min(was(e), compareSQL(e.at(extra), "<=", e.at(base))) }}
				}
			}
		}
	}
	j.sources = append(j.sources, s)
	if len(j.joined()) > 2000 { // after a write of more rows than one statement can bind
		j.sources = before
	}
}

// readSub makes s a subquery of some rows of its table.
func (j *joinRun) readSub(s *joinSrc) {
	t := j.t
	s.sub = &subRead{limit: -1}
	for range t.n(3) {
		s.sub.where = append(s.sub.where, t.where(s.schema, t.one(2)))
	}
	s.rows = slices.DeleteFunc(slices.Clone(s.rows), func(x row) bool {
		return slices.ContainsFunc(s.sub.where, func(w loadWhere) bool { return w.ok(x) != yes })
	})
	if len(s.keys) == 1 && s.cols[s.keys[0]].kind == kindInt && t.one(3) {
		s.sub.order, s.sub.limit = append(t.order(s.schema, 1), orderBy{col: s.keys[0]}), t.n(4)
		if j.target.traits.name == "mysql" {
			// Next to a source of one row at most, 9.7 can read the argument of a condition in
			// place of a NULL of an outer join.
			s.sub.limit = max(2, s.sub.limit)
		}
		slices.SortFunc(s.rows, func(a, b row) int { return compareBy(s.sub.order, a, b) })
		s.rows = s.rows[:min(len(s.rows), s.sub.limit)]
	}
}

// subquery is what readSub made.
func (s *joinSrc) subquery(sess liteorm.Session) query.Subquery {
	sub := s.model.selection(sess)
	for _, w := range s.sub.where {
		sub.where(w.sql, w.args...)
	}
	for _, o := range s.sub.order {
		sub.orderBy(relOrder(s.schema, o, ""))
	}
	if s.sub.limit >= 0 {
		sub.limit(s.sub.limit)
	}
	return sub.subquery()
}

func sqlEqual(a, b val) truth {
	if a == nil || b == nil {
		return unknown
	}
	return truthOf(sameKey(a, b))
}

func (s *joinSrc) String() string {
	out := fmt.Sprintf("%s %s how %d as %s on %q %v", s.kind, s.table, s.how, s.name, s.on.sql, s.on.args)
	if s.sub != nil {
		out += fmt.Sprintf(" sub %v order %v limit %d", s.sub.where, s.sub.order, s.sub.limit)
	}
	return out
}

// join writes the joins of the query to b.
func (j *joinRun) join(b joinBuilder, sess liteorm.Session) {
	for _, s := range j.sources[1:] {
		switch s.how {
		case 0:
			b.joinAs(s.kind, s.name, s.table, s.on.sql, s.on.args)
		case 1:
			b.joinTable(s.kind, s.table, s.on.sql, s.on.args)
		case 2:
			b.joinSub(s.kind, s.name, s.subquery(sess), s.on.sql, s.on.args)
		}
	}
}

// joined gives the rows of the joins.
func (j *joinRun) joined() []env {
	var out []env
	for _, x := range j.base.rows {
		out = append(out, env{{j.base, x}})
	}
	for i, s := range j.sources[1:] {
		var next []env
		hit := make([]bool, len(s.rows))
		for _, e := range out {
			found := false
			for k, x := range s.rows {
				at := append(slices.Clip(e), bound{s, x})
				if s.kind == query.CrossJoin || s.on.ok(at) == yes {
					found, hit[k] = true, true
					next = append(next, at)
				}
			}
			if !found && (s.kind == query.LeftJoin || s.kind == query.FullJoin) {
				next = append(next, append(slices.Clip(e), bound{s, nil}))
			}
		}
		if s.kind == query.RightJoin || s.kind == query.FullJoin {
			for k, x := range s.rows {
				if !hit[k] {
					var e env
					for _, o := range j.sources[:i+1] {
						e = append(e, bound{o, nil})
					}
					next = append(next, append(e, bound{s, x}))
				}
			}
		}
		out = next
	}
	return out
}

// term is a term of the order of a joined query.
type term struct {
	orderBy
	t    func() query.OrderTerm
	val  func(group []env) val
	text string
}

// joinStep runs a query on several tables.
func (r *relRunner) joinStep(ctx context.Context, sess liteorm.Session, t *tape) error {
	m := relModels[t.n(len(relModels))]
	r.on = sess
	j := &joinRun{relRunner: r, t: t, base: &joinSrc{schema: m.schema, name: m.table, model: m, rows: r.st.tables[m.table].rows}}
	j.sources = []*joinSrc{j.base}
	terminal := oneOf(t, "all", "count", "first", "exists", "iter", "pluck", "into", "group", "aggregate", "repo", "into", "pluck")
	from, cte := m.table, false
	if terminal != "repo" && t.one(5) {
		j.readSub(j.base)
		j.base.name = "d"
		if cte = t.one(2); cte {
			j.base.name = "c"
		}
		from = fmt.Sprintf("(%s where %v order %v limit %d) as %s", m.table, j.base.sub.where, j.base.sub.order, j.base.sub.limit, j.base.name)
	}
	for range t.n(4) {
		if len(j.sources) < 3 {
			j.addJoin()
		}
	}
	for _, s := range j.sources[1:] {
		j.outer = j.outer || s.kind == query.RightJoin || s.kind == query.FullJoin
	}
	if j.outer && slices.Contains([]string{"all", "first", "iter", "repo"}, terminal) {
		terminal = "into"
	}
	var conds []pred
	for range t.n(3) {
		conds = append(conds, j.condition(j.base, j.sources, 2))
	}
	var rows []env
	for _, e := range j.joined() {
		if !slices.ContainsFunc(conds, func(c pred) bool { return c.ok(e) != yes }) {
			rows = append(rows, e)
		}
	}
	b := m.selection(sess)
	if j.base.sub != nil {
		make := m.fromSub
		if cte {
			make = m.fromCTE
		}
		b = make(sess, j.base.name, j.base.subquery(sess))
	}
	j.join(b, sess)
	for _, c := range conds {
		b.filter(c.p)
	}
	var text []string
	for _, c := range conds {
		text = append(text, c.text)
	}
	describe := func(rest string) {
		r.logf("%s: %s from %s joins %v filter %q %s", sessName(sess), terminal, from, j.sources[1:], text, rest)
	}

	distinct := t.one(4) && slices.Contains([]string{"all", "iter", "pluck", "into", "count"}, terminal)
	limit, offset := -1, 0
	if t.one(3) {
		limit = t.n(5)
	}
	if t.one(5) {
		offset = t.n(4)
	}
	if distinct && r.target.traits.name == "mariadb" { // it can skip rows before DISTINCT when it knows the values
		offset = 0
	}
	page := func() {
		if limit >= 0 {
			b.limit(limit)
		}
		if offset > 0 {
			b.offset(offset)
		}
	}
	if distinct {
		b.distinct()
	}

	if terminal == "count" || terminal == "exists" || terminal == "aggregate" { // they leave out an order and a page
		for _, o := range j.orderTerms(nil, distinct, true) {
			b.orderBy(o.t())
		}
		page()
	}
	switch terminal {
	case "count":
		want := int64(len(rows))
		if distinct {
			var seen []row
			for _, e := range rows {
				if x := j.baseRow(e); !slices.ContainsFunc(seen, func(o row) bool { return sameRow(o, x) }) {
					seen = append(seen, x)
				}
			}
			want = int64(len(seen))
		}
		describe(fmt.Sprintf("distinct %t limit %d offset %d", distinct, limit, offset))
		got, err := b.count(ctx)
		if err == nil && got != want {
			err = fmt.Errorf("Count is %d, want %d", got, want)
		}
		return err
	case "exists":
		describe("")
		got, err := b.found(ctx)
		if err == nil && got != (len(rows) > 0) {
			err = fmt.Errorf("Exists is %t, and there are %d rows", got, len(rows))
		}
		return err
	case "aggregate":
		return j.aggregateStep(ctx, b, rows, describe)
	case "group":
		return j.groupStep(ctx, b, rows, describe, limit, offset, page)
	case "repo":
		return j.repoStep(ctx, sess, conds, rows, describe)
	}

	var items []item
	var c colAt
	switch terminal {
	case "pluck":
		c = j.column(j.sources, t.one(3))
		if c.column().kind != kindString && c.column().kind != kindInt {
			c = colAt{j.base, j.base.col("rank")}
		}
		items = []item{{name: c.column().name, of: c, val: func(g []env) val { return g[0].at(c) }}}
	case "into":
		items = j.items(rows)
	}
	order := j.orderTerms(items, distinct, terminal == "all" || terminal == "iter" || terminal == "first")
	var shown []string
	for _, o := range order {
		b.orderBy(o.t())
		shown = append(shown, o.text)
	}
	if terminal == "first" {
		limit = -1
	}
	page()

	keyed := make([]keyedRow, 0, len(rows))
	for _, e := range rows {
		var k keyedRow
		if items == nil {
			k.out = m.asRead(j.baseRow(e))
		}
		for _, it := range items {
			k.out = append(k.out, it.val([]env{e}))
		}
		for _, o := range order {
			k.sort = append(k.sort, o.val([]env{e}))
		}
		if distinct && slices.ContainsFunc(keyed, func(o keyedRow) bool { return sameRow(o.out, k.out) }) {
			continue
		}
		keyed = append(keyed, k)
	}
	compare := func(a, b row) int { return compareTerms(order, a, b) }
	var what []string
	for _, it := range items {
		what = append(what, it.text)
	}
	describe(fmt.Sprintf("distinct %t order %q limit %d offset %d of %v", distinct, shown, limit, offset, what))
	var got []row
	var err error
	switch terminal {
	case "all":
		got, err = b.all(ctx)
	case "iter":
		got, err = b.each(ctx)
	case "first":
		var x row
		if x, err = b.first(ctx); classify(err) == errNoRows {
			err = nil
		} else {
			got = []row{x}
		}
		limit = 1
	case "pluck":
		name := j.named(c, true)
		if name.table == "" && len(j.sources) > 1 {
			name.table = c.src.name
		}
		got, err = b.pluck(ctx, c, name)
	case "into":
		got, err = b.into(ctx, items)
	}
	if err != nil {
		return err
	}
	return checkList(keyed, compare, offset, limit, got)
}

func compareTerms(order []term, a, b row) int {
	for i, o := range order {
		if c := o.compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return 0
}

// baseRow is the row of the query's own table, of NULLs when there is none.
func (j *joinRun) baseRow(e env) row {
	if e[0].row == nil {
		return make(row, len(j.base.cols))
	}
	return e[0].row
}

// items makes the select list of Into.
func (j *joinRun) items(rows []env) []item {
	t := j.t
	var out []item
	free := []string{"a", "b", "rank", "c", "qty", "s", "name"}
	for range 1 + t.n(4) {
		i := t.n(len(free))
		name := free[i]
		free = slices.Delete(free, i, i+1)
		text := name == "s" || name == "name"
		c := j.column(j.sources, text)
		if (c.column().kind == kindString) != text {
			free = append(free, name)
			continue
		}
		val := func(g []env) val { return g[0].at(c) }
		if c.column().name == name && !t.one(4) {
			n := columnOf{name: name, table: c.src.name, text: text}
			out = append(out, item{name, n.expr, val, c, false, c.String()})
			continue
		}
		sql := j.sql(c) + " AS " + quotedName(j.on, name)
		out = append(out, item{name, func() query.Expr { return query.RawExpr(sql) }, val, c, true, sql})
	}
	if t.one(4) {
		in, seen := j.inner(j.sources)
		b, conds, text := j.subConds(in, seen, 1)
		out = append(out, item{"e", func() query.Expr { return b.existsAs("e") }, func(g []env) val {
			return int64(boolInt(len(j.subRows(in, conds, g[0])) > 0))
		}, colAt{}, true, "exists " + text})
	}
	if t.one(5) { // the rank of a row among those of its part
		part, by := j.column(j.sources, false), j.column(j.sources, false)
		p, o := j.named(part, false), j.named(by, false)
		desc, nulls := t.one(2), placed(by, t.n(3))
		sorted := orderBy{desc: desc, nulls: nulls}
		out = append(out, item{"w", func() query.Expr {
			return query.Rank().Over(query.NewWindow().PartitionBy(p.expr()).OrderBy(o.order(desc, nulls)), "w")
		}, func(g []env) val {
			n := int64(1)
			for _, e := range rows {
				if sameVal(e.at(part), g[0].at(part)) && sorted.compare(e.at(by), g[0].at(by)) < 0 {
					n++
				}
			}
			return n
		}, colAt{}, true, fmt.Sprintf("rank by %v desc %t nulls %d in %v", o, desc, nulls, p)})
	}
	if len(out) == 0 {
		c := colAt{j.base, j.base.col("qty")}
		out = append(out, item{"qty", columnOf{name: "qty", table: j.base.name}.expr, func(g []env) val { return g[0].at(c) }, c, false, "qty"})
	}
	return out
}

func quotedName(sess liteorm.Session, name string) string {
	return string(sess.Dialect().QuoteIdent(nil, name))
}

// orderTerms makes the order of a query that selects items, or the rows of the base.
func (j *joinRun) orderTerms(items []item, distinct, whole bool) []term {
	t := j.t
	var out []term
	for range t.n(3) {
		o := orderBy{desc: t.one(2), nulls: t.n(3)}
		var c colAt
		switch {
		case distinct && whole:
			c = j.column(j.sources[:1], t.one(3))
		case !whole && t.one(3):
			// A name of the select list that is a column of the base too.
			it := items[t.n(len(items))]
			if it.of.src == nil || !slices.Contains([]string{"rank", "qty", "name"}, it.name) {
				continue
			}
			c = colAt{j.base, j.base.col(it.name)}
			if distinct {
				c = it.of
			}
		case distinct:
			it := items[t.n(len(items))]
			if it.of.src == nil {
				continue
			}
			c = it.of
		default:
			c = j.column(j.sources, t.one(3))
			if c.src.table == "rel_desks" && t.one(3) {
				c.col = slices.IndexFunc(c.src.cols, func(c column) bool { return c.name == "org_id" }) // see placed
			}
		}
		if k := c.column().kind; k != kindString && k != kindInt {
			continue
		}
		o.nulls = placed(c, o.nulls)
		if distinct && !j.target.traits.features.Has(dialect.FeatNullsOrder) {
			o.nulls = 0 // it sorts by an expression, which isn't in the select list
		}
		name := j.named(c, true)
		val := func(g []env) val { return g[0].at(c) }
		if name.table == "" {
			// The select list has a name that hides the column.
			if i := slices.IndexFunc(items, func(it item) bool { return it.as && it.name == name.name }); i >= 0 {
				if items[i].of.src == nil {
					continue
				}
				val, c = items[i].val, items[i].of
			} else if distinct && items != nil && name.free {
				continue
			}
		}
		if slices.ContainsFunc(out, func(x term) bool { return strings.HasSuffix(x.text, " of "+c.String()) }) {
			continue
		}
		if t.one(6) && !distinct && c.column().notnull && c.src == j.base && !j.outer {
			o.nulls = 0
			sql := j.sql(c)
			if o.desc {
				sql += " DESC"
			}
			out = append(out, term{o, func() query.OrderTerm { return query.RawOrderTerm(sql) }, val, sql + " of " + c.String()})
			continue
		}
		out = append(out, term{o, func() query.OrderTerm { return name.order(o.desc, o.nulls) }, val, fmt.Sprintf("%v desc %t nulls %d of %s", name, o.desc, o.nulls, c)})
	}
	return out
}

// aggregateStep reads a column of all the rows as one value.
func (j *joinRun) aggregateStep(ctx context.Context, b joinBuilder, rows []env, describe func(string)) error {
	c := j.column(j.sources, false)
	name := j.named(c, len(j.sources) == 1)
	fn := oneOf(j.t, "sum", "min", "max", "count", "avg")
	describe(fmt.Sprintf("%s of %v", fn, name))
	want := aggregateOf(fn, c, rows)
	if want == nil {
		want = int64(0)
		if fn == "avg" {
			want = average(0)
		}
	}
	got, err := b.aggregate(ctx, fn, name)
	if err == nil && !sameVal(want, got) {
		err = fmt.Errorf("the result is %s, want %s", showVal(got), showVal(want))
	}
	return err
}

func aggregateOf(fn string, c colAt, rows []env) val {
	var sum, least, most, n int64
	for _, e := range rows {
		v, ok := e.at(c).(int64)
		if !ok {
			continue
		}
		if n == 0 {
			least, most = v, v
		}
		n++
		sum, least, most = sum+v, min(least, v), max(most, v)
	}
	switch {
	case fn == "count":
		return n
	case n == 0:
		return nil
	case fn == "sum":
		return sum
	case fn == "min":
		return least
	case fn == "max":
		return most
	}
	return average(float64(sum) / float64(n))
}

// groupStep reads aggregates of groups of rows.
func (j *joinRun) groupStep(ctx context.Context, b joinBuilder, rows []env, describe func(string), limit, offset int, page func()) error {
	t := j.t
	var by []colAt
	var items []item
	var shown []string
	for _, name := range []string{"rank", "qty", "name"}[:1+t.n(3)] {
		c := j.column(j.sources, name == "name")
		if c.column().name != name || t.one(4) {
			continue
		}
		by = append(by, c)
		n := j.named(c, true)
		b.groupBy(n.expr())
		shown = append(shown, fmt.Sprint(n))
		if !t.one(4) {
			sel := columnOf{name: name, table: c.src.name, text: name == "name"}
			items = append(items, item{name, sel.expr, func(g []env) val { return g[0].at(c) }, c, false, c.String()})
		}
	}
	if len(by) == 0 {
		c := colAt{j.base, j.base.col("rank")}
		by = append(by, c)
		b.groupBy(columnOf{name: "rank", table: j.base.name}.expr())
		shown = append(shown, "rank of the base")
	}
	for _, alias := range []string{"a", "b", "c"}[:1+t.n(3)] {
		c := j.column(j.sources, false)
		n := j.named(c, len(j.sources) == 1)
		fn := oneOf(t, "count", "sum", "min", "max")
		e := map[string]func(query.Column[int64], string) query.Expr{"count": query.CountAs[int64], "sum": query.SumAs[int64], "min": query.MinAs[int64], "max": query.MaxAs[int64]}[fn]
		items = append(items, item{alias, func() query.Expr { return e(columnAs[int64](n), alias) }, func(g []env) val { return aggregateOf(fn, c, g) }, colAt{}, true, fn + " " + c.String() + " AS " + alias})
	}
	var groups [][]env
	for _, e := range rows {
		i := slices.IndexFunc(groups, func(g []env) bool {
			return !slices.ContainsFunc(by, func(c colAt) bool { return !sameVal(g[0].at(c), e.at(c)) })
		})
		if i < 0 {
			i = len(groups)
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], e)
	}
	most := -1
	if t.one(4) {
		most = 1 + t.n(2)
		b.having("COUNT(*) > ?", most)
		groups = slices.DeleteFunc(groups, func(g []env) bool { return len(g) <= most })
	}
	if t.one(4) {
		describe(fmt.Sprintf("Count by %v having %d", shown, most))
		got, err := b.count(ctx)
		if err == nil && got != int64(len(groups)) {
			err = fmt.Errorf("Count is %d, want %d groups", got, len(groups))
		}
		return err
	}
	var order []term
	var orders []string
	for _, c := range by {
		if t.one(2) {
			continue
		}
		if slices.ContainsFunc(order, func(o term) bool { return o.text == c.String() }) {
			continue
		}
		o, name := orderBy{desc: t.one(2), nulls: placed(c, t.n(3))}, j.named(c, true)
		order = append(order, term{o, nil, func(g []env) val { return g[0].at(c) }, c.String()})
		b.orderBy(name.order(o.desc, o.nulls))
		orders = append(orders, fmt.Sprintf("%v desc %t nulls %d", name, o.desc, o.nulls))
	}
	if t.one(3) { // by an aggregate
		it := items[len(items)-1]
		o, name := orderBy{desc: t.one(2), nulls: t.n(3)}, columnOf{name: it.name, free: true}
		order = append(order, term{o, nil, it.val, it.text})
		b.orderBy(name.order(o.desc, o.nulls))
		orders = append(orders, fmt.Sprintf("%v desc %t nulls %d", name, o.desc, o.nulls))
	}
	page()
	keyed := make([]keyedRow, len(groups))
	for i, g := range groups {
		for _, it := range items {
			keyed[i].out = append(keyed[i].out, it.val(g))
		}
		for _, o := range order {
			keyed[i].sort = append(keyed[i].sort, o.val(g))
		}
	}
	var what []string
	for _, it := range items {
		what = append(what, it.text)
	}
	describe(fmt.Sprintf("by %q having %d order %q limit %d offset %d of %v", shown, most, orders, limit, offset, what))
	got, err := b.into(ctx, items)
	if err != nil {
		return err
	}
	return checkList(keyed, func(a, b row) int { return compareTerms(order, a, b) }, offset, limit, got)
}

// repoStep reads the rows of the base by a repository with the joins in a scope.
func (j *joinRun) repoStep(ctx context.Context, sess liteorm.Session, conds []pred, rows []env, describe func(string)) error {
	m, t := j.base.model, j.t
	scope := liveRows
	if m.soft >= 0 {
		scope = oneOf(t, liveRows, liveRows, allRows, deletedRows)
	}
	var want []keyedRow
	for _, e := range rows {
		if scope == allRows || m.live(e[0].row) == (scope == liveRows) {
			want = append(want, keyedRow{out: m.asRead(e[0].row)})
		}
	}
	count := t.one(3)
	paths := t.paths(m, 2)
	describe(fmt.Sprintf("scope %v count %t preload %v", scope, count, paths))
	got, n, err := m.selection(sess).byRepo(ctx, sess, scope, paths, count, func(b joinBuilder) {
		j.join(b, sess)
		for _, c := range conds {
			b.filter(c.p)
		}
	})
	if err != nil {
		return err
	}
	if count {
		if n != int64(len(want)) {
			return fmt.Errorf("Count is %d, want %d", n, len(want))
		}
		return nil
	}
	out := make([]row, got.Len())
	for i := range out {
		out[i] = m.load(got.Index(i))
	}
	if err := checkList(want, func(a, b row) int { return 0 }, 0, -1, out); err != nil {
		return err
	}
	c := &loadCheck{st: j.st, nullAsZero: j.nullAsZero, taken: map[uintptr]string{}}
	for i := range out {
		if err := c.check(m, got.Index(i), planOf(paths), fmt.Sprintf("%s[%d]", m.typ.Name(), i)); err != nil {
			return err
		}
	}
	return nil
}
