package random_test

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf16"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

type condKind int

const (
	condCmp    condKind = iota // col op val
	condNull                   // col IS [NOT] NULL
	condIn                     // col [NOT] IN (vals)
	condLike                   // col LIKE pat, HasPrefix, HasSuffix, Contains
	condCols                   // col op col2
	condAnd                    // every one of subs
	condOr                     // one of subs
	condNot                    // NOT subs[0]
	condSub                    // col [NOT] IN (SELECT …)
	condExists                 // [NOT] EXISTS (SELECT …)
)

type likeKind int

const (
	likePattern likeKind = iota
	likePrefix
	likeSuffix
	likeContains
)

// cond is a condition. The same one is built from typed predicates or as raw SQL and
// evaluated on the rows in memory.
type cond struct {
	kind  condKind
	col   int
	col2  int
	op    string
	vals  []val
	neg   bool
	like  likeKind
	subs  []*cond
	raw   bool // written in SQL, with all that is below it
	form  int  // for a typed value: 0 plain, 1 a pointer, 2 a sql.Null, 3 as wide as the field
	zone  int  // the hours that the zone of a time is off UTC
	noise int  // for a raw one: which text that holds a ? but no parameter goes with it
	inner *schema
	icol  int // the column of inner that a subquery selects
	icond *cond
}

// valueRef is a value that some row holds when the operation runs.
type valueRef struct{ n, col int }

// truth is a truth value of SQL.
type truth int

const (
	no truth = iota
	unknown
	yes
)

func truthOf(b bool) truth {
	if b {
		return yes
	}
	return no
}

func (t truth) negateIf(b bool) truth {
	if b {
		return yes - t
	}
	return t
}

func holds(op string, c int) bool {
	switch op {
	case "=":
		return c == 0
	case "<>":
		return c != 0
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	case ">=":
		return c >= 0
	}
	panic("unknown operator " + op)
}

func (st *state) eval(c *cond, r row) truth {
	cmpVals := func(op string, a, b val) truth {
		if a == nil || b == nil {
			return unknown
		}
		return truthOf(holds(op, st.traits.compare(a, b)))
	}
	in := func(v val, list []val) truth {
		out := no
		for _, o := range list {
			out = max(out, cmpVals("=", v, o))
		}
		return out
	}
	switch c.kind {
	case condCmp:
		return cmpVals(c.op, r[c.col], c.vals[0])
	case condNull:
		return truthOf((r[c.col] == nil) != c.neg)
	case condIn:
		return in(r[c.col], c.vals).negateIf(c.neg)
	case condLike:
		if r[c.col] == nil || c.vals[0] == nil {
			return unknown
		}
		return truthOf(st.like(c, r[c.col].(string), c.vals[0].(string))).negateIf(c.neg)
	case condCols:
		return cmpVals(c.op, r[c.col], r[c.col2])
	case condAnd:
		out := yes
		for _, s := range c.subs {
			out = min(out, st.eval(s, r))
		}
		return out
	case condOr:
		out := no
		for _, s := range c.subs {
			out = max(out, st.eval(s, r))
		}
		return out
	case condNot:
		return yes - st.eval(c.subs[0], r)
	case condSub, condExists:
		var list []val
		for _, o := range st.tables[c.inner.table].rows {
			if c.icond != nil && st.eval(c.icond, o) != yes {
				continue
			}
			if c.kind == condExists && cmpVals("=", o[c.icol], r[c.col]) != yes {
				continue
			}
			list = append(list, o[c.icol])
		}
		if c.kind == condExists {
			return truthOf(len(list) > 0).negateIf(c.neg)
		}
		return in(r[c.col], list).negateIf(c.neg)
	}
	panic("unknown condition")
}

func (st *state) like(c *cond, s, pat string) bool {
	if st.traits.likeFoldsCase {
		s, pat = foldASCII(s), foldASCII(pat)
	}
	switch c.like {
	case likePrefix:
		return strings.HasPrefix(s, pat)
	case likeSuffix:
		return strings.HasSuffix(s, pat)
	case likeContains:
		return strings.Contains(s, pat)
	}
	if st.traits.utf16Like {
		return matchLike(utf16.Encode([]rune(s)), utf16.Encode([]rune(pat)))
	}
	return matchLike([]rune(s), []rune(pat))
}

func foldASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

func matchLike[C rune | uint16](s, pat []C) bool {
	if len(pat) == 0 {
		return len(s) == 0
	}
	switch pat[0] {
	case '%':
		for i := range len(s) + 1 {
			if matchLike(s[i:], pat[1:]) {
				return true
			}
		}
		return false
	case '_':
		return len(s) > 0 && matchLike(s[1:], pat[1:])
	}
	return len(s) > 0 && s[0] == pat[0] && matchLike(s[1:], pat[1:])
}

