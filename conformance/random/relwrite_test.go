package random_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

// relWords are the texts of the columns that aren't keys.
var relWords = []string{"a", "b", "", "Ab", "it's"}

// newKey makes a key for a new row of m, of few enough that one is often taken. It is zero
// for a key that the database assigns.
func (t *tape) newKey(m *relModel) val {
	switch m.typ {
	case reflect.TypeFor[Person]():
		return oneOf(t, "ann", "bob", "cid", "Ann", "dee", "eve", "f'g", "h i", "", "ümit")
	case reflect.TypeFor[Grant]():
		return grantKey(oneOf(t, "x", "y", "<z>"), t.n(3))
	case reflect.TypeFor[Skill]():
		return uuidOf(1 + t.n(9))
	}
	return m.cols[m.keys[0]].zero()
}

// fillKey sets the key of a new row x. That of a Ward has a foreign key, which x has.
func (t *tape) fillKey(m *relModel, x row) {
	if m.typ == reflect.TypeFor[Ward]() {
		x[m.keys[1]] = uuidOf(1 + t.n(3))
		return
	}
	x[m.keys[0]] = t.newKey(m)
}

// sameID tells whether two rows have the same primary key.
func (s *schema) sameID(x, y row) bool {
	return !slices.ContainsFunc(s.keys, func(k int) bool { return !sameKey(x[k], y[k]) })
}

// lacksKey tells whether a part of the primary key of x is zero.
func (s *schema) lacksKey(x row) bool {
	return slices.ContainsFunc(s.keys, func(k int) bool { return s.cols[k].isZeroKey(x[k]) })
}

func grantKey(a string, b int) val {
	return fromGo(kindJSON, reflect.ValueOf(GrantKey{a, b}))
}

func uuidOf(n int) val {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte{byte(n), byte(n >> 8), byte(n >> 16)}).String()
}

// strangeKey is a key like those of the column that no row has.
func strangeKey(m *relModel, i int) val {
	switch m.typ {
	case reflect.TypeFor[Person]():
		return fmt.Sprintf("nobody %d", i)
	case reflect.TypeFor[Grant]():
		return grantKey("none", 1000+i)
	case reflect.TypeFor[Skill]():
		return uuidOf(10_000 + i)
	case reflect.TypeFor[Desk]():
		return uint64(500_000_000 + i)
	}
	return int64(500_000_000 + i)
}

// stranger is a row that no table has and that refers to none.
func (r *relRunner) stranger(m *relModel, i int) row {
	out := make(row, len(m.cols))
	for c := range out {
		out[c] = m.cols[c].zero()
	}
	for _, rel := range m.rels {
		if rel.kind == orm.RelBelongsTo {
			out[rel.ownerCol] = fitKey(&m.cols[rel.ownerCol], r.strangeRef(rel, i))
		}
	}
	out[m.keys[0]] = strangeKey(m, i)
	if m.typ == reflect.TypeFor[Ward]() {
		out[m.keys[1]] = uuidOf(20_000 + i)
	}
	if c := slices.IndexFunc(m.cols, func(c column) bool { return c.name == "slug" }); c >= 0 {
		out[c] = fmt.Sprintf("nowhere %d", i)
	}
	return out
}

func (r *relRunner) strangeRef(rel *relation, i int) val {
	if !rel.byKey() {
		return fmt.Sprintf("nowhere %d", i)
	}
	return strangeKey(rel.target, i)
}

// fitKey is the key v as the column c holds it.
func fitKey(c *column, v val) val {
	switch x := v.(type) {
	case uint64:
		if c.kind == kindInt {
			return int64(x)
		}
	case int64:
		if c.kind == kindUint {
			return uint64(x)
		}
	}
	return v
}

