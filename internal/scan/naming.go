package scan

import (
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
)

// Naming selects the algorithm that derives default column and table names from
// Go identifiers. It only applies where no explicit name is given (a tag's column
// name, a TableName method).
type Naming uint32

const (
	// NativeNaming is liteorm's own snake_case: a run of capitals is one word, so
	// "UserID" -> "user_id" and "TLSMode" -> "tlsmode". Table names are singular
	// unless pluralization is enabled.
	NativeNaming Naming = iota
	// GormNaming reproduces the names of GORM's default naming strategy:
	// "TLSMode" -> "tls_mode", "HAProxyHTTPSRule" -> "ha_proxy_http_s_rule",
	// and plural table names ("ha_proxy_http_s_rules"). The equivalence holds
	// for ASCII identifiers.
	GormNaming
)

// activeNaming is the process-wide strategy; toggled via orm.UseNamingStrategy.
var activeNaming atomic.Uint32

// SetNaming sets the process-wide naming strategy and drops the cached scan
// plans so the next use re-derives column names. The user-facing entry point is
// orm.UseNamingStrategy.
func SetNaming(n Naming) {
	activeNaming.Store(uint32(n))
	cache.Clear()
}

// ActiveNaming returns the process-wide naming strategy.
func ActiveNaming() Naming { return Naming(activeNaming.Load()) }

// NamingOf returns the strategy that names the columns of struct type t: GORM
// rules when the process-wide strategy is GormNaming or when t is a GORM-tagged
// model (see IsGormTagged), else native rules. A model written for GORM thus
// keeps GORM's column names under either strategy.
func NamingOf(t reflect.Type) Naming {
	if ActiveNaming() == GormNaming || IsGormTagged(t) {
		return GormNaming
	}
	return NativeNaming
}

// Column returns the default column name for a Go field name.
func (n Naming) Column(goName string) string {
	if n == GormNaming {
		return gormSnake(goName)
	}
	return toSnake(goName)
}

// Table returns the default table name for a Go type name: GORM's plural
// snake_case under GormNaming; under NativeNaming, the snake_case of the name,
// pluralized when the plural-table-names convention is enabled.
func (n Naming) Table(typeName string) string {
	if n == GormNaming {
		return gormPlural(gormSnake(typeName))
	}
	name := toSnake(typeName)
	if pluralTables.Load() {
		return pluralizeTable(name)
	}
	return name
}

var gormTagged sync.Map // reflect.Type -> bool

// IsGormTagged reports whether struct type t is a GORM model: at least one of
// its fields, or of the fields of a struct it embeds, carries a `gorm` tag.
func IsGormTagged(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	if v, ok := gormTagged.Load(t); ok {
		return v.(bool)
	}
	tagged := hasGormTag(t, map[reflect.Type]bool{})
	gormTagged.Store(t, tagged)
	return tagged
}

func hasGormTag(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	for i := range t.NumField() {
		sf := t.Field(i)
		if _, ok := sf.Tag.Lookup("gorm"); ok {
			return true
		}
		if !sf.Anonymous {
			continue
		}
		et := sf.Type
		for et.Kind() == reflect.Pointer {
			et = et.Elem()
		}
		if et.Kind() == reflect.Struct && hasGormTag(et, seen) {
			return true
		}
	}
	return false
}

// gormInitialisms are the initialisms GORM's default naming strategy rewrites to
// title case ("HTTP" -> "Http") before splitting words, in the order it tries
// them. At each position the first entry that matches wins, not the longest:
// "HTTPS" becomes "Http"+"S", which is why "HTTPSPort" names "http_s_port".
var gormInitialisms = []string{
	"API", "ASCII", "CPU", "CSS", "DNS", "EOF", "GUID", "HTML", "HTTP", "HTTPS",
	"ID", "IP", "JSON", "LHS", "QPS", "RAM", "RHS", "RPC", "SLA", "SMTP", "SSH",
	"TLS", "TTL", "UID", "UI", "UUID", "URI", "URL", "UTF8", "VM", "XML", "XSRF",
	"XSS",
}

// titleInitialisms rewrites each known initialism in s to title case, scanning
// left to right without overlap; see gormInitialisms for the match order.
func titleInitialisms(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		matched := false
		for _, w := range gormInitialisms {
			if strings.HasPrefix(s[i:], w) {
				b.WriteByte(w[0])
				b.WriteString(strings.ToLower(w[1:]))
				i += len(w)
				matched = true
				break
			}
		}
		if !matched {
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// gormSnake converts a Go identifier to the snake_case GORM's default naming
// strategy produces. After title-casing known initialisms, an upper-case letter
// is lowered and starts a new word unless it continues a capital run that goes
// on into another capital or a digit. No separator is added next to an existing
// underscore, except before a final capital that follows a non-capital.
func gormSnake(name string) string {
	if name == "" {
		return ""
	}
	s := titleInitialisms(name)
	upper := func(i int) bool { return i >= 0 && i < len(s) && s[i] >= 'A' && s[i] <= 'Z' }
	digit := func(i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }
	var b strings.Builder
	b.Grow(len(s) + 4)
	last := len(s) - 1
	for i := 0; i < last; i++ {
		c := s[i]
		if !upper(i) {
			b.WriteByte(c)
			continue
		}
		if !upper(i-1) || (!upper(i+1) && !digit(i+1)) {
			if i > 0 && s[i-1] != '_' && s[i+1] != '_' {
				b.WriteByte('_')
			}
		}
		b.WriteByte(c + 'a' - 'A')
	}
	if c := s[last]; upper(last) {
		if last > 0 && !upper(last-1) {
			b.WriteByte('_')
		}
		b.WriteByte(c + 'a' - 'A')
	} else {
		b.WriteByte(c)
	}
	return b.String()
}