// noiseAnd is the noise that makes the condition a part of a longer text.
const noiseAnd = 3

// constant tells whether c is known to be true or false for every row without a look at the
// data: an empty And or Or, or IN of an empty list. A write whose conditions are all known
// to be true is refused. A raw condition counts when its text has nothing but empty lists.
func (c *cond) constant() (value, known bool) {
	if c.raw {
		return c.emptyLists()
	}
	switch c.kind {
	case condIn:
		return c.neg, len(c.vals) == 0
	case condNot:
		value, known = c.subs[0].constant()
		return !value, known
	case condAnd, condOr:
		ends := c.kind == condOr // the value of one part that decides the whole
		known = true
		for _, s := range c.subs {
			v, k := s.constant()
			if k && v == ends {
				return ends, true
			}
			known = known && k
		}
		return !ends, known
	}
	return false, false
}

// emptyLists is constant for a condition in a text.
func (c *cond) emptyLists() (value, known bool) {
	switch {
	case c.noise == noiseAnd:
		return false, false
	case c.kind == condIn:
		return c.neg, len(c.vals) == 0
	case c.kind == condNot:
		value, known = c.subs[0].emptyLists()
		return !value && known, known
	case c.kind != condAnd && c.kind != condOr || len(c.subs) == 0:
		return false, false
	}
	value = c.kind == condAnd
	for _, s := range c.subs {
		v, k := s.emptyLists()
		if !k {
			return false, false
		}
		if c.kind == condAnd {
			value = value && v
		} else {
			value = value || v
		}
	}
	return value, true
}

// sqlText writes c in SQL with ? markers and appends its arguments.
func (c *cond) sqlText(s *schema, sess liteorm.Session, table string, args *[]any, lits *[]string) string {
	quote := func(name string) string {
		q := string(sess.Dialect().QuoteIdent(nil, name))
		if table != "" {
			q = string(sess.Dialect().QuoteIdent(nil, table)) + "." + q
		}
		return q
	}
	bind := func(v val) string {
		*args = append(*args, c.inZone(arg(v)))
		*lits = append(*lits, goArg(v)+c.zoneText(v))
		return "?"
	}
	not := ""
	if c.neg {
		not = "NOT "
	}
	var out string
	switch c.kind {
	case condCmp:
		out = quote(s.cols[c.col].name) + " " + c.op + " " + bind(c.vals[0])
	case condNull:
		out = quote(s.cols[c.col].name) + " IS " + not + "NULL"
	case condIn:
		list := make([]any, len(c.vals))
		texts := make([]string, len(c.vals))
		for i, v := range c.vals {
			list[i], texts[i] = c.inZone(arg(v)), goArg(v)+c.zoneText(v)
		}
		*args = append(*args, list)
		*lits = append(*lits, "[]any{"+strings.Join(texts, ", ")+"}")
		marker := "?"
		if c.form == 1 {
			marker = "(?)"
		}
		out = quote(s.cols[c.col].name) + " " + not + "IN " + marker
	case condLike:
		out = quote(s.cols[c.col].name) + " " + not + "LIKE " + bind(c.vals[0])
	case condCols:
		out = quote(s.cols[c.col].name) + " " + c.op + " " + quote(s.cols[c.col2].name)
	case condAnd, condOr:
		if len(c.subs) == 0 {
			out = "1 = 1"
			if c.kind == condOr {
				out = "1 = 0"
			}
			break
		}
		word := " AND "
		if c.kind == condOr {
			word = " OR "
		}
		parts := make([]string, len(c.subs))
		for i, sub := range c.subs {
			parts[i] = sub.sqlText(s, sess, table, args, lits)
			// AND binds tighter than OR, so only an OR below an AND needs the parentheses.
			if sub.kind == condOr && c.kind == condAnd || strings.HasSuffix(parts[i], "\n") {
				parts[i] = "(" + parts[i] + ")"
			}
		}
		out = strings.Join(parts, word)
	case condNot:
		out = "NOT (" + c.subs[0].sqlText(s, sess, table, args, lits) + ")"
	case condSub, condExists:
		iq := string(sess.Dialect().QuoteIdent(nil, c.inner.table))
		icol := iq + "." + string(sess.Dialect().QuoteIdent(nil, c.inner.cols[c.icol].name))
		where := ""
		if c.kind == condExists {
			where = " WHERE " + icol + " = " + string(sess.Dialect().QuoteIdent(nil, s.rowsName())) + "." + string(sess.Dialect().QuoteIdent(nil, s.cols[c.col].name))
			if c.icond != nil {
				where += " AND (" + c.icond.sqlText(c.inner, sess, c.inner.table, args, lits) + ")"
			}
			out = not + "EXISTS (SELECT 1 FROM " + iq + where + ")"
			break
		}
		if c.icond != nil {
			where = " WHERE " + c.icond.sqlText(c.inner, sess, c.inner.table, args, lits)
		}
		out = quote(s.cols[c.col].name) + " " + not + "IN (SELECT " + icol + " FROM " + iq + where + ")"
	}
	switch c.noise {
	case 1:
		out = "/* why? */ " + out
	case 2:
		out += " -- really?\n"
	case noiseAnd:
		out = "'what''s ?' <> '' AND (" + out + ")"
	case 4:
		out = "\n\t" + out + " "
	}
	return out
}