// ref makes a foreign key for rel, a belongs-to: that of a row, one that no row has, or none.
func (r *relRunner) ref(t *tape, rel *relation) val {
	c := &rel.owner.cols[rel.ownerCol]
	rows := r.st.tables[rel.target.table].rows
	switch t.n(6) {
	case 0:
		return c.zero()
	case 1:
		if t.one(3) {
			return fitKey(c, r.strangeRef(rel, t.n(3)))
		}
	}
	if len(rows) == 0 {
		return c.zero()
	}
	return fitKey(c, rows[t.n(len(rows))][rel.targetCol])
}

// newRow makes a row of m, with a key that the database is to assign where it does that.
func (r *relRunner) newRow(t *tape, m *relModel) row {
	out := make(row, len(m.cols))
	for i := range m.cols {
		c := &m.cols[i]
		switch c.name {
		case "name":
			out[i] = oneOf(t, relWords...)
		case "rank":
			if out[i] = nil; !t.one(3) {
				out[i] = int64(t.n(4))
			}
		case "qty":
			out[i] = int64(t.n(4))
		case "slug":
			out[i] = oneOf(t, "main", "side", "third", "", "Main")
		case "owner_type":
			out[i] = oneOf(t, "rel_orgs", "rel_desks", "main", "")
		case "owner_id":
			if out[i] = nil; !t.one(4) {
				owners := r.st.tables[oneOf(t, "rel_orgs", "rel_desks")].rows
				if len(owners) > 0 {
					out[i] = keyOf(owners[t.n(len(owners))][0])
				}
			}
		default:
			out[i] = c.zero()
		}
	}
	for _, rel := range m.rels {
		if rel.kind == orm.RelBelongsTo {
			out[rel.ownerCol] = r.ref(t, rel)
		}
	}
	t.fillKey(m, out)
	return out
}

func (s *schema) structOf(r row) reflect.Value {
	v := reflect.New(s.typ)
	s.store(v.Elem(), s.asRead(r))
	return v
}

func (r *relRunner) taken(m *relModel, x row) bool {
	return slices.ContainsFunc(r.st.tables[m.table].rows, func(y row) bool { return m.sameID(x, y) })
}

// expectClass checks the error of a write that should fail with want.
func expectClass(err error, want errClass) error {
	if got := classify(err); got != want {
		return fmt.Errorf("the error is %q (%v), want %q", got, err, want)
	}
	return nil
}

// createStep inserts a row.
func (r *relRunner) createStep(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	m := relModels[t.n(len(relModels))]
	x := r.newRow(t, m)
	v, key := m.structOf(x), m.keys[0]
	r.logf("%s: create %s %s", sessName(sess), m.typ.Name(), showRow(x))
	want := noError
	if !m.cols[key].auto && r.taken(m, x) {
		want = errUnique
	}
	err := m.create(ctx, sess, v.Interface())
	if err := expectClass(err, want); err != nil || want != noError {
		return want, err
	}
	got := m.load(v.Elem())
	if m.cols[key].auto {
		if m.cols[key].isZero(got[key]) || r.taken(m, got) {
			return noError, fmt.Errorf("the new row has the key %s", showVal(got[key]))
		}
		x[key] = got[key]
	}
	if !sameRow(m.asRead(x), got) {
		return noError, fmt.Errorf("the struct holds %s, want %s", showRow(got), showRow(x))
	}
	tab := r.st.tables[m.table]
	tab.rows = append(tab.rows, x)
	return noError, nil
}

