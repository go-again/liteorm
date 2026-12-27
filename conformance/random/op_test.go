package random_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// verb is the call an operation makes.
type verb string

const (
	ormCreate         verb = "Create"
	ormCreateBatch    verb = "CreateInBatches"
	ormCreateIfAbsent verb = "CreateIfAbsent"
	ormSave           verb = "Save"
	ormUpdate         verb = "Update"
	ormUpdates        verb = "Updates"
	ormDelete         verb = "Delete"
	ormForceDelete    verb = "ForceDelete"
	ormRestore        verb = "Restore"
	ormDeleteMatching verb = "DeleteMatching"
	ormFirstOrCreate  verb = "FirstOrCreate"
	ormFirstOrInit    verb = "FirstOrInit"
	ormUpsert         verb = "Upsert"
	ormUpsertBatch    verb = "UpsertInBatches"
	ormBatchIfAbsent  verb = "CreateInBatchesIfAbsent"
	ormGet            verb = "Get"
	ormGetByKeys      verb = "GetByKeys"
	ormFind           verb = "Find"
	ormFirst          verb = "First"
	ormCount          verb = "Count"
	ormExists         verb = "Exists"
	ormFindInBatches  verb = "FindInBatches"

	queryInsert          verb = "query.Insert"
	queryInsertMany      verb = "query.InsertMany"
	queryInsertIfAbsent  verb = "query.InsertIfAbsent"
	queryRepoUpdate      verb = "query.Repo.Update"
	queryRepoDelete      verb = "query.Repo.Delete"
	queryGet             verb = "query.Get"
	queryFind            verb = "query.Find"
	queryUpsert          verb = "query.Upsert"
	queryUpsertMany      verb = "query.UpsertMany"
	queryManyIfAbsent    verb = "query.InsertManyIfAbsent"
	queryUpdate          verb = "query.Update"
	queryUpdateReturning verb = "query.Update.Returning"
	queryDelete          verb = "query.Delete"
	queryDeleteReturning verb = "query.Delete.Returning"
	queryAll             verb = "query.All"
	queryFirst           verb = "query.First"
	queryCount           verb = "query.Count"
	queryExists          verb = "query.Exists"
	queryIter            verb = "query.Iter"
	queryPluck           verb = "query.Pluck"
	querySum             verb = "query.Sum"
	queryAvg             verb = "query.Avg"
	queryMin             verb = "query.Min"
	queryMax             verb = "query.Max"
	queryCountCol        verb = "query.CountCol"
	queryGroup           verb = "query.GroupBy"
	querySet             verb = "query.Union"
	queryCTE             verb = "query.WithCTE"
	queryDerived         verb = "query.FromSubquery"
	queryRaw             verb = "query.RawWithMarkers"

	queryInsertFrom          verb = "query.InsertFrom"
	queryInsertFromReturning verb = "query.InsertFrom.Returning"

	transaction verb = "Transaction"
)

// deleted is the soft-delete scope of a view.
type deleted int

const (
	liveRows deleted = iota
	allRows
	deletedRows
)

// clauseKind is the way a condition gets into a view.
type clauseKind int

const (
	byWhere clauseKind = iota
	byFilter
	byScope
)

type clause struct {
	kind clauseKind
	cond *cond
}

type orderTerm struct {
	col   int
	desc  bool
	nulls int // 1 NullsFirst, 2 NullsLast
}

type assignment struct {
	col int
	how string // "to", "null", "inc", "dec", "expr" (col2 + val), "proposed" (the row's value + the proposed one)
	val val
	c2  int
}

// op is one operation. Which fields count depends on its verb.
type op struct {
	verb    verb
	schema  *schema
	clauses []clause
	scope   deleted
	order   []orderTerm
	limit   int // -1 for none
	offset  int // -1 for none
	sel     []int
	omit    []int
	rows    []row // what the structs hold that a write passes
	keys    []row // the keys of a lookup: the values of the key columns
	target  []int // the columns of a conflict
	update  []int // DoUpdate, and the columns of Updates
	nothing bool  // DoNothing
	sets    []assignment
	batch   int
	stop    int // an iteration ends after so many rows, -1 for never
	col     int // the column of an aggregate or Pluck
	col2    int // the column a group is made by
	// distinct is a Distinct on the set operation, counted that of its Count instead of All.
	distinct, counted bool
	arms              [][]clause // the other sides of a set operation
	setKinds          []string   // how each of arms is added: Union and so on
	body              []*op      // of a transaction
	fail              bool       // the callback of the transaction returns an error at its end

	cancel      int           // the context ends at this statement, 0 for never
	cancelAfter bool          // after the statement, not before it
	cancelWait  time.Duration // so long after it began
	cancelBegin bool          // only the context the transaction begins with
	conds       []*cond       // of FirstOrCreate and FirstOrInit

	from *insertFrom // of InsertFrom
}

