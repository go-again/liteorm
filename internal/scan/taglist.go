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
	Key      string // the canonical key (see OptionKey)
	Raw      string // the key as written
	Value    string // the trimmed value, empty for a bare key
	HasValue bool   // whether a colon follows the key
}

// String renders the option as the tag spells it.
func (o Option) String() string {
	if o.HasValue {
		return o.Raw + ":" + o.Value
	}
	return o.Raw
}

// On reports whether the option, read as a flag, is set: a boolean false (see
// ParseFlag) turns it off, and any other value, such as gorm's
// autoCreateTime:milli, leaves it on.
func (o Option) On() bool {
	on, err := ParseFlag(o.Value, o.HasValue)
	return on || err != nil
}

// ParseOptions parses the entries of a split tag (see ParseList and
// SplitGormTag), in order and with repeats kept. An entry without a key, such as
// the one a trailing separator leaves, is dropped.
func ParseOptions(entries []string) []Option {
	opts := make([]Option, 0, len(entries))
	for _, e := range entries {
		k, v, hasValue := strings.Cut(e, ":")
		if k = strings.TrimSpace(k); k != "" {
			opts = append(opts, Option{Key: OptionKey(k), Raw: k, Value: strings.TrimSpace(v), HasValue: hasValue})
		}
	}
	return opts
}

// firstOptions indexes a tag's entries by canonical key; the first occurrence
// of a key wins.
func firstOptions(entries []string) map[string]string {
	m := make(map[string]string, len(entries))
	for _, o := range ParseOptions(entries) {
		if !has(m, o.Key) {
			m[o.Key] = o.Value
		}
	}
	return m
}

// lastOptions indexes a tag's entries by canonical key; a later occurrence
// overrides an earlier one, as in GORM.
func lastOptions(entries []string) map[string]string {
	m := make(map[string]string, len(entries))
	for _, o := range ParseOptions(entries) {
		m[o.Key] = o.Value
	}
	return m
}

func has(opts map[string]string, key string) bool {
	_, ok := opts[key]
	return ok
}

// flagOn reports whether opts holds the flag key and it is set (see Option.On).
func flagOn(opts map[string]string, key string) bool {
	v, ok := opts[key]
	return ok && Option{Value: v, HasValue: true}.On()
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
// written, lower-cased. Bare keys map to "".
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
func gormOptions(tag string) map[string]string {
	m := map[string]string{}
	serializer := ""
	for _, o := range ParseOptions(SplitGormTag(tag)) {
		m[o.Key] = o.Value
		if strings.EqualFold(o.Raw, "serializer") {
			serializer = o.Value
		}
	}
	if serializer != "" {
		m[OptCodec] = serializer
	}
	return m
}

// ParseFlag reads the value of a boolean tag option, in any case. A bare flag
// (hasValue false) and an empty value are true, as are on, true, yes and 1; off,
// false, no and 0 are false.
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