// changeStep updates, deletes or restores a row.
func (r *relRunner) changeStep(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	m := relModels[t.n(len(relModels))]
	tab := r.st.tables[m.table]
	if len(tab.rows) == 0 {
		return noError, nil
	}
	i := t.n(len(tab.rows))
	x := tab.rows[i]
	v := m.structOf(x)
	var err error
	switch how := t.n(4); {
	case how == 0 && m.live(x):
		fresh := r.newRow(t, m)
		for _, k := range m.keys {
			fresh[k] = x[k]
		}
		v = m.structOf(fresh)
		r.logf("%s: update %s %s", sessName(sess), m.typ.Name(), showRow(fresh))
		if t.one(2) { // the relations of the struct aren't written
			held := reflect.MakeSlice(reflect.SliceOf(m.typ), 1, 1)
			held.Index(0).Set(v.Elem())
			paths := t.paths(m, 3)
			r.logf("  with %v", paths)
			if err := m.preload(ctx, sess, held, paths, false); err != nil {
				return noError, err
			}
			v = held.Index(0).Addr()
		}
		err = m.update(ctx, sess, v.Interface())
		tab.rows[i] = fresh
	case how == 1 && m.soft >= 0 && m.live(x), how == 2 && m.soft >= 0 && m.live(x):
		r.logf("%s: delete %s %s", sessName(sess), m.typ.Name(), showRow(x))
		err = m.del(ctx, sess, v.Interface())
		x = x.clone()
		x[m.soft] = r.st.now
		tab.rows[i] = x
	case !m.live(x) && how != 3:
		r.logf("%s: restore %s %s", sessName(sess), m.typ.Name(), showRow(x))
		err = m.restore(ctx, sess, v.Interface())
		x = x.clone()
		x[m.soft] = nil
		tab.rows[i] = x
	default:
		r.logf("%s: remove %s %s", sessName(sess), m.typ.Name(), showRow(x))
		err = m.forceDelete(ctx, sess, v.Interface())
		tab.rows = slices.Delete(slices.Clone(tab.rows), i, i+1)
	}
	return noError, err
}

// noteFriends writes to the join table that has a column of its own.
func (r *relRunner) noteFriends(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	tab := r.st.tables["rel_friends"]
	n := int64(t.n(4))
	r.logf("%s: rank the friends without one %d", sessName(sess), n)
	for i, l := range tab.rows {
		if l[2] == nil {
			tab.rows[i] = row{l[0], l[1], n}
		}
	}
	q := fmt.Sprintf("UPDATE rel_friends SET %s = %d WHERE %[1]s IS NULL", sess.Dialect().QuoteIdent(nil, "rank"), n)
	_, err := sess.Exec(ctx, q)
	return noError, err
}

