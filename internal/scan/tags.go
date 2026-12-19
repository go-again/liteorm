package scan

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
)

// ColumnInfo is the column identity liteorm derives from a struct field's tags.
type ColumnInfo struct {
	Name  string
	PK    bool
	Auto  bool
	Skip  bool
	Codec string // a field codec name (from `codec:`/`serializer:`), empty for none
}

// ResolveColumn derives a field's column identity from its tags, in precedence
// db > orm > gorm. A field whose tags give no column name gets the default name
// for its Go name under the process-wide naming strategy — except a field that
// itself carries a gorm tag, which always gets GORM's name, as GORM would have
// created it, even when an orm or db tag with an empty name sits beside it
// (`orm:",notnull" gorm:"not null"`). The rule is per field: an untagged field
// stays on the active strategy even when other fields of its model carry gorm
// tags. Shared by the scanner and the orm schema builder so both front-ends
// agree on column identity — a gorm-annotated model works in `query` and `orm`
// alike.
//
// A db tag takes only pk, autoincrement, noauto and codec: after the column
// name; ResolveColumn rejects any other option.
//
// The first token of an orm tag is the column name. ResolveColumn rejects one
// that is an option instead — a bare flag such as `orm:"pk,autoincrement"`, or a
// key:value such as `orm:"type:text"` — since that would silently name the
// column "pk" or "type:text". A column genuinely named like a flag is written
// `orm:"column:pk"`.
func ResolveColumn(sf reflect.StructField) (ColumnInfo, error) {
	n := ActiveNaming()
	if tag, ok := sf.Tag.Lookup("db"); ok {
		name, rest := ParseList(tag)
		if name == "-" {
			return ColumnInfo{Skip: true}, nil
		}
		if err := checkDBOptions(sf, rest); err != nil {
			return ColumnInfo{}, err
		}
		opts := optionMap(rest)
		nn, name := gormFallback(sf, n, name)
		ci := finalize(sf, nn, name, has(opts, OptPK), has(opts, OptAutoIncrement), has(opts, OptNoAuto))
		ci.Codec = opts[OptCodec]
		return ci, nil
	}
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		first, rest := ParseList(tag)
		if first == "-" {
			return ColumnInfo{Skip: true}, nil
		}
		opts := optionMap(rest)
		name, err := ormColumnName(sf, n, tag, first, opts)
		if err != nil {
			return ColumnInfo{}, err
		}
		nn, name := gormFallback(sf, n, name)
		ci := finalize(sf, nn, name, has(opts, OptPK), has(opts, OptAutoIncrement), has(opts, OptNoAuto))
		ci.Codec = opts[OptCodec]
		return ci, nil
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		g := gormOptions(tag)
		if gormSkip(g) {
			return ColumnInfo{Skip: true}, nil
		}
		ci := finalize(sf, GormNaming, g[OptColumn], has(g, OptPK), has(g, OptAutoIncrement), false)
		// serializer: is GORM's own key, so it wins over codec: in one tag.
		if s := ParseGormTag(tag)["serializer"]; s != "" {
			ci.Codec = s
		} else {
			ci.Codec = g[OptCodec]
		}
		return ci, nil
	}
	return finalize(sf, n, "", false, false, false), nil
}

// dbOptions are the canonical keys the db tag takes after the column name.
var dbOptions = map[string]bool{OptPK: true, OptAutoIncrement: true, OptNoAuto: true, OptCodec: true}

// checkDBOptions rejects a db tag option other than pk, autoincrement, noauto
// and codec: (in any accepted spelling), naming the field and the option. An
// empty option, as from a trailing comma, is ignored.
func checkDBOptions(sf reflect.StructField, opts []string) error {
	for _, o := range opts {
		k, _, _ := strings.Cut(o, ":")
		if k = strings.TrimSpace(k); k == "" || dbOptions[OptionKey(k)] {
			continue
		}
		return fmt.Errorf("field %s: unknown db tag option %q (the db tag takes pk, autoincrement, noauto and codec:; schema options go in an orm tag)", sf.Name, k)
	}
	return nil
}