// outcome is what an operation gave back.
type outcome struct {
	class   errClass
	err     error
	n       val // a count, or an aggregate
	ok      val // a bool result
	rows    []row
	ordered bool
	structs []row // what the structs hold after a write
	skipped bool
	code    string
}

// model gives an operation access to its Go type.
type model interface {
	migrate(ctx context.Context, sess liteorm.Session) error
	run(ctx context.Context, sess liteorm.Session, o *op) outcome
	dump(ctx context.Context, sess liteorm.Session) ([]row, error)
	subquery(sess liteorm.Session, col string, c *cond) (query.Subquery, string)
	exists(sess liteorm.Session, c *cond, outer *schema) (query.Predicate, string)
	rowsFrom(sess liteorm.Session, src *source) (query.Subquery, string)
	describe() *schema
}

type modelOf[T any] struct{ s *schema }

func (m modelOf[T]) describe() *schema { return m.s }

func (m modelOf[T]) migrate(ctx context.Context, sess liteorm.Session) error {
	return orm.AutoMigrate[T](ctx, sess)
}

func (m modelOf[T]) name() string { return m.s.typ.Name() }

func (m modelOf[T]) dump(ctx context.Context, sess liteorm.Session) ([]row, error) {
	names := make([]string, len(m.s.cols))
	for i, c := range m.s.cols {
		names[i] = string(sess.Dialect().QuoteIdent(nil, c.name))
	}
	got, err := query.Raw[T](ctx, sess, "SELECT "+strings.Join(names, ", ")+" FROM "+string(sess.Dialect().QuoteIdent(nil, m.s.table)))
	return m.load(got), err
}

func (m modelOf[T]) load(vs []T) []row {
	out := make([]row, len(vs))
	for i := range vs {
		out[i] = m.s.load(reflect.ValueOf(&vs[i]).Elem())
	}
	return out
}

func (m modelOf[T]) one(v *T) row { return m.s.load(reflect.ValueOf(v).Elem()) }

func (m modelOf[T]) make(r row) *T {
	v := new(T)
	m.s.store(reflect.ValueOf(v).Elem(), r)
	return v
}

func (m modelOf[T]) subquery(sess liteorm.Session, col string, c *cond) (query.Subquery, string) {
	quoted := string(sess.Dialect().QuoteIdent(nil, col))
	b := query.Select[T](sess).Project(quoted)
	text := fmt.Sprintf("query.Select[%s](db).Project(%s)", m.name(), quoteGo(quoted))
	if c != nil {
		p, t := c.predicate(m.s, sess, false)
		b, text = b.Filter(p), text+".Filter("+t+")"
	}
	return b, text
}

func (m modelOf[T]) exists(sess liteorm.Session, c *cond, outer *schema) (query.Predicate, string) {
	icol, ocol := &m.s.cols[c.icol], &outer.cols[c.col]
	b := query.Select[T](sess).Project("1").Filter(query.Col[any](icol.name).EqCol(query.Col[any](ocol.name).Of(outer.ownName())))
	text := fmt.Sprintf("query.Select[%s](db).Project(\"1\").Filter(query.Col[any](%q).EqCol(query.Col[any](%q).Of(%q)))", m.name(), icol.name, ocol.name, outer.ownName())
	if c.icond != nil {
		p, t := c.icond.predicate(m.s, sess, true)
		b, text = b.Filter(p), text+".Filter("+t+")"
	}
	if c.neg {
		return query.NotExists(b), "query.NotExists(" + text + ")"
	}
	return query.Exists(b), "query.Exists(" + text + ")"
}

func classify(err error) errClass {
	switch {
	case err == nil:
		return noError
	case errors.Is(err, errAbort):
		return errCallback
	case errors.Is(err, liteorm.ErrNoRows):
		return errNoRows
	case errors.Is(err, liteorm.ErrUnique):
		return errUnique
	case errors.Is(err, liteorm.ErrNotNull):
		return errNotNull
	case errors.Is(err, liteorm.ErrCheck):
		return errCheck
	case errors.Is(err, liteorm.ErrForeignKey):
		return errForeignKey
	case errors.Is(err, query.ErrUnfilteredWrite):
		return errUnfiltered
	}
	if s := err.Error(); strings.Contains(s, "cannot affect row a second time") || strings.Contains(s, "UPDATE or DELETE the same row more than once") {
		return errTwice
	}
	if strings.Contains(err.Error(), "Incorrect datetime value: ''") {
		return errEmptyTime
	}
	if s := err.Error(); strings.HasPrefix(s, "orm: ") || strings.HasPrefix(s, "query: ") || strings.HasPrefix(s, "liteorm: ") {
		return errRefused
	}
	return errClass("another error: " + err.Error())
}

var errAbort = errors.New("the callback gives up")

func names(s *schema, cols []int) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = s.cols[c].name
	}
	return out
}

func quoted(ss []string) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(out, ", ")
}