// assocStep changes or counts the links of an owner.
func (r *relRunner) assocStep(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	var rels []*relation
	for _, m := range relModels {
		for _, rel := range m.rels {
			if rel.kind != orm.RelBelongsTo {
				rels = append(rels, rel)
			}
		}
	}
	rel := rels[t.n(len(rels))]
	p, c := rel.owner, rel.target
	verb := oneOf(t, "Attach", "Replace", "Detach", "Clear", "Count")
	owners := r.st.tables[p.table].rows
	var x row
	odd := t.n(24)
	switch {
	case len(owners) == 0 || odd == 1:
		x = r.stranger(p, 0)
	default:
		x = owners[t.n(len(owners))]
		if t.one(2) { // one that has some
			if i := slices.IndexFunc(owners, func(o row) bool { return len(r.st.related(rel, o[rel.ownerCol])) > 0 }); i >= 0 {
				x = owners[i]
			}
		}
		x = x.clone()
	}
	if odd == 2 {
		x[rel.ownerCol] = p.cols[rel.ownerCol].zero()
		if p.typ == reflect.TypeFor[Grant]() {
			x[rel.ownerCol] = grantKey("", 0)
		}
	}
	owner := p.structOf(x)
	if odd == 3 {
		owner = reflect.Zero(reflect.PointerTo(p.typ))
	}

	stored := r.st.tables[c.table].rows
	var rows []row
	var targets []reflect.Value
	refused := false
	key := c.keys[0]
	if rel.link != nil {
		key = rel.targetCol
	}
	add := func(y row, fresh bool) {
		if fresh && rel.kind != orm.RelManyToMany && t.one(3) { // a struct with a link that the row doesn't have
			y = y.clone()
			y[rel.targetCol] = fitKey(&c.cols[rel.targetCol], x[rel.ownerCol])
		}
		rows, targets = append(rows, c.asRead(y)), append(targets, c.structOf(y))
	}
	if verb != "Clear" && verb != "Count" {
		most := 4
		if !rel.many() {
			most = 2
		}
		for range t.n(most + 1) {
			if len(stored) > 0 {
				add(stored[t.n(len(stored))], true)
			}
		}
		switch t.n(24) {
		case 1:
			add(r.stranger(c, 1), true)
		case 2:
			if verb != "Detach" {
				y := r.stranger(c, 2)
				if y[key] = c.cols[key].zero(); c.typ == reflect.TypeFor[Grant]() {
					y[key] = grantKey("", 0)
				}
				if c.typ == reflect.TypeFor[Skill]() {
					y[key] = uuid.Nil.String()
				}
				add(y, false)
				refused = true
			}
		case 3:
			targets, rows = append(targets, reflect.Zero(reflect.PointerTo(c.typ))), append(rows, nil)
			refused = true
		case 4:
			if r.target.traits.name != "mssql" || rel.link == nil { // more than a statement can bind
				if verb == "Attach" && t.one(2) {
					verb = "Replace"
				}
				for i := range 880 + 60*t.n(20) {
					add(r.stranger(c, i), false)
				}
			}
		}
	}
	for _, y := range rows {
		if y != nil && verb != "Detach" && slices.Contains([]val{"", grantKey("", 0), uuid.Nil.String(), int64(0), uint64(0)}, y[key]) {
			refused = true
		}
	}
	ownerKey := x[rel.ownerCol]
	zeroOwner := slices.Contains([]val{"", grantKey("", 0), uuid.Nil.String(), int64(0), uint64(0)}, ownerKey)
	switch {
	case odd == 3:
		refused = true
	case rel.link == nil && len(c.keys) > 1 && (verb == "Replace" || verb != "Clear" && verb != "Count" && len(targets) > 0):
		refused = true // it finds the rows by a key of one column
	case zeroOwner && (verb == "Attach" && len(targets) > 0 || verb == "Replace"):
		refused = true
	}

	funcs := rel.link != nil && (verb == "Attach" || verb == "Detach") && t.one(3)
	var shown []string
	for i, y := range rows {
		if i < 12 && y != nil {
			shown = append(shown, showRow(y))
		}
	}
	if odd == 3 {
		r.logf("%s: %s.%s of a nil owner to %d %v", sessName(sess), rel, verb, len(rows), shown)
	} else {
		r.logf("%s: %s.%s (function %t) of %s to %d %v", sessName(sess), rel, verb, funcs, showRow(x), len(rows), shown)
	}

	// What it should do.
	want, n := noError, int64(0)
	after := make([]row, len(rows))
	copy(after, rows)
	next := r.st.clone()
	switch {
	case refused:
		want = errRefused
	case rel.link != nil:
		n = next.linkRows(rel, verb, ownerKey, rows)
	default:
		var ok bool
		if n, ok = next.pointRows(rel, verb, ownerKey, rows, after); !ok {
			want = errNotNull
		}
	}
	if verb == "Count" {
		n = r.st.liveRelated(rel, ownerKey)
	}
	if !r.nullAsZero && c.typ == reflect.TypeFor[Desk]() && want == noError {
		// A plain field can't read the NULL that a detached row has.
		for _, y := range next.tables[c.table].rows {
			if y[c.col("org_id")] == nil {
				r.logf("skipped")
				return noError, nil
			}
		}
	}

	var err error
	var got int64
	if funcs {
		call := rel.attach
		if verb == "Detach" {
			call = rel.detach
		}
		err = call(ctx, sess, owner.Interface(), targets)
	} else {
		a, e := rel.assoc(sess, owner.Interface())
		if e != nil {
			return noError, e
		}
		switch verb {
		case "Attach":
			err = a.attach(ctx, targets)
		case "Detach":
			err = a.detach(ctx, targets)
		case "Replace":
			err = a.replace(ctx, targets)
		case "Clear":
			err = a.clear(ctx)
		case "Count":
			got, err = a.count(ctx)
		}
	}
	if err := expectClass(err, want); err != nil {
		return noError, err
	}
	if want != noError {
		copy(after, rows)
	} else {
		r.st.tables = next.tables
	}
	if verb == "Count" && got != n && want == noError {
		return want, fmt.Errorf("Count is %d, want %d", got, n)
	}
	if odd != 3 {
		if now := p.load(owner.Elem()); !sameRow(p.asRead(x), now) {
			return want, fmt.Errorf("the owner changed: %s", showRow(now))
		}
	}
	for i, y := range after {
		if y == nil {
			continue
		}
		if now := c.load(targets[i].Elem()); !sameRow(c.asRead(y), now) {
			return want, fmt.Errorf("target %d holds %s, want %s", i, showRow(now), showRow(y))
		}
	}
	if want != noError || verb == "Count" || zeroOwner || odd == 3 {
		return want, nil
	}
	a, err := rel.assoc(sess, owner.Interface())
	if err != nil {
		return want, err
	}
	if got, err = a.count(ctx); err != nil {
		return want, err
	}
	if n := r.st.liveRelated(rel, ownerKey); got != n {
		return want, fmt.Errorf("Count is %d after it, want %d", got, n)
	}
	return want, nil
}

