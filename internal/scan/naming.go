package scan

import (
	"crypto/sha1"
	"encoding/hex"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"liteorm.org/internal/generation"
)

// Naming selects the algorithm that derives default column and table names from
// Go identifiers. It only applies where no explicit name is given (a tag's column
// name, a TableName method).
type Naming uint32

const (
	// NativeNaming is liteorm's own snake_case: a run of capitals is one word, so
	// "UserID" -> "user_id" and "TLSMode" -> "tlsmode". Table names are singular.
	NativeNaming Naming = iota
	// NativePluralNaming is NativeNaming with pluralized table names: "User" ->
	// "users", "Category" -> "categories".
	NativePluralNaming
	// GormNaming reproduces the names of GORM's default naming strategy:
	// "TLSMode" -> "tls_mode", "HAProxyHTTPSRule" -> "ha_proxy_http_s_rule",
	// and plural table names ("ha_proxy_http_s_rules"). The equivalence holds
	// for ASCII identifiers.
	GormNaming
)

// namingNames are the strategies' names, indexed by strategy.
var namingNames = []string{"native", "native-plural", "gorm"}

// String returns the strategy's name: "native", "native-plural" or "gorm"; a
// value outside the set renders as "Naming(n)".
func (n Naming) String() string {
	if int(n) < len(namingNames) {
		return namingNames[n]
	}
	return "Naming(" + strconv.FormatUint(uint64(n), 10) + ")"
}

// activeNaming is the process-wide strategy; toggled via orm.UseNamingStrategy.
var activeNaming atomic.Uint32

// SetNaming sets the process-wide naming strategy and advances Generation, so
// every cache of derived names (scan plans included) re-derives them. The
// strategy is stored before the generation advances: a reader that sees the
// new generation also sees the new strategy. The user-facing entry point is
// orm.UseNamingStrategy.
func SetNaming(n Naming) {
	activeNaming.Store(uint32(n))
	generation.Advance()
}

// Generation identifies the current registrations model metadata is derived
// from. It changes whenever SetNaming or RegisterPlural is called and whenever
// codec.Register replaces a codec. Read it before
// deriving metadata, and stamp the result with it
// (GenCache does both): a result derived while a registration changed then
// carries the older generation and is never served afterwards.
func Generation() uint64 { return generation.Current() }

// ActiveNaming returns the process-wide naming strategy.
func ActiveNaming() Naming { return Naming(activeNaming.Load()) }

// Column returns the default column name for a Go field name.
func (n Naming) Column(goName string) string {
	if n == GormNaming {
		return gormSnake(goName)
	}
	return toSnake(goName)
}

// Table returns the default table name for a Go type name: GORM's plural
// snake_case under GormNaming; the snake_case of the name under NativeNaming,
// pluralized under NativePluralNaming.
func (n Naming) Table(typeName string) string {
	switch n {
	case GormNaming:
		return gormPlural(gormSnake(typeName))
	case NativePluralNaming:
		return pluralizeTable(toSnake(typeName))
	}
	return toSnake(typeName)
}

// IndexName returns the name of a field's unnamed single-column index on
// table: GORM's idx_<table>_<column> under GormNaming (the column derived from
// the Go field name, as GORM does), else ux_<table>_<column> for a unique index
// and ix_<table>_<column> otherwise. A native name fits every backend (see
// FitIndexName); GORM's may be too long for one that keeps fewer than 64
// characters, which shortens it by the same rule when it builds the index.
func (n Naming) IndexName(table, goName, column string, unique bool) string {
	if n == GormNaming {
		return GormIndexName(table, gormSnake(goName))
	}
	name := "ix_" + table + "_" + column
	if unique {
		name = "ux_" + table + "_" + column
	}
	return FitIndexName(name, maxIndexName)
}

// FitIndexName returns name when it is at most limit bytes long. A longer one is
// cut, on a character boundary, and ends in an underscore and the first 8 hex
// digits of the full name's SHA-1, so it depends on the full name alone and two
// names that differ stay different.
func FitIndexName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	hash := nameHash(name)
	cut := max(limit-1-len(hash), 0)
	for !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + "_" + hash
}

// maxIndexName is the length limit of a generated native index name in bytes:
// Postgres cuts a longer identifier silently, so two names could become one, and
// MySQL refuses one of more than 64 characters.
const maxIndexName = 63

// nameHash is the suffix that tells shortened names apart: the first 8 hex
// digits of the SHA-1 of the full name.
func nameHash(name string) string {
	sum := sha1.Sum([]byte(name))
	return hex.EncodeToString(sum[:4])
}

// GormIndexName is GORM's default index name for column of table:
// idx_<table>_<column> with dots turned into underscores, and a name longer than
// 64 characters shortened by FitGormName.
func GormIndexName(table, column string) string {
	return FitGormName(strings.ReplaceAll("idx_"+table+"_"+column, ".", "_"), 0)
}

// GormForeignKeyName is GORM's default name, in full, of the foreign key constraint of
// a relation: fk_<table>_<relation>, where table is that of the model with the relation
// field and relation the field's name in snake_case, with dots turned into underscores.
func GormForeignKeyName(table, relation string) string {
	return strings.ReplaceAll("fk_"+table+"_"+gormSnake(relation), ".", "_")
}

// FitGormName shortens name as GORM does where the database keeps limit characters of
// an identifier, or 64, GORM's default, when limit is 0. A longer name is cut to
// limit-8 bytes, or less so that no character is split, and the first 8 hex digits of
// the full name's SHA-1 follow.
func FitGormName(name string, limit int) string {
	if limit == 0 {
		limit = gormIdentifierMaxLength
	}
	if utf8.RuneCountInString(name) <= limit {
		return name
	}
	cut := limit - 8
	for !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + nameHash(name)
}

// gormIdentifierMaxLength is GORM's default identifier length limit.
const gormIdentifierMaxLength = 64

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
	for i := range last {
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
