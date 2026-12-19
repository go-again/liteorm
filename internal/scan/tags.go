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
		if _, skip := g["-"]; skip {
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
	for part := range strings.SplitSeq(tag, ";") {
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

// ParseGormTag parses a gorm struct tag (`;`-separated KEY or KEY:VALUE, keys
// case-insensitive) into a lowercased-key map. Bare keys map to "".
func ParseGormTag(tag string) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(tag, ";") {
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

// IsRelationField reports whether a struct field is an association (a struct, a
// pointer-to-struct, or a slice-of-struct that is not time.Time and does not
// implement sql.Scanner/driver.Valuer) rather than a scalar column. The scanner
// skips these; the orm schema treats them as relations.
func IsRelationField(ft reflect.Type) bool {
	if implementsScannerOrValuer(ft) {
		return false
	}
	base := ft
	for base.Kind() == reflect.Pointer || base.Kind() == reflect.Slice {
		base = base.Elem()
	}
	if base.Kind() != reflect.Struct {
		return false
	}
	if base.String() == "time.Time" {
		return false
	}
	return true
}

// EmbeddedInfo reports whether a struct field should be flattened into the parent
// (an anonymous struct embed, or a named struct tagged `embedded`), and the column
// prefix to apply (from `embeddedPrefix`). A named struct WITHOUT the tag is a
// relation, not an embed.
func EmbeddedInfo(sf reflect.StructField) (prefix string, embedded bool) {
	base := sf.Type
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if base.Kind() != reflect.Struct || base.String() == "time.Time" || implementsScannerOrValuer(sf.Type) {
		return "", false
	}
	if tag, ok := sf.Tag.Lookup("orm"); ok {
		var emb bool
		for o := range strings.SplitSeq(tag, ",") {
			k, v, _ := strings.Cut(o, ":")
			switch OptionKey(k) {
			case OptEmbedded:
				emb = true
			case OptEmbeddedPrefix:
				prefix = strings.TrimSpace(v)
			}
		}
		if emb {
			return prefix, true
		}
	}
	if tag, ok := sf.Tag.Lookup("gorm"); ok {
		g := ParseGormTag(tag)
		if _, ok := g["embedded"]; ok {
			return g["embeddedprefix"], true
		}
	}
	return "", sf.Anonymous
}

func implementsScannerOrValuer(ft reflect.Type) bool {
	pt := reflect.PointerTo(ft)
	return ft.Implements(scannerType) || pt.Implements(scannerType) ||
		ft.Implements(valuerType) || pt.Implements(valuerType)
}