func (m modelOf[T]) orderTerm(o orderTerm) (query.OrderTerm, string) {
	c := &m.s.cols[o.col]
	col, text := query.Col[any](c.name), fmt.Sprintf("query.Col[any](%q)", c.name)
	t := query.Asc(col)
	if o.desc {
		t, text = query.Desc(col), "query.Desc("+text+")"
	} else {
		text = "query.Asc(" + text + ")"
	}
	switch o.nulls {
	case 1:
		return t.NullsFirst(), text + ".NullsFirst()"
	case 2:
		return t.NullsLast(), text + ".NullsLast()"
	}
	return t, text
}

// view builds the repository view that o runs on.
func (m modelOf[T]) view(sess liteorm.Session, o *op) (*orm.Repo[T], string) {
	r := orm.NewRepo[T](sess)
	text := fmt.Sprintf("orm.NewRepo[%s](db)", m.name())
	for _, c := range o.clauses {
		var args []any
		var lits []string
		switch c.kind {
		case byWhere:
			frag := trailingComment(c.cond, c.cond.sqlText(m.s, sess, "", &args, &lits))
			r = r.Where(frag, args...)
			text += ".Where(" + strings.Join(append([]string{quoteGo(frag)}, lits...), ", ") + ")"
		case byFilter:
			p, t := c.cond.predicate(m.s, sess, false)
			r, text = r.Filter(p), text+".Filter("+t+")"
		case byScope:
			if c.cond.raw {
				frag := trailingComment(c.cond, c.cond.sqlText(m.s, sess, "", &args, &lits))
				r = r.Scopes(func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] { return b.Where(frag, args...) })
				text += fmt.Sprintf(".Scopes(func(b *query.SelectBuilder[%s]) *query.SelectBuilder[%[1]s] { return b.Where(%s) })", m.name(), strings.Join(append([]string{quoteGo(frag)}, lits...), ", "))
				break
			}
			p, t := c.cond.predicate(m.s, sess, false)
			r = r.Scopes(func(b *query.SelectBuilder[T]) *query.SelectBuilder[T] { return b.Filter(p) })
			text += fmt.Sprintf(".Scopes(func(b *query.SelectBuilder[%s]) *query.SelectBuilder[%[1]s] { return b.Filter(%s) })", m.name(), t)
		}
	}
	switch o.scope {
	case allRows:
		r, text = r.IncludeDeleted(), text+".IncludeDeleted()"
	case deletedRows:
		r, text = r.OnlyDeleted(), text+".OnlyDeleted()"
	}
	for _, t := range o.order {
		term, s := m.orderTerm(t)
		r, text = r.OrderBy(term), text+".OrderBy("+s+")"
	}
	if o.limit >= 0 {
		r, text = r.Limit(o.limit), fmt.Sprintf("%s.Limit(%d)", text, o.limit)
	}
	if o.offset >= 0 {
		r, text = r.Offset(o.offset), fmt.Sprintf("%s.Offset(%d)", text, o.offset)
	}
	if o.sel != nil {
		r, text = r.Select(names(m.s, o.sel)...), text+".Select("+quoted(names(m.s, o.sel))+")"
	}
	if o.omit != nil {
		r, text = r.Omit(names(m.s, o.omit)...), text+".Omit("+quoted(names(m.s, o.omit))+")"
	}
	return r, text
}

// builder builds the SELECT that o runs.
func (m modelOf[T]) builder(sess liteorm.Session, o *op, clauses []clause, paged bool) (*query.SelectBuilder[T], string) {
	b, text := m.narrow(sess, query.Select[T](sess), fmt.Sprintf("query.Select[%s](db)", m.name()), m.s, clauses, false)
	if !paged {
		return b, text
	}
	return m.page(b, text, o)
}

// narrow adds clauses to b, a query on s.
func (m modelOf[T]) narrow(sess liteorm.Session, b *query.SelectBuilder[T], text string, s *schema, clauses []clause, qualify bool) (*query.SelectBuilder[T], string) {
	table := ""
	if qualify {
		table = s.rowsName()
	}
	for _, c := range clauses {
		if c.kind == byWhere {
			var args []any
			var lits []string
			frag := trailingComment(c.cond, c.cond.sqlText(s, sess, table, &args, &lits))
			b, text = b.Where(frag, args...), text+".Where("+strings.Join(append([]string{quoteGo(frag)}, lits...), ", ")+")"
			continue
		}
		p, t := c.cond.predicate(s, sess, qualify)
		b, text = b.Filter(p), text+".Filter("+t+")"
	}
	return b, text
}

// page adds the order, the limit and the offset of o to b.
func (m modelOf[T]) page(b *query.SelectBuilder[T], text string, o *op) (*query.SelectBuilder[T], string) {
	for _, t := range o.order {
		term, s := m.orderTerm(t)
		b, text = b.OrderBy(term), text+".OrderBy("+s+")"
	}
	if o.limit >= 0 {
		b, text = b.Limit(o.limit), fmt.Sprintf("%s.Limit(%d)", text, o.limit)
	}
	if o.offset >= 0 {
		b, text = b.Offset(o.offset), fmt.Sprintf("%s.Offset(%d)", text, o.offset)
	}
	return b, text
}

