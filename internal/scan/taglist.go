package scan

import (
	"errors"
	"reflect"
	"strings"
)

// TagKind is one of the struct tags that describe a column or relation.
type TagKind string

const (
	TagDB   TagKind = "db"
	TagORM  TagKind = "orm"
	TagGorm TagKind = "gorm"
)

// ColumnSkip is the column name that skips a field in a db or orm tag
// (`db:"-"`, `orm:"-"`): the field is no column, never read or written.
const ColumnSkip = "-"

// Lookup returns the content of sf's tag of this kind, and whether sf has one.
func (k TagKind) Lookup(sf reflect.StructField) (string, bool) {
	return sf.Tag.Lookup(string(k))
}

// Split splits a tag of this kind into its entries: at `;` for a gorm tag (see
// SplitGormTag), at commas for the others, whose first entry is the column name
// when the field is a column.
func (k TagKind) Split(tag string) []string {
	if k == TagGorm {
		return SplitGormTag(tag)
	}
	return strings.Split(tag, ",")
}

// LookupTag returns the tag that describes sf's schema and its content: the orm
// tag when sf has one, else the gorm tag, else "". An orm tag hides a gorm tag
// beside it entirely.
func LookupTag(sf reflect.StructField) (TagKind, string) {
	return firstTag(sf, TagORM, TagGorm)
}

// columnTag returns the tag that names sf's column and its content, in the
// precedence db > orm > gorm, or "" when sf has none of them.
func columnTag(sf reflect.StructField) (TagKind, string) {
	return firstTag(sf, TagDB, TagORM, TagGorm)
}

func firstTag(sf reflect.StructField, kinds ...TagKind) (TagKind, string) {
	for _, k := range kinds {
		if tag, ok := k.Lookup(sf); ok {
			return k, tag
		}
	}
	return "", ""
}

// Option is one KEY or KEY:VALUE entry of a db, orm or gorm tag.
type Option struct {
	Key      OptKey // the canonical key (see OptionKey)
	Raw      string // the key as written
	Value    string // the trimmed value, empty for a bare key but a bare gorm ignore key (see ParseOptions)
	HasValue bool   // whether a colon follows the key
}

// String renders the option as the tag spells it.
func (o Option) String() string {
	if o.HasValue {
		return o.Raw + ":" + o.Value
	}
	return o.Raw
}

// On reports whether the option, read as a flag of a db or orm tag, is set: a
// boolean false (see ParseFlag) turns it off, and any other value leaves it on.
// A flag of a gorm tag reads differently (see TagKind.Flag).
func (o Option) On() bool {
	on, err := ParseFlag(o.Value, o.HasValue)
	return on || err != nil
}

// Flag reports whether the flag option o, read from a tag of this kind, is set.
// A gorm tag reads a flag as GORM does: a bare key sets it, and so does any
// value but an empty one and false, in any letter case, so primaryKey:0,
// notNull:off and autoCreateTime:no are set, and primaryKey: is not. A db or orm
// tag reads it as Option.On does.
func (k TagKind) Flag(o Option) bool {
	if k == TagGorm {
		return !o.HasValue || o.Value != "" && !strings.EqualFold(o.Value, "false")
	}
	return o.On()
}

// ParseOptions parses the entries of a split tag (see ParseList and
// SplitGormTag), in order and with repeats kept. An entry without a key, such as
// the one a trailing separator leaves, is dropped. A bare gorm ignore key
// (OptIgnore) takes its own spelling, `-`, as its value, as GORM reads it, so
// that `-` and `-:` stay distinct by value (see ParseGormIgnore).
func ParseOptions(entries []string) []Option {
	opts := make([]Option, 0, len(entries))
	for _, e := range entries {
		k, v, hasValue := strings.Cut(e, ":")
		if k = strings.TrimSpace(k); k != "" {
			o := Option{Key: OptionKey(k), Raw: k, Value: strings.TrimSpace(v), HasValue: hasValue}
			if o.Key == OptIgnore && !hasValue {
				o.Value = string(OptIgnore)
			}
			opts = append(opts, o)
		}
	}
	return opts
}

// tagOptions are a tag's options by canonical key, with the kind of tag they
// come from, which decides how a flag reads (see TagKind.Flag). The zero value
// holds no option.
type tagOptions struct {
	kind TagKind
	opts map[OptKey]Option
}

// lastOptions indexes the entries of a tag of the given kind by canonical key;
// a later occurrence of a key, in any accepted spelling, overrides an earlier
// one, as in GORM. Every tag reads a repeated option this way.
func lastOptions(kind TagKind, entries []string) tagOptions {
	t := tagOptions{kind: kind, opts: make(map[OptKey]Option, len(entries))}
	for _, o := range ParseOptions(entries) {
		t.opts[o.Key] = o
	}
	return t
}

// has reports whether the tag gives the option key, with or without a value.
func (t tagOptions) has(key OptKey) bool {
	_, ok := t.opts[key]
	return ok
}

// value returns the value the tag gives the option key, "" for none.
func (t tagOptions) value(key OptKey) string { return t.opts[key].Value }

// on reports whether the tag gives the flag key and it is set (see
// TagKind.Flag).
func (t tagOptions) on(key OptKey) bool {
	o, ok := t.opts[key]
	return ok && t.kind.Flag(o)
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
// case-insensitive, `\;` a literal ';') into a map keyed by each key as
// written, lower-cased. Bare keys map to "", but a bare `-` maps to "-" (see
// ParseOptions).
func ParseGormTag(tag string) map[string]string {
	out := map[string]string{}
	for _, o := range ParseOptions(SplitGormTag(tag)) {
		out[strings.ToLower(o.Raw)] = o.Value
	}
	return out
}

// gormOptions parses a gorm tag into its options by canonical key, so every
// accepted spelling (primaryKey, primary_key) reads the same. serializer: is
// GORM's own key, so a value it gives wins over codec: wherever it appears.
func gormOptions(tag string) tagOptions {
	t := tagOptions{kind: TagGorm, opts: map[OptKey]Option{}}
	var serializer Option
	for _, o := range ParseOptions(SplitGormTag(tag)) {
		t.opts[o.Key] = o
		if strings.EqualFold(o.Raw, GormSerializer) {
			serializer = o
		}
	}
	if serializer.Value != "" {
		t.opts[OptCodec] = serializer
	}
	return t
}

// GormIndexed reports whether the options of a gorm tag (see ParseOptions and
// SplitGormTag) declare indexes, as GORM reads them: its index and uniqueIndex
// entries declare indexes when the last index entry or the last uniqueIndex
// entry is bare or has a value. When each of them is empty (index:), the tag
// declares no index at all.
func GormIndexed(opts []Option) bool {
	last := map[OptKey]Option{}
	for _, o := range opts {
		if o.Key == OptIndex || o.Key == OptUniqueIndex {
			last[o.Key] = o
		}
	}
	for _, o := range last {
		if !o.HasValue || o.Value != "" {
			return true
		}
	}
	return false
}

// ParseFlag reads the value of a boolean option of a db or orm tag, in any
// case. A bare flag (hasValue false) and an empty value are true, as are on,
// true, yes and 1; off, false, no and 0 are false; any other value is an error.
// A gorm tag reads a flag as GORM does instead (see TagKind.Flag).
func ParseFlag(v string, hasValue bool) (bool, error) {
	if !hasValue {
		return true, nil
	}
	switch strings.ToLower(v) {
	case "", "on", "true", "yes", "1":
		return true, nil
	case "off", "false", "no", "0":
		return false, nil
	}
	return false, errors.New("want on|off")
}