// liveRelated counts the rows related to owner that aren't deleted.
func (st *state) liveRelated(rel *relation, owner val) int64 {
	n := int64(0)
	for _, y := range st.related(rel, owner) {
		if rel.target.live(y) {
			n++
		}
	}
	return n
}

// linkRows does to the join table of rel what verb does.
func (st *state) linkRows(rel *relation, verb string, owner val, targets []row) int64 {
	tab := st.tables[rel.link.table]
	is := func(l row) bool { return sameKey(l[rel.linkOwner], owner) }
	named := func(l row) bool {
		return slices.ContainsFunc(targets, func(y row) bool { return sameKey(y[rel.targetCol], l[rel.linkTarget]) })
	}
	switch verb {
	case "Clear":
		tab.rows = slices.DeleteFunc(tab.rows, is)
	case "Detach":
		tab.rows = slices.DeleteFunc(tab.rows, func(l row) bool { return is(l) && named(l) })
	case "Replace":
		tab.rows = slices.DeleteFunc(tab.rows, func(l row) bool { return is(l) && !named(l) })
	}
	if verb == "Attach" || verb == "Replace" {
		for _, y := range targets {
			st.addLink(rel, owner, y[rel.targetCol])
		}
	}
	return 0
}

func (st *state) addLink(rel *relation, owner, target val) {
	tab := st.tables[rel.link.table]
	if slices.ContainsFunc(tab.rows, func(l row) bool {
		return sameKey(l[rel.linkOwner], owner) && sameKey(l[rel.linkTarget], target)
	}) {
		return
	}
	l := make(row, len(rel.link.cols))
	l[rel.linkOwner] = fitKey(&rel.link.cols[rel.linkOwner], owner)
	l[rel.linkTarget] = fitKey(&rel.link.cols[rel.linkTarget], target)
	tab.rows = append(tab.rows, l)
}