// assign builds an assignment of an update or an upsert.
func (m modelOf[T]) assign(a assignment) (query.Assignment, string) {
	switch m.s.cols[a.col].kind {
	case kindInt:
		return assignTo[int64](m.s, a)
	case kindUint:
		return assignTo[uint64](m.s, a)
	case kindFloat:
		return assignTo[float64](m.s, a)
	case kindString:
		return assignTo[string](m.s, a)
	case kindBool:
		return assignTo[bool](m.s, a)
	case kindTime:
		return assignTo[time.Time](m.s, a)
	}
	return assignTo[[]byte](m.s, a)
}

func assignTo[V any](s *schema, a assignment) (query.Assignment, string) {
	c := &s.cols[a.col]
	col, text := query.Col[V](c.name), fmt.Sprintf("query.Col[%s](%q)", typeName(reflect.TypeFor[V]()), c.name)
	var v V
	if a.val != nil {
		toGo(c.kind, reflect.ValueOf(&v).Elem(), a.val)
	}
	switch a.how {
	case "to":
		return col.To(v), text + ".To(" + goLit(a.val) + ")"
	case "null":
		return col.ToNull(), text + ".ToNull()"
	case "inc":
		return col.Inc(v), text + ".Inc(" + goLit(a.val) + ")"
	case "dec":
		return col.Dec(v), text + ".Dec(" + goLit(a.val) + ")"
	case "expr":
		other := query.Col[V](s.cols[a.c2].name)
		return col.ToExpr("? + ?", other, arg(a.val)), fmt.Sprintf("%s.ToExpr(\"? + ?\", query.Col[%s](%q), %s)", text, typeName(reflect.TypeFor[V]()), s.cols[a.c2].name, goArg(a.val))
	case "proposed":
		return col.ToExpr("? + ?", col, col.Proposed()), fmt.Sprintf("%s.ToExpr(\"? + ?\", %[1]s, %[1]s.Proposed())", text)
	}
	panic("unknown assignment " + a.how)
}

func (m modelOf[T]) conflict(o *op) (query.OnConflictSpec, string) {
	oc, text := query.OnConflict(names(m.s, o.target)...), "query.OnConflict("+quoted(names(m.s, o.target))+")"
	if o.nothing {
		return oc.DoNothing(), text + ".DoNothing()"
	}
	if len(o.update) > 0 {
		oc, text = oc.DoUpdate(names(m.s, o.update)...), text+".DoUpdate("+quoted(names(m.s, o.update))+")"
	}
	for _, a := range o.sets {
		as, t := m.assign(a)
		oc, text = oc.Set(as), text+".Set("+t+")"
	}
	return oc, text
}

// goKeys gives the key values with the Go type of the model's fields.
func (m modelOf[T]) goKeys(k row) ([]any, string) {
	out := make([]any, len(k))
	lits := make([]string, len(k))
	for i, v := range k {
		out[i], lits[i] = arg(v), goArg(v)
	}
	return out, strings.Join(lits, ", ")
}