// trailingComment writes a raw condition that ends in a line comment without a line break.
func trailingComment(c *cond, text string) string {
	if c.noise == 5 {
		return text + " -- done?"
	}
	return text
}

// inZone returns v, a time, in the zone of c.
func (c *cond) inZone(v any) any {
	if at, ok := v.(time.Time); ok && c.zone != 0 {
		return at.In(time.FixedZone("", c.zone*3600))
	}
	return v
}

func (c *cond) zoneText(v val) string {
	if _, ok := v.(time.Time); ok && c.zone != 0 {
		return fmt.Sprintf(".In(time.FixedZone(\"\", %d))", c.zone*3600)
	}
	return ""
}

// predicate builds c from typed predicates and, where c is raw, from RawPredicate.
func (c *cond) predicate(s *schema, sess liteorm.Session, qualify bool) (query.Predicate, string) {
	if c.raw {
		var args []any
		var lits []string
		table := ""
		if qualify {
			table = s.rowsName()
		}
		text := trailingComment(c, c.sqlText(s, sess, table, &args, &lits))
		return query.RawPredicate(text, args...), "query.RawPredicate(" + strings.Join(append([]string{quoteGo(text)}, lits...), ", ") + ")"
	}
	switch c.kind {
	case condAnd, condOr:
		ps := make([]query.Predicate, len(c.subs))
		texts := make([]string, len(c.subs))
		for i, sub := range c.subs {
			ps[i], texts[i] = sub.predicate(s, sess, qualify)
		}
		if c.kind == condOr {
			return query.Or(ps...), "query.Or(" + strings.Join(texts, ", ") + ")"
		}
		return query.And(ps...), "query.And(" + strings.Join(texts, ", ") + ")"
	case condNot:
		p, text := c.subs[0].predicate(s, sess, qualify)
		return query.Not(p), "query.Not(" + text + ")"
	}
	col := &s.cols[c.col]
	of := ""
	if qualify {
		of = s.ownName()
	}
	if c.form == 3 {
		switch numberType(col).Kind() {
		case reflect.Int8:
			return typedPredicate[int8](c, s, sess, of)
		case reflect.Int16:
			return typedPredicate[int16](c, s, sess, of)
		case reflect.Int32:
			return typedPredicate[int32](c, s, sess, of)
		case reflect.Uint8:
			return typedPredicate[uint8](c, s, sess, of)
		case reflect.Uint16:
			return typedPredicate[uint16](c, s, sess, of)
		case reflect.Uint32:
			return typedPredicate[uint32](c, s, sess, of)
		case reflect.Float32:
			return typedPredicate[float32](c, s, sess, of)
		}
	}
	switch col.kind {
	case kindInt:
		return formPredicate[int64](c, s, sess, of)
	case kindUint:
		return formPredicate[uint64](c, s, sess, of)
	case kindFloat:
		return formPredicate[float64](c, s, sess, of)
	case kindString, kindJSON:
		return formPredicate[string](c, s, sess, of)
	case kindBool:
		return formPredicate[bool](c, s, sess, of)
	case kindTime:
		return formPredicate[time.Time](c, s, sess, of)
	}
	return typedPredicate[[]byte](c, s, sess, of)
}

// formPredicate picks the type that the typed column takes for its values.
func formPredicate[V any](c *cond, s *schema, sess liteorm.Session, of string) (query.Predicate, string) {
	switch c.form {
	case 1:
		return typedPredicate[*V](c, s, sess, of)
	case 2:
		return typedPredicate[sql.Null[V]](c, s, sess, of)
	}
	return typedPredicate[V](c, s, sess, of)
}