// pointRows does to the rows of the target of rel what verb does, and to the structs in after.
// It reports whether the database takes it.
func (st *state) pointRows(rel *relation, verb string, owner val, targets, after []row) (int64, bool) {
	tab, c := st.tables[rel.target.table], rel.target
	key, fk := c.keys[0], rel.targetCol
	is := func(y row) bool { return sameKey(y[fk], owner) && (rel.poly < 0 || y[rel.poly] == rel.polyVal) }
	named := func(y row) bool {
		return slices.ContainsFunc(targets, func(x row) bool { return sameKey(x[key], y[key]) })
	}
	ok := true
	unlink := func(y row) row {
		y = y.clone()
		y[fk] = nil
		if rel.poly >= 0 {
			y[rel.poly] = ""
		}
		ok = ok && !c.cols[fk].notnull
		return y
	}
	link := func(y row) row {
		y = y.clone()
		y[fk] = fitKey(&c.cols[fk], owner)
		if rel.poly >= 0 {
			y[rel.poly] = rel.polyVal
		}
		return y
	}
	for i, y := range tab.rows {
		switch {
		case verb == "Clear" && is(y), verb == "Detach" && is(y) && named(y), verb == "Replace" && is(y) && !named(y):
			tab.rows[i] = unlink(y)
		case (verb == "Attach" || verb == "Replace") && named(y):
			tab.rows[i] = link(y)
		}
	}
	if !ok {
		return 0, false
	}
	for i, y := range targets {
		switch verb {
		case "Attach", "Replace":
			after[i] = link(y)
		case "Detach": // what the row has now
			j := slices.IndexFunc(tab.rows, func(x row) bool { return sameKey(x[key], y[key]) })
			ok := y.clone()
			if j >= 0 {
				ok[fk] = tab.rows[j][fk]
				if rel.poly >= 0 {
					ok[rel.poly] = tab.rows[j][rel.poly]
				}
			} else {
				ok[fk] = nil
				if rel.poly >= 0 {
					ok[rel.poly] = ""
				}
			}
			after[i] = ok
		}
	}
	return 0, true
}

// graphNode is a struct of a graph for CreateWithRelations.
type graphNode struct {
	m      *relModel
	v      reflect.Value // a pointer to the struct
	before row
	owner  *graphNode // for a has-many or has-one child
	rel    *relation
	linked bool // a many-to-many target that has a row already, or should
	kids   []*graphEdge
	path   string
}

type graphEdge struct {
	rel  *relation
	node *graphNode
}

func (r *relRunner) newNode(t *tape, m *relModel, path string) *graphNode {
	x := r.newRow(t, m)
	if m.cols[m.keys[0]].auto && t.one(5) { // an insert ignores it
		x[m.keys[0]] = fitKey(&m.cols[m.keys[0]], int64(400_000_000+t.n(3)))
	}
	return &graphNode{m: m, v: m.structOf(x), before: m.asRead(x), path: path}
}