func (m modelOf[T]) run(ctx context.Context, sess liteorm.Session, o *op) (out outcome) {
	defer func() {
		out.class = classify(out.err)
		if out.class != noError {
			out.rows, out.n, out.ok = nil, nil, nil
		}
	}()
	vs := make([]*T, len(o.rows))
	lits := make([]string, len(o.rows))
	for i, r := range o.rows {
		vs[i], lits[i] = m.make(r), m.s.goStruct(r)
	}
	plain := func() ([]T, string) {
		all := make([]T, len(vs))
		for i, v := range vs {
			all[i] = *v
		}
		return all, "[]" + m.name() + "{" + strings.Join(lits, ", ") + "}"
	}
	pointers := func() string {
		return "[]*" + m.name() + "{&" + strings.Join(lits, ", &") + "}"
	}
	after := func() {
		for _, v := range vs {
			out.structs = append(out.structs, m.one(v))
		}
	}
	if strings.HasPrefix(string(o.verb), "query.") {
		m.runQuery(ctx, sess, o, vs, lits, plain, after, &out)
		return out
	}
	repo, text := m.view(sess, o)
	call := func(format string, args ...any) { out.code = text + "." + fmt.Sprintf(format, args...) }
	switch o.verb {
	case ormCreate:
		call("Create(ctx, &%s)", lits[0])
		out.err = repo.Create(ctx, vs[0])
		after()
	case ormCreateBatch:
		call("CreateInBatches(ctx, %s, %d)", pointers(), o.batch)
		out.err = repo.CreateInBatches(ctx, vs, o.batch)
		after()
	case ormCreateIfAbsent:
		cols := names(m.s, o.target)
		call("CreateIfAbsent(ctx, &%s, %s)", lits[0], quoted(cols))
		out.ok, out.err = repo.CreateIfAbsent(ctx, vs[0], cols...)
		after()
	case ormSave:
		call("Save(ctx, &%s)", lits[0])
		out.err = repo.Save(ctx, vs[0])
		after()
	case ormUpdate:
		call("Update(ctx, &%s)", lits[0])
		out.err = repo.Update(ctx, vs[0])
		after()
	case ormUpdates:
		cols := names(m.s, o.update)
		call("Updates(ctx, &%s, %s)", lits[0], quoted(cols))
		out.err = repo.Updates(ctx, vs[0], cols...)
		after()
	case ormDelete:
		call("Delete(ctx, &%s)", lits[0])
		out.err = repo.Delete(ctx, vs[0])
		after()
	case ormForceDelete:
		call("ForceDelete(ctx, &%s)", lits[0])
		out.err = repo.ForceDelete(ctx, vs[0])
		after()
	case ormRestore:
		call("Restore(ctx, &%s)", lits[0])
		out.err = repo.Restore(ctx, vs[0])
		after()
	case ormDeleteMatching:
		call("DeleteMatching(ctx)")
		out.n, out.err = repo.DeleteMatching(ctx)
	case ormFirstOrCreate, ormFirstOrInit:
		ps := make([]query.Predicate, len(o.conds))
		texts := make([]string, len(o.conds))
		for i, c := range o.conds {
			ps[i], texts[i] = c.predicate(m.s, sess, false)
		}
		call("%s(ctx, &%s, %s)", o.verb, lits[0], strings.Join(texts, ", "))
		if o.verb == ormFirstOrCreate {
			out.ok, out.err = repo.FirstOrCreate(ctx, vs[0], ps...)
		} else {
			out.ok, out.err = repo.FirstOrInit(ctx, vs[0], ps...)
		}
		after()
	case ormUpsert:
		oc, t := m.conflict(o)
		call("Upsert(ctx, &%s, %s)", lits[0], t)
		out.err = repo.Upsert(ctx, vs[0], oc)
		after()
	case ormUpsertBatch:
		oc, t := m.conflict(o)
		call("UpsertInBatches(ctx, %s, %s, %d)", pointers(), t, o.batch)
		out.err = repo.UpsertInBatches(ctx, vs, oc, o.batch)
	case ormBatchIfAbsent:
		cols := names(m.s, o.target)
		call("CreateInBatchesIfAbsent(ctx, %s, %d, %s)", pointers(), o.batch, quoted(cols))
		out.n, out.err = repo.CreateInBatchesIfAbsent(ctx, vs, o.batch, cols...)
	case ormGet:
		keys, t := m.goKeys(o.keys[0])
		call("Get(ctx, %s)", t)
		var v T
		v, out.err = repo.Get(ctx, keys...)
		out.rows = []row{m.one(&v)}
	case ormGetByKeys:
		var keys row
		for _, k := range o.keys {
			keys = append(keys, k...)
		}
		ks, t := m.goKeys(keys)
		call("GetByKeys(ctx, %s)", t)
		var got []T
		got, out.err = repo.GetByKeys(ctx, ks...)
		out.rows = m.load(got)
	case ormFind:
		call("Find(ctx)")
		var got []T
		got, out.err = repo.Find(ctx)
		out.rows = m.load(got)
	case ormFirst:
		call("First(ctx)")
		var v T
		v, out.err = repo.First(ctx)
		out.rows = []row{m.one(&v)}
	case ormCount:
		call("Count(ctx)")
		out.n, out.err = repo.Count(ctx)
	case ormExists:
		call("Exists(ctx)")
		out.ok, out.err = repo.Exists(ctx)
	case ormFindInBatches:
		call("FindInBatches(ctx, %d, func(batch []%s) error { show(batch); return nil })", o.batch, m.name())
		calls := 0
		out.err = repo.FindInBatches(ctx, o.batch, func(batch []T) error {
			if calls++; calls > 1000 {
				return errors.New("FindInBatches does not end")
			}
			if len(batch) == 0 || len(batch) > o.batch {
				return fmt.Errorf("FindInBatches gave a batch of %d rows for a size of %d", len(batch), o.batch)
			}
			out.rows = append(out.rows, m.load(batch)...)
			return nil
		})
	default:
		panic("unknown verb " + o.verb)
	}
	return out
}

