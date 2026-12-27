package random_test

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// column is a column of a model as this package reads it from the struct tags, by the
// rules the documentation gives. It asks nothing of the packages under test.
type column struct {
	index      []int
	field      string // the path to the Go field
	typ        reflect.Type
	name       string
	kind       kind
	null       bool // the Go type can hold NULL
	notnull    bool
	pk         bool
	auto       bool // the database assigns the key
	omitzero   bool
	hasDef     bool
	def        val
	created    bool // autocreatetime
	updated    bool // autoupdatetime
	softDelete bool
	noCreate   bool // an insert doesn't write it
	noUpdate   bool // an update doesn't write it
	noRead     bool
	size       int
}

// uniqueKey is the primary key or a unique index.
type uniqueKey struct {
	cols     []int
	primary  bool
	liveOnly bool // it covers the rows that aren't deleted softly
}

// schema describes a model.
type schema struct {
	typ     reflect.Type
	table   string
	cols    []column
	keys    []int // the columns of the primary key
	uniques []uniqueKey
	soft    int // the soft-delete column, or -1
	updated int // the autoupdatetime column, or -1

	source  string // what the rows of a query go by where that isn't the table
	derived bool   // a column of the table is not one of source, as with the alias of a derived table
}

// rowsName is the name that the rows of a query on s go by.
func (s *schema) rowsName() string {
	return cmp.Or(s.source, s.table)
}

// ownName is what a typed column is qualified with to mean one of the rows of a query on s:
// the model's own table also where the query has a From.
func (s *schema) ownName() string {
	if s.derived {
		return s.source
	}
	return s.table
}

// named is s for a query whose rows go by another name than that of the table.
func (s *schema) named(source string, derived bool) *schema {
	c := *s
	c.source, c.derived = source, derived
	return &c
}

// auto is the index of the key that the database assigns, or -1.
func (s *schema) auto() int {
	return slices.IndexFunc(s.cols, func(c column) bool { return c.auto })
}

func schemaOf(t reflect.Type) *schema {
	s := &schema{typ: t, soft: -1, updated: -1}
	s.table = reflect.New(t).Interface().(interface{ TableName() string }).TableName()
	named := map[string]*uniqueKey{}
	var order []string
	s.addFields(t, nil, "", "", func(c int, name string) {
		if name == "" {
			name = "\x00" + strconv.Itoa(c)
		}
		if named[name] == nil {
			named[name] = &uniqueKey{}
			order = append(order, name)
		}
		named[name].cols = append(named[name].cols, c)
	})
	for i, c := range s.cols {
		if c.pk {
			s.keys = append(s.keys, i)
		}
		if c.softDelete {
			s.soft = i
		}
		if c.updated {
			s.updated = i
		}
	}
	if len(s.keys) > 1 {
		for _, k := range s.keys {
			s.cols[k].auto = false
		}
	}
	s.uniques = []uniqueKey{{cols: s.keys, primary: true}}
	for _, name := range order {
		u := *named[name]
		u.liveOnly = s.soft >= 0
		s.uniques = append(s.uniques, u)
	}
	return s
}

func (s *schema) addFields(t reflect.Type, index []int, path, prefix string, unique func(col int, name string)) {
	for f := range t.Fields() {
		tag := f.Tag.Get("orm")
		if tag == "-" {
			continue
		}
		name, rest, _ := strings.Cut(tag, ",")
		opts := map[string]string{}
		for o := range strings.SplitSeq(rest, ",") {
			k, v, _ := strings.Cut(o, ":")
			opts[k] = v
		}
		has := func(k string) bool { _, ok := opts[k]; return ok }
		if strings.HasPrefix(tag, "fk:") || strings.HasPrefix(tag, "m2m:") || strings.HasPrefix(tag, "polymorphic:") {
			continue // a relation, not a column
		}
		at := append(slices.Clone(index), f.Index...)
		if f.Anonymous || name == "embedded" || has("embedded") {
			s.addFields(f.Type, at, path+f.Name+".", prefix+opts["embeddedprefix"]+opts["prefix"], unique)
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		c := column{index: at, field: path + f.Name, typ: f.Type, name: prefix + name,
			notnull: has("notnull"), pk: has("pk") || f.Name == "ID" && path == "", omitzero: has("omitzero"),
			created: has("autocreatetime"), updated: has("autoupdatetime"), softDelete: has("softdelete"),
			noCreate: has("readonly") || opts["<-"] == "update", noUpdate: has("readonly") || opts["<-"] == "create",
			noRead: has("writeonly"),
		}
		c.size, _ = strconv.Atoi(opts["size"])
		c.kind, c.null = kindOf(f.Type)
		if has("codec") {
			c.kind = kindJSON
			c.null = f.Type.Kind() == reflect.Pointer || f.Type.Kind() == reflect.Map || f.Type.Kind() == reflect.Slice
		}
		if c.pk {
			c.auto = (c.kind == kindInt || c.kind == kindUint) && !has("noauto")
			c.noUpdate, c.notnull = true, true
		}
		if d, ok := opts["default"]; ok {
			c.hasDef = true
			c.def = parseDefault(c.kind, strings.ReplaceAll(strings.Trim(d, "'"), "''", "'"))
		}
		s.cols = append(s.cols, c)
		if has("unique") {
			unique(len(s.cols)-1, "")
		}
		if v, ok := opts["uniqueindex"]; ok {
			v, _, _ = strings.Cut(v, ":")
			unique(len(s.cols)-1, v)
		}
	}
}

func parseDefault(k kind, s string) val {
	if s == "null" {
		return nil
	}
	switch k {
	case kindInt:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			panic(err)
		}
		return n
	case kindFloat:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			panic(err)
		}
		return f
	case kindBool:
		return s == "1" || s == "true"
	case kindString:
		return s
	case kindUint:
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			panic(err)
		}
		return n
	case kindTime:
		return anything{} // the time of the server
	}
	panic(fmt.Sprintf("a default for kind %d", k))
}