// graphStep inserts a row with those that its relation fields hold.
func (r *relRunner) graphStep(ctx context.Context, sess liteorm.Session, t *tape) (errClass, error) {
	m := relModels[t.n(len(relModels))]
	root := r.newNode(t, m, m.typ.Name())
	budget := 9
	refused := false
	all := []*graphNode{root}
	for queue := []*graphNode{root}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if at.linked {
			continue // its fields aren't looked at
		}
		sv := at.v.Elem()
		for _, rel := range at.m.rels {
			fv := sv.FieldByIndex(rel.index)
			if rel.kind == orm.RelBelongsTo {
				fk := &at.m.cols[rel.ownerCol]
				none := fk.isZero(at.before[rel.ownerCol]) || fk.typ.Kind() == reflect.Pointer && fk.isZeroKey(at.before[rel.ownerCol])
				if !none && t.one(8) || none && t.one(80) {
					// Only the key counts, whatever the struct says.
					other := r.newNode(t, rel.target, "").v
					other.Elem().Field(1).SetString("not written")
					if fv.Kind() == reflect.Pointer {
						fv.Set(other)
					} else {
						fv.Set(other.Elem())
					}
					if none && (at.rel == nil || at.rel.targetCol != rel.ownerCol) {
						refused = true
					}
				}
				continue
			}
			if !t.one(3) {
				continue
			}
			count := 1
			if rel.many() {
				count = 1 + t.n(3)
				fv.Set(reflect.MakeSlice(fv.Type(), 0, count))
			}
			for range count {
				if budget--; budget < 0 {
					break
				}
				path := fmt.Sprintf("%s.%s", at.path, rel.field)
				var kid *graphNode
				if rel.link != nil {
					kid = r.linkNode(t, rel, all, fv, path)
				} else {
					kid = r.newNode(t, rel.target, path)
					kid.owner, kid.rel = at, rel
				}
				known := slices.Contains(all, kid)
				if rel.many() {
					el := kid.v
					if fv.Type().Elem().Kind() != reflect.Pointer {
						fv.Set(reflect.Append(fv, el.Elem()))
						el = fv.Index(fv.Len() - 1).Addr()
						kid.v = el
					} else {
						fv.Set(reflect.Append(fv, el))
					}
				} else if fv.Kind() == reflect.Pointer {
					fv.Set(kid.v)
				} else {
					if kid.v.Elem().IsZero() {
						kid.v.Elem().Field(1).SetString("b")
						kid.before[1] = "b"
					}
					fv.Set(kid.v.Elem())
					kid.v = fv.Addr()
				}
				at.kids = append(at.kids, &graphEdge{rel, kid})
				if !known {
					all = append(all, kid)
					queue = append(queue, kid)
				}
			}
		}
	}
	r.logf("%s: create with relations %s", sessName(sess), showGraph(root, "", map[*graphNode]bool{}))

	// The rows go in level by level.
	want := noError
	next := r.st.clone()
	zeroRef := false
	check := func(class errClass) {
		if want == noError {
			want = class
		}
	}
	var inserted []*graphNode
	level := []*graphNode{root}
	queued := map[*graphNode]bool{root: true}
	for len(level) > 0 && want == noError {
		var below []*graphNode
		for _, n := range level {
			inserted = append(inserted, n)
			if n.owner != nil && !n.owner.m.cols[n.rel.ownerCol].auto && n.owner.m.cols[n.rel.ownerCol].isZeroKey(n.owner.before[n.rel.ownerCol]) {
				check(errRefused)
				break
			}
			if n.m.auto() < 0 {
				x := n.before.clone()
				if n.owner != nil {
					if x[n.rel.targetCol] = n.owner.before[n.rel.ownerCol]; n.owner.m.cols[n.rel.ownerCol].auto { // not known yet
						x[n.rel.targetCol] = int64(-1 - slices.Index(all, n.owner))
					}
				}
				tab := next.tables[n.m.table]
				if slices.ContainsFunc(tab.rows, func(y row) bool { return n.m.sameID(x, y) }) {
					check(errUnique)
					break
				}
				tab.rows = append(tab.rows, x)
			}
			for _, e := range n.kids {
				if !queued[e.node] && !e.node.linked {
					queued[e.node] = true
					below = append(below, e.node)
				}
			}
		}
		level = below
	}
	if want == noError {
		for _, n := range inserted {
			for _, e := range n.kids {
				if e.rel.link == nil {
					continue
				}
				kid := e.node
				ck := &kid.m.cols[e.rel.targetCol]
				zeroRef = zeroRef || !ck.auto && ck.isZeroKey(kid.before[e.rel.targetCol])
				if kid.linked && !slices.ContainsFunc(next.tables[kid.m.table].rows, func(x row) bool { return sameKey(x[e.rel.targetCol], kid.before[e.rel.targetCol]) }) {
					check(errNoRows)
				}
			}
		}
	}
	if refused {
		want = errRefused
	}
	err := m.createWithRelations(ctx, sess, root.v.Interface())
	if zeroRef && want != errRefused && err != nil && classify(err) == errRefused {
		want = errRefused // which of two errors comes first doesn't matter
	} else if zeroRef && want == noError {
		return noError, fmt.Errorf("a link to a zero key was written: %v", err)
	}
	if err := expectClass(err, want); err != nil {
		return noError, err
	}
	if want != noError {
		if sess == liteorm.Session(r.db) {
			for _, n := range all {
				if now := n.m.load(n.v.Elem()); !sameRow(n.keyed(), n.onlyKeys(now)) {
					return want, fmt.Errorf("%s holds %s after the error, and had %s", n.path, showRow(now), showRow(n.before))
				}
			}
		} else if want == errRefused {
			want = errNoRows // a part of it may be written, so the transaction has to end
		}
		return want, nil
	}
	// What the structs hold is what the rows should.
	next = r.st.clone()
	for _, n := range all {
		now := n.m.load(n.v.Elem())
		exp := n.before.clone()
		if !n.linked {
			key := n.m.keys[0]
			if n.m.cols[key].auto {
				if n.m.cols[key].isZero(now[key]) {
					return want, fmt.Errorf("%s has no key", n.path)
				}
				exp[key] = now[key]
			}
			if n.owner != nil {
				exp[n.rel.targetCol] = fitKey(&n.m.cols[n.rel.targetCol], n.owner.m.load(n.owner.v.Elem())[n.rel.ownerCol])
				if n.rel.poly >= 0 {
					exp[n.rel.poly] = n.rel.polyVal
				}
			}
			next.tables[n.m.table].rows = append(next.tables[n.m.table].rows, exp)
		}
		if !sameRow(exp, now) {
			return want, fmt.Errorf("%s holds %s, want %s", n.path, showRow(now), showRow(exp))
		}
	}
	for _, n := range inserted {
		for _, e := range n.kids {
			if e.rel.link != nil {
				next.addLink(e.rel, n.m.load(n.v.Elem())[e.rel.ownerCol], e.node.m.load(e.node.v.Elem())[e.rel.targetCol])
			}
		}
	}
	r.st.tables = next.tables
	return want, nil
}