func (m modelOf[T]) runQuery(ctx context.Context, sess liteorm.Session, o *op, vs []*T, lits []string, plain func() ([]T, string), after func(), out *outcome) {
	repo := query.NewRepo[T](sess)
	call := func(format string, args ...any) {
		out.code = fmt.Sprintf("query.NewRepo[%s](db).", m.name()) + fmt.Sprintf(format, args...)
	}
	preds := func() ([]query.Predicate, string) {
		ps := make([]query.Predicate, len(o.clauses))
		texts := make([]string, len(o.clauses))
		for i, c := range o.clauses {
			ps[i], texts[i] = c.cond.predicate(m.s, sess, false)
		}
		return ps, strings.Join(texts, ", ")
	}
	list := func(got []T, err error) { out.rows, out.err = m.load(got), err }
	switch o.verb {
	case queryInsert:
		call("Insert(ctx, &%s)", lits[0])
		out.err = repo.Insert(ctx, vs[0])
		after()
	case queryInsertMany:
		all, t := plain()
		call("InsertMany(ctx, %s)", t)
		out.err = repo.InsertMany(ctx, all)
	case queryInsertIfAbsent:
		cols := names(m.s, o.target)
		call("InsertIfAbsent(ctx, &%s, %s)", lits[0], quoted(cols))
		out.ok, out.err = repo.InsertIfAbsent(ctx, vs[0], cols...)
		after()
	case queryRepoUpdate:
		call("Update(ctx, &%s)", lits[0])
		out.err = repo.Update(ctx, vs[0])
		after()
	case queryRepoDelete:
		keys, t := m.goKeys(o.keys[0])
		call("Delete(ctx, %s)", t)
		out.err = repo.Delete(ctx, keys...)
	case queryGet:
		keys, t := m.goKeys(o.keys[0])
		call("Get(ctx, %s)", t)
		var v T
		v, out.err = repo.Get(ctx, keys...)
		out.rows = []row{m.one(&v)}
	case queryFind:
		ps, t := preds()
		call("Find(ctx, %s)", t)
		list(repo.Find(ctx, ps...))
	case queryUpsert:
		oc, t := m.conflict(o)
		call("Upsert(ctx, &%s, %s)", lits[0], t)
		out.err = repo.Upsert(ctx, vs[0], oc)
		after()
	case queryUpsertMany:
		oc, t := m.conflict(o)
		all, lit := plain()
		call("UpsertMany(ctx, %s, %s)", lit, t)
		out.err = repo.UpsertMany(ctx, all, oc)
	case queryManyIfAbsent:
		cols := names(m.s, o.target)
		all, lit := plain()
		call("InsertManyIfAbsent(ctx, %s, %s)", lit, quoted(cols))
		out.n, out.err = repo.InsertManyIfAbsent(ctx, all, cols...)
	case queryUpdate, queryUpdateReturning:
		b := query.Update[T](sess)
		out.code = fmt.Sprintf("query.Update[%s](db)", m.name())
		for _, a := range o.sets {
			as, t := m.assign(a)
			b, out.code = b.Set(as), out.code+".Set("+t+")"
		}
		for _, c := range o.clauses {
			if c.kind == byWhere {
				var args []any
				var ls []string
				frag := trailingComment(c.cond, c.cond.sqlText(m.s, sess, "", &args, &ls))
				b, out.code = b.Where(frag, args...), out.code+".Where("+strings.Join(append([]string{quoteGo(frag)}, ls...), ", ")+")"
				continue
			}
			p, t := c.cond.predicate(m.s, sess, false)
			b, out.code = b.Filter(p), out.code+".Filter("+t+")"
		}
		if o.verb == queryUpdateReturning {
			out.code += ".Returning(ctx)"
			list(b.Returning(ctx))
			return
		}
		out.code += ".Exec(ctx)"
		out.n, out.err = b.Exec(ctx)
	case queryDelete, queryDeleteReturning:
		b := query.Delete[T](sess)
		out.code = fmt.Sprintf("query.Delete[%s](db)", m.name())
		for _, c := range o.clauses {
			if c.kind == byWhere {
				var args []any
				var ls []string
				frag := trailingComment(c.cond, c.cond.sqlText(m.s, sess, "", &args, &ls))
				b, out.code = b.Where(frag, args...), out.code+".Where("+strings.Join(append([]string{quoteGo(frag)}, ls...), ", ")+")"
				continue
			}
			p, t := c.cond.predicate(m.s, sess, false)
			b, out.code = b.Filter(p), out.code+".Filter("+t+")"
		}
		if o.verb == queryDeleteReturning {
			out.code += ".Returning(ctx)"
			list(b.Returning(ctx))
			return
		}
		out.code += ".Exec(ctx)"
		out.n, out.err = b.Exec(ctx)
	case queryInsertFrom, queryInsertFromReturning:
		m.runInsertFrom(ctx, sess, o, out, list)
	case queryRaw:
		text, args, lits := m.rawSelect(sess, o)
		out.code = fmt.Sprintf("query.RawWithMarkers[%s](%s)", m.name(), strings.Join(append([]string{"ctx", "db", quoteGo(text)}, lits...), ", "))
		list(query.RawWithMarkers[T](ctx, sess, text, args...))
	default:
		m.runSelect(ctx, sess, o, out, list)
	}
}

// boolForms are the literals of true and false that a raw select may have in the place of a
// bool, each of which a bool field reads.
var boolForms = [][2]string{{"'true'", "'false'"}, {"'t'", "'f'"}, {"'TRUE'", "'False'"}, {"'1'", "'0'"}, {"'0.50'", "'0.00'"}, {"7", "0"}, {"0.5", "0.0"}}