func typedPredicate[V any](c *cond, s *schema, sess liteorm.Session, of string) (query.Predicate, string) {
	column := &s.cols[c.col]
	t := reflect.TypeFor[V]()
	q := query.Col[V](column.name)
	text := fmt.Sprintf("query.Col[%s](%q)", typeName(t), column.name)
	if of != "" {
		q, text = q.Of(of), fmt.Sprintf("%s.Of(%q)", text, of)
	}
	conv := func(v val) (out V, lit string) {
		if at, ok := v.(time.Time); ok && c.zone != 0 && t == reflect.TypeFor[time.Time]() {
			return c.inZone(at).(V), goLit(v) + c.zoneText(v)
		}
		toGo(column.kind, reflect.ValueOf(&out).Elem(), v)
		return out, goField(column.kind, t, v)
	}
	switch c.kind {
	case condCmp:
		v, lit := conv(c.vals[0])
		method := map[string]string{"=": "Eq", "<>": "Ne", "<": "Lt", "<=": "Le", ">": "Gt", ">=": "Ge"}[c.op]
		text += "." + method + "(" + lit + ")"
		switch c.op {
		case "=":
			return q.Eq(v), text
		case "<>":
			return q.Ne(v), text
		case "<":
			return q.Lt(v), text
		case "<=":
			return q.Le(v), text
		case ">":
			return q.Gt(v), text
		}
		return q.Ge(v), text
	case condNull:
		if c.neg {
			return q.IsNotNull(), text + ".IsNotNull()"
		}
		return q.IsNull(), text + ".IsNull()"
	case condIn:
		vs := make([]V, len(c.vals))
		lits := make([]string, len(c.vals))
		for i, v := range c.vals {
			vs[i], lits[i] = conv(v)
		}
		if c.neg {
			return q.NotIn(vs...), text + ".NotIn(" + strings.Join(lits, ", ") + ")"
		}
		return q.In(vs...), text + ".In(" + strings.Join(lits, ", ") + ")"
	case condLike:
		pat := c.vals[0].(string)
		var p query.Predicate
		switch c.like {
		case likePrefix:
			p, text = q.HasPrefix(pat), text+".HasPrefix("+goLit(pat)+")"
		case likeSuffix:
			p, text = q.HasSuffix(pat), text+".HasSuffix("+goLit(pat)+")"
		case likeContains:
			p, text = q.Contains(pat), text+".Contains("+goLit(pat)+")"
		default:
			p, text = q.Like(pat), text+".Like("+goLit(pat)+")"
		}
		if c.neg {
			return query.Not(p), "query.Not(" + text + ")"
		}
		return p, text
	case condCols:
		other, otherText := query.Col[V](s.cols[c.col2].name), fmt.Sprintf("query.Col[%s](%q)", typeName(t), s.cols[c.col2].name)
		if of != "" {
			other, otherText = other.Of(of), fmt.Sprintf("%s.Of(%q)", otherText, of)
		}
		return q.EqCol(other), text + ".EqCol(" + otherText + ")"
	case condSub:
		sub, subText := models[c.inner.table].subquery(sess, c.inner.cols[c.icol].name, c.icond)
		if c.neg {
			return q.NotInSubquery(sub), text + ".NotInSubquery(" + subText + ")"
		}
		return q.InSubquery(sub), text + ".InSubquery(" + subText + ")"
	case condExists:
		return models[c.inner.table].exists(sess, c, s)
	}
	panic("no typed predicate")
}

func quoteGo(s string) string {
	if !strings.Contains(s, "`") && strings.Contains(s, `"`) && !strings.Contains(s, "\n") {
		return "`" + s + "`"
	}
	return fmt.Sprintf("%q", s)
}

// resolve gives the condition with every valueRef replaced by the value it stands for.
func (st *state) resolve(c *cond, s *schema) *cond {
	if c == nil {
		return nil
	}
	out := *c
	out.vals = make([]val, len(c.vals))
	for i, v := range c.vals {
		out.vals[i] = st.resolveVal(v, s)
	}
	out.subs = make([]*cond, len(c.subs))
	for i, sub := range c.subs {
		out.subs[i] = st.resolve(sub, s)
	}
	out.icond = st.resolve(c.icond, c.inner)
	return &out
}

func (st *state) resolveVal(v val, s *schema) val {
	ref, ok := v.(valueRef)
	if !ok {
		return v
	}
	rows := st.tables[s.table].rows
	if len(rows) > 0 && ref.n >= 0 {
		v = rows[ref.n%len(rows)][ref.col]
	} else {
		v = nil
	}
	if v == nil {
		switch s.cols[ref.col].kind {
		case kindInt:
			switch numberType(&s.cols[ref.col]).Kind() { // a typed condition holds no more
			case reflect.Int8:
				return int64(117)
			case reflect.Int16:
				return int64(29876)
			}
			return int64(987654)
		case kindString:
			return "missing"
		case kindBytes:
			return blob("")
		}
		return (&column{kind: s.cols[ref.col].kind, typ: reflect.TypeFor[string]()}).zero()
	}
	return v
}