// isZeroKey tells whether v is the zero value of a key.
func (c *column) isZeroKey(v val) bool {
	return slices.Contains([]val{"", grantKey("", 0), uuid.Nil.String(), int64(0), uint64(0)}, v)
}

func (n *graphNode) keyed() row { return n.onlyKeys(n.before) }

// onlyKeys is x with its key and the columns that the call fills in, which it puts back.
func (n *graphNode) onlyKeys(x row) row {
	out := row{}
	for _, k := range n.m.keys {
		out = append(out, x[k])
	}
	if n.rel != nil {
		out = append(out, x[n.rel.targetCol])
		if n.rel.poly >= 0 {
			out = append(out, x[n.rel.poly])
		}
	}
	return out
}

// linkNode makes a many-to-many target: a row that exists, one that doesn't, a new one, or
// one that the graph has already where the field holds pointers.
func (r *relRunner) linkNode(t *tape, rel *relation, all []*graphNode, fv reflect.Value, path string) *graphNode {
	c := rel.target
	auto := c.cols[c.keys[0]].auto
	switch t.n(5) {
	case 0:
		if auto {
			n := r.newNode(t, c, path)
			n.before[c.keys[0]] = c.cols[c.keys[0]].zero()
			c.store(n.v.Elem(), n.before)
			return n
		}
	case 1:
		if fv.Type().Elem().Kind() == reflect.Pointer {
			var same []*graphNode
			for _, n := range all {
				if n.m == c {
					same = append(same, n)
				}
			}
			if len(same) > 0 {
				return same[t.n(len(same))]
			}
		}
	}
	x := r.newRow(t, c)
	rows := r.st.tables[c.table].rows
	from := r.stranger(c, 7)
	if len(rows) > 0 && !t.one(12) {
		from = rows[t.n(len(rows))]
	}
	for _, k := range append(slices.Clone(c.keys), rel.targetCol) {
		x[k] = from[k]
	}
	x[1] = "not written"
	n := &graphNode{m: c, v: c.structOf(x), before: c.asRead(x), linked: true, path: path}
	if c.lacksKey(x) {
		n.linked = false // it stands for a new row
	}
	return n
}

func showGraph(n *graphNode, indent string, seen map[*graphNode]bool) string {
	if seen[n] {
		return "again " + n.path
	}
	seen[n] = true
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", n.m.typ.Name(), showRow(n.before))
	if n.linked {
		b.WriteString(" linked")
	}
	for _, e := range n.kids {
		fmt.Fprintf(&b, "\n\t%s  %s: %s", indent, e.rel.field, showGraph(e.node, indent+"  ", seen))
	}
	return b.String()
}