// rawSelect returns a select of every column, some through an expression, with the "?"
// markers of its arguments. o.stop picks the expressions: a database tells less of the type
// of one than of a column.
func (m modelOf[T]) rawSelect(sess liteorm.Session, o *op) (text string, args []any, lits []string) {
	d := sess.Dialect()
	quote := func(name string) string { return string(d.QuoteIdent(nil, name)) }
	cols := make([]string, len(m.s.cols))
	for i := range m.s.cols {
		c := &m.s.cols[i]
		name := quote(c.name)
		switch {
		case o.stop == 0:
			cols[i] = name
		case c.kind == kindBool:
			f := boolForms[o.stop%len(boolForms)]
			if c.typ.PkgPath() == "database/sql" {
				f = boolForms[o.stop%4] // sql.Null reads a bool by rules of its own
			}
			cols[i] = fmt.Sprintf("CASE %s WHEN ? THEN %s WHEN ? THEN %s END AS %s", name, f[0], f[1], name)
			args, lits = append(args, true, false), append(lits, "true", "false")
		default:
			cols[i] = fmt.Sprintf("COALESCE(%s, %s) AS %s", name, name, name)
		}
	}
	text = "SELECT " + strings.Join(cols, ", ") + " FROM " + quote(m.s.table)
	for i, c := range o.clauses {
		sep := " AND "
		if i == 0 {
			sep = " WHERE "
		}
		text += sep + "(" + c.cond.sqlText(m.s, sess, "", &args, &lits) + ")"
	}
	return text, args, lits
}

func (m modelOf[T]) runSelect(ctx context.Context, sess liteorm.Session, o *op, out *outcome, list func([]T, error)) {
	b, text := m.builder(sess, o, o.clauses, true)
	out.code = text
	switch o.verb {
	case queryAll:
		out.code += ".All(ctx)"
		list(b.All(ctx))
	case queryFirst:
		out.code += ".First(ctx)"
		var v T
		v, out.err = b.First(ctx)
		out.rows = []row{m.one(&v)}
	case queryCount:
		out.code += ".Count(ctx)"
		out.n, out.err = b.Count(ctx)
	case queryExists:
		out.code += ".Exists(ctx)"
		out.ok, out.err = b.Exists(ctx)
	case queryIter:
		out.code = fmt.Sprintf("for v, err := range %s.Iter(ctx) { show(v, err) } // stops after %d", text, o.stop)
		for v, err := range b.Iter(ctx) {
			if err != nil {
				out.err = err
				break
			}
			out.rows = append(out.rows, m.one(&v))
			if len(out.rows) == o.stop {
				break
			}
		}
	case queryPluck, querySum, queryAvg, queryMin, queryMax, queryCountCol:
		m.runColumn(ctx, o, b, out)
	case queryGroup:
		m.runGroup(ctx, o, b, out)
	case querySet:
		for i, arm := range o.arms {
			other, t := m.builder(sess, o, arm, false)
			b, out.code = combine(b, other, o.setKinds[i]), out.code+"."+o.setKinds[i]+"("+t+")"
		}
		if o.distinct {
			b, out.code = b.Distinct(), out.code+".Distinct()"
		}
		if o.counted {
			out.code += ".Count(ctx)"
			out.n, out.err = b.Count(ctx)
			return
		}
		out.code += ".All(ctx)"
		list(b.All(ctx))
	case queryCTE:
		inner, t := m.builder(sess, o, o.arms[0], false)
		b, out.code = b.WithCTE("picked", inner).From("picked"), text+".WithCTE(\"picked\", "+t+").From(\"picked\").All(ctx)"
		list(b.All(ctx))
	case queryDerived:
		inner, t := m.builder(sess, o, o.clauses, true)
		out.code = fmt.Sprintf("query.FromSubquery[%s](db, \"picked\", %s).All(ctx)", m.name(), t)
		list(query.FromSubquery[T](sess, "picked", inner).All(ctx))
	default:
		panic("unknown verb " + o.verb)
	}
}

func combine[T any](b, other *query.SelectBuilder[T], how string) *query.SelectBuilder[T] {
	switch how {
	case "Union":
		return b.Union(other)
	case "UnionAll":
		return b.UnionAll(other)
	case "Intersect":
		return b.Intersect(other)
	case "Except":
		return b.Except(other)
	}
	panic("unknown set operation " + how)
}

func (m modelOf[T]) runColumn(ctx context.Context, o *op, b *query.SelectBuilder[T], out *outcome) {
	c := &m.s.cols[o.col]
	switch c.kind {
	case kindInt:
		columnTerminal[T, int64](ctx, o, c, b, out)
	case kindUint:
		columnTerminal[T, uint64](ctx, o, c, b, out)
	case kindFloat:
		columnTerminal[T, float64](ctx, o, c, b, out)
	case kindString:
		columnTerminal[T, string](ctx, o, c, b, out)
	case kindBool:
		columnTerminal[T, bool](ctx, o, c, b, out)
	case kindTime:
		columnTerminal[T, time.Time](ctx, o, c, b, out)
	default:
		columnTerminal[T, []byte](ctx, o, c, b, out)
	}
}