// gormSkip reports whether parsed gorm options skip the field entirely: `-`
// and `-:all` do; `-:migration` keeps the field as a column AutoMigrate leaves
// alone.
func gormSkip(g map[string]string) bool {
	v, ok := g["-"]
	return ok && !strings.EqualFold(v, "migration")
}

// gormFallback completes a column name an orm or db tag left empty: a field
// that also carries a gorm tag gets the gorm tag's column, else GORM's name for
// the field, because GORM created that column. Otherwise name and n are
// returned unchanged.
func gormFallback(sf reflect.StructField, n Naming, name string) (Naming, string) {
	if name != "" {
		return n, name
	}
	tag, ok := sf.Tag.Lookup("gorm")
	if !ok {
		return n, name
	}
	return GormNaming, gormOptions(tag)[OptColumn]
}

// gormOptions parses a gorm tag into options keyed by canonical option key (see
// OptionKey), so every accepted spelling — primaryKey, primary_key, serializer —
// reads the same. A later duplicate overrides an earlier one, as in GORM.
func gormOptions(tag string) map[string]string {
	out := map[string]string{}
	for _, part := range SplitGormTag(tag) {
		k, v, _ := strings.Cut(part, ":")
		if k = strings.TrimSpace(k); k != "" {
			out[OptionKey(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// ormColumnName returns the explicit column name an orm tag gives (empty for
// none), from its first token or a column: option, rejecting a first token that
// is an option rather than a name.
func ormColumnName(sf reflect.StructField, n Naming, tag, first string, opts map[string]string) (string, error) {
	if k, v, ok := strings.Cut(first, ":"); ok {
		if OptionKey(k) != OptColumn {
			return "", fmt.Errorf("field %s: the first orm tag token is the column name; did you mean orm:%q?", sf.Name, n.Column(sf.Name)+","+tag)
		}
		first = strings.TrimSpace(v)
		if first == "" {
			return "", fmt.Errorf("field %s: orm tag option column: needs a name", sf.Name)
		}
	} else if IsFlagOption(first) {
		return "", fmt.Errorf("field %s: the first orm tag token is the column name; did you mean orm:%q? (for a column named %q, write orm:%q)",
			sf.Name, n.Column(sf.Name)+","+tag, first, "column:"+tag)
	}
	if col, ok := opts[OptColumn]; ok {
		if first != "" {
			return "", fmt.Errorf("field %s: orm tag names the column twice (%q and column:%s)", sf.Name, first, col)
		}
		if col == "" {
			return "", fmt.Errorf("field %s: orm tag option column: needs a name", sf.Name)
		}
		return col, nil
	}
	return first, nil
}

// optionMap indexes tag options by canonical key (see OptionKey); a bare option
// maps to "". The first occurrence of a key wins.
func optionMap(opts []string) map[string]string {
	m := make(map[string]string, len(opts))
	for _, o := range opts {
		k, v, _ := strings.Cut(o, ":")
		k = OptionKey(k)
		if _, dup := m[k]; !dup {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

func has(opts map[string]string, key string) bool {
	_, ok := opts[key]
	return ok
}

func finalize(sf reflect.StructField, n Naming, name string, pk, explicitAuto, noAuto bool) ColumnInfo {
	if name == "" {
		name = n.Column(sf.Name)
	}
	if !pk && name == "id" {
		pk = true
	}
	auto := explicitAuto || (pk && !noAuto && isIntKind(baseKind(sf.Type)))
	return ColumnInfo{Name: name, PK: pk, Auto: auto}
}

// ParseList splits a comma-separated tag into its first token (the column name)
// and the remaining options.
func ParseList(tag string) (name string, opts []string) {
	if tag == "" {
		return "", nil
	}
	parts := strings.Split(tag, ",")
	return strings.TrimSpace(parts[0]), parts[1:]
}

// SplitGormTag splits a gorm struct tag into its `;`-separated entries. A `\;`
// is a literal ';' inside an entry, not a separator; a trailing backslash with
// nothing after it is kept.
func SplitGormTag(tag string) []string {
	parts := strings.Split(tag, ";")
	out := parts[:0]
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		for strings.HasSuffix(p, `\`) && i+1 < len(parts) {
			i++
			p = p[:len(p)-1] + ";" + parts[i]
		}
		out = append(out, p)
	}
	return out
}

// ParseGormTag parses a gorm struct tag (`;`-separated KEY or KEY:VALUE, keys
// case-insensitive, `\;` a literal ';') into a lowercased-key map. Bare keys
// map to "".
func ParseGormTag(tag string) map[string]string {
	out := map[string]string{}
	for _, part := range SplitGormTag(tag) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, hasV := strings.Cut(part, ":")
		key := strings.ToLower(strings.TrimSpace(k))
		if hasV {
			out[key] = strings.TrimSpace(v)
		} else {
			out[key] = ""
		}
	}
	return out
}

// GormCheck splits a gorm check: value into its constraint name and
// expression. A first comma-separated part of ASCII letters, digits, '_' and
// '-' followed by more is the name (check:positive,price > 0); an empty first
// part leaves the rest as the expression (check:,price > 0); otherwise the whole
// value is the expression, commas and all.
func GormCheck(v string) (name, expr string) {
	first, rest, ok := strings.Cut(v, ",")
	switch {
	case !ok:
		return "", v
	case first == "":
		return "", rest
	case isCheckName(first):
		return first, rest
	}
	return "", v
}

func isCheckName(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool {
		return r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

// Access is a column's read and write permissions: whether reads fill the
// field, and whether Create and Update write it.
type Access struct {
	Read, Create, Update bool
}

// FieldAccess resolves sf's permissions from its orm tag, else its gorm tag.
// gorm's -> makes the field read-only (->:false also unreadable); <- grants
// create and update again, and <-:<v> grants only those of create and update
// whose name v contains (<-:false grants neither). The orm tag's readonly
// drops both writes and writeonly drops reads; it reads -> and <- as gorm does.
func FieldAccess(sf reflect.StructField) Access {
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		_, rest := ParseList(tag)
		a := gormAccess(rest)
		opts := optionMap(rest)
		if has(opts, OptReadOnly) {
			a.Create, a.Update = false, false
		}
		if has(opts, OptWriteOnly) {
			a.Read = false
		}
		return a
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		return GormAccess(tag)
	}
	return Access{Read: true, Create: true, Update: true}
}

// GormAccess resolves the permissions a gorm tag's -> and <- entries give.
func GormAccess(tag string) Access {
	return gormAccess(SplitGormTag(tag))
}

// gormAccess applies the -> and <- entries among parts, in gorm's order: ->
// first, then <-. A bare <- grants both writes.
func gormAccess(parts []string) Access {
	a := Access{Read: true, Create: true, Update: true}
	var read, write string
	var hasRead, hasWrite, bareWrite bool
	for _, p := range parts {
		k, v, hasV := strings.Cut(p, ":")
		switch strings.TrimSpace(k) {
		case OptReadPerm:
			read, hasRead = strings.TrimSpace(v), true
		case OptWritePerm:
			write, hasWrite, bareWrite = v, true, !hasV
		}
	}
	if hasRead {
		a.Create, a.Update = false, false
		a.Read = !strings.EqualFold(read, "false")
	}
	if hasWrite {
		a.Create, a.Update = true, true
		if !bareWrite {
			a.Create = strings.Contains(write, "create")
			a.Update = strings.Contains(write, "update")
		}
	}
	return a
}

// Flattened reports whether a struct walk descends into sf: an exported
// field, or an anonymous embed of an unexported struct type that is flattened
// (see EmbeddedInfo), whose exported fields are promoted and reachable through
// it. A pointer to an unexported struct type is not: reflect cannot allocate
// it, so it stays out.
func Flattened(sf reflect.StructField) bool {
	if sf.IsExported() {
		return true
	}
	if !sf.Anonymous || sf.Type.Kind() != reflect.Struct {
		return false
	}
	_, emb := EmbeddedInfo(sf)
	return emb
}

func baseKind(t reflect.Type) reflect.Kind {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Kind()
}

var (
	scannerType = reflect.TypeFor[sql.Scanner]()
	valuerType  = reflect.TypeFor[driver.Valuer]()
)

// skipped reports whether sf's tags skip it entirely, under the precedence
// ResolveColumn uses: `db:"-"`, `orm:"-"`, gorm `-` or `-:all`.
func skipped(sf reflect.StructField) bool {
	if tag, ok := sf.Tag.Lookup("db"); ok {
		name, _ := ParseList(tag)
		return name == "-"
	}
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		first, _ := ParseList(tag)
		return first == "-"
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		return gormSkip(gormOptions(tag))
	}
	return false
}

// hasCodec reports whether sf's tags name a field codec, under the precedence
// ResolveColumn uses. Every orm tag token is read, so a codec misplaced in the
// column-name position still makes the field a column, whose tag
// ResolveColumn then rejects.
func hasCodec(sf reflect.StructField) bool {
	if tag, ok := sf.Tag.Lookup("db"); ok {
		_, rest := ParseList(tag)
		return optionMap(rest)[OptCodec] != ""
	}
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		return optionMap(strings.Split(tag, ","))[OptCodec] != ""
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		return gormOptions(tag)[OptCodec] != ""
	}
	return false
}

// structBase returns the struct type a field holds through pointers and slices,
// or nil when it holds no struct, or holds a scalar struct: time.Time, or a type
// implementing sql.Scanner or driver.Valuer.
func structBase(ft reflect.Type, throughSlices bool) reflect.Type {
	if implementsScannerOrValuer(ft) {
		return nil
	}
	base := ft
	for base.Kind() == reflect.Pointer || (throughSlices && base.Kind() == reflect.Slice) {
		base = base.Elem()
	}
	if base.Kind() != reflect.Struct || base.String() == "time.Time" {
		return nil
	}
	return base
}

// IsRelationField reports whether a struct field is an association (a struct, a
// pointer-to-struct, or a slice-of-struct that is not time.Time and does not
// implement sql.Scanner/driver.Valuer) rather than a scalar column. A field
// that names a codec is a column whatever its type, and a skipped field is
// neither. The scanner skips associations; the orm schema treats them as
// relations.
func IsRelationField(sf reflect.StructField) bool {
	return structBase(sf.Type, true) != nil && !skipped(sf) && !hasCodec(sf)
}

// EmbeddedInfo reports whether a struct field should be flattened into the
// parent (an anonymous struct embed, or a named struct tagged `embedded`), and
// the column prefix to apply (`embeddedprefix:` or its alias `prefix:` in an orm
// tag, gorm's `embeddedPrefix`). The prefix applies to an anonymous embed as
// well. A named struct without the tag is a relation, not an embed; a skipped
// field (`-`) and a field that names a codec are never flattened.
func EmbeddedInfo(sf reflect.StructField) (prefix string, embedded bool) {
	if structBase(sf.Type, false) == nil || skipped(sf) || hasCodec(sf) {
		return "", false
	}
	embedded = sf.Anonymous
	hasPrefix := false
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		for o := range strings.SplitSeq(tag, ",") {
			k, v, _ := strings.Cut(o, ":")
			switch OptionKey(k) {
			case OptEmbedded:
				embedded = true
			case OptEmbeddedPrefix:
				prefix, hasPrefix = strings.TrimSpace(v), true
			}
		}
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		g := gormOptions(tag)
		if _, ok := g[OptEmbedded]; ok {
			embedded = true
		}
		if p, ok := g[OptEmbeddedPrefix]; ok && !hasPrefix {
			prefix = p
		}
	}
	if !embedded {
		return "", false
	}
	return prefix, true
}

func implementsScannerOrValuer(ft reflect.Type) bool {
	pt := reflect.PointerTo(ft)
	return ft.Implements(scannerType) || pt.Implements(scannerType) ||
		ft.Implements(valuerType) || pt.Implements(valuerType)
}