func kindOf(t reflect.Type) (k kind, null bool) {
	for t.Kind() == reflect.Pointer {
		t, null = t.Elem(), true
	}
	if t.Kind() == reflect.Struct && t != reflect.TypeFor[time.Time]() {
		if t.NumField() == 0 {
			return kindJSON, null
		}
		t, null = t.Field(0).Type, true
	}
	if t == reflect.TypeFor[uuid.UUID]() {
		return kindUUID, null
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return kindInt, null
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return kindUint, null
	case reflect.Float32, reflect.Float64:
		return kindFloat, null
	case reflect.String:
		return kindString, null
	case reflect.Bool:
		return kindBool, null
	case reflect.Slice:
		return kindBytes, true
	}
	return kindTime, null
}

// zero is what the field holds when it isn't set.
func (c *column) zero() val {
	if c.null {
		return nil
	}
	switch c.kind {
	case kindInt:
		return int64(0)
	case kindUint:
		return uint64(0)
	case kindFloat:
		return 0.0
	case kindString:
		return ""
	case kindBool:
		return false
	case kindTime:
		return time.Time{}
	}
	return fromGo(c.kind, reflect.Zero(c.typ))
}

func (c *column) isZero(v val) bool { return sameVal(c.zero(), v) }

// load reads a struct into a row.
func (s *schema) load(v reflect.Value) row {
	r := make(row, len(s.cols))
	for i := range s.cols {
		r[i] = fromGo(s.cols[i].kind, v.FieldByIndex(s.cols[i].index))
	}
	return r
}

// store writes a row into a struct.
func (s *schema) store(v reflect.Value, r row) {
	for i := range s.cols {
		if _, ok := r[i].(pending); ok {
			continue
		}
		toGo(s.cols[i].kind, v.FieldByIndex(s.cols[i].index), r[i])
	}
}

// goStruct writes a row as a struct literal, without the fields that are zero.
func (s *schema) goStruct(r row) string {
	return s.goFields(s.typ, nil, r)
}

func (s *schema) goFields(t reflect.Type, index []int, r row) string {
	var b strings.Builder
	b.WriteString(typeName(t) + "{")
	sep := ""
	for f := range t.Fields() {
		at := append(slices.Clone(index), f.Index...)
		i := slices.IndexFunc(s.cols, func(c column) bool { return slices.Equal(c.index, at) })
		var lit string
		switch {
		case i >= 0 && !s.cols[i].isZero(r[i]):
			lit = goField(s.cols[i].kind, s.cols[i].typ, r[i])
		case i < 0 && slices.ContainsFunc(s.cols, func(c column) bool {
			return len(c.index) > len(at) && slices.Equal(c.index[:len(at)], at)
		}):
			lit = s.goFields(f.Type, at, r)
			if strings.HasSuffix(lit, "{}") {
				continue
			}
		default:
			continue
		}
		fmt.Fprintf(&b, "%s%s: %s", sep, f.Name, lit)
		sep = ", "
	}
	return b.String() + "}"
}

// goSource writes the declaration of a model.
func (s *schema) goSource(done map[reflect.Type]bool) string {
	return goTypeSource(s.typ, done) + fmt.Sprintf("func (%s) TableName() string { return %q }\n\n", s.typ.Name(), s.table)
}

func goTypeSource(t reflect.Type, done map[reflect.Type]bool) string {
	if done[t] {
		return ""
	}
	done[t] = true
	var b, inner strings.Builder
	fmt.Fprintf(&b, "type %s struct {\n", t.Name())
	for f := range t.Fields() {
		for ft := f.Type; ; ft = ft.Elem() {
			if ft.Kind() == reflect.Struct && ft.PkgPath() == t.PkgPath() {
				inner.WriteString(goTypeSource(ft, done))
			}
			if ft.Kind() != reflect.Pointer && ft.Kind() != reflect.Slice {
				break
			}
		}
		name := f.Name + " "
		if f.Anonymous {
			name = ""
		}
		tag := ""
		if f.Tag != "" {
			tag = " `" + string(f.Tag) + "`"
		}
		fmt.Fprintf(&b, "\t%s%s%s\n", name, typeName(f.Type), tag)
	}
	b.WriteString("}\n\n")
	return inner.String() + b.String()
}