func columnTerminal[T, V any](ctx context.Context, o *op, c *column, b *query.SelectBuilder[T], out *outcome) {
	vt := typeName(reflect.TypeFor[V]())
	if c.null {
		columnCall[T, *V](ctx, o, c, "*"+vt, b, out)
		return
	}
	columnCall[T, V](ctx, o, c, vt, b, out)
}

func columnCall[T, V any](ctx context.Context, o *op, c *column, vt string, b *query.SelectBuilder[T], out *outcome) {
	col := query.Col[V](c.name)
	name := strings.TrimPrefix(string(o.verb), "query.")
	out.code = fmt.Sprintf("query.%s(ctx, %s, query.Col[%s](%q))", name, out.code, vt, c.name)
	plain := func(v V, err error) {
		out.err = err
		if err == nil {
			out.n = fromGo(c.kind, reflect.ValueOf(&v).Elem())
		}
	}
	switch o.verb {
	case queryPluck:
		vs, err := query.Pluck(ctx, b, col)
		out.err = err
		for i := range vs {
			out.rows = append(out.rows, row{fromGo(c.kind, reflect.ValueOf(&vs[i]).Elem())})
		}
	case querySum:
		plain(query.Sum(ctx, b, col))
	case queryAvg:
		out.n, out.err = query.Avg(ctx, b, col)
	case queryMin:
		plain(query.Min(ctx, b, col))
	case queryMax:
		plain(query.Max(ctx, b, col))
	case queryCountCol:
		out.n, out.err = query.CountCol(ctx, b, col)
	}
}

// group is a row of a grouped query.
type group[K any] struct {
	K     K        `db:"k"`
	N     int64    `db:"n"`
	Total *float64 `db:"total"`
	Mean  *float64 `db:"mean"`
	Least *float64 `db:"least"`
	Most  *float64 `db:"most"`
}

func (m modelOf[T]) runGroup(ctx context.Context, o *op, b *query.SelectBuilder[T], out *outcome) {
	switch m.s.cols[o.col2].kind {
	case kindInt:
		groupTerminal[T, *int64](ctx, m.s, o, b, out)
	case kindString:
		groupTerminal[T, *string](ctx, m.s, o, b, out)
	default:
		groupTerminal[T, *bool](ctx, m.s, o, b, out)
	}
}

func groupTerminal[T, K any](ctx context.Context, s *schema, o *op, b *query.SelectBuilder[T], out *outcome) {
	if s.cols[o.col].kind == kindInt {
		groupInto[T, K, int64](ctx, s, o, b, out)
		return
	}
	groupInto[T, K, float64](ctx, s, o, b, out)
}

func groupInto[T, K, V any](ctx context.Context, s *schema, o *op, b *query.SelectBuilder[T], out *outcome) {
	k, v := query.Col[K](s.cols[o.col2].name), query.Col[V](s.cols[o.col].name)
	having := ""
	b = b.GroupBy(k.Expr())
	if o.stop > 0 {
		b = b.Having("COUNT(*) >= ? OR COUNT(*) = ?", o.stop, 1)
		having = fmt.Sprintf(".Having(\"COUNT(*) >= ? OR COUNT(*) = ?\", %d, 1)", o.stop)
	}
	kt, vt := typeName(reflect.TypeFor[K]()), typeName(reflect.TypeFor[V]())
	name, count := s.cols[o.col2].name, s.cols[s.keys[0]].name
	out.code = fmt.Sprintf("query.Into[%s, group[%s]](ctx, %s.GroupBy(query.Name(%q))%s, query.MinAs(query.Col[%s](%q), \"k\"), query.CountAs(query.Col[any](%q), \"n\")", s.typ.Name(), kt, out.code, name, having, kt, name, count)
	for _, f := range []string{"SumAs total", "AvgAs mean", "MinAs least", "MaxAs most"} {
		fn, alias, _ := strings.Cut(f, " ")
		out.code += fmt.Sprintf(", query.%s(query.Col[%s](%q), %q)", fn, vt, s.cols[o.col].name, alias)
	}
	out.code += ")"
	got, err := query.Into[T, group[K]](ctx, b, query.MinAs(k, "k"), query.CountAs(query.Col[any](count), "n"),
		query.SumAs(v, "total"), query.AvgAs(v, "mean"), query.MinAs(v, "least"), query.MaxAs(v, "most"))
	out.err = err
	for i := range got {
		g := &got[i]
		r := row{fromGo(s.cols[o.col2].kind, reflect.ValueOf(&g.K).Elem()), g.N}
		for _, f := range []*float64{g.Total, g.Mean, g.Least, g.Most} {
			if f == nil {
				r = append(r, nil)
			} else {
				r = append(r, *f)
			}
		}
		out.rows = append(out.rows, r)
	}
}
