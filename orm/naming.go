package orm

import "liteorm.org/internal/scan"

// NamingStrategy selects how default column and table names are derived from Go
// identifiers — for fields without an explicit column name and types without a
// TableName method. Explicit names always win.
type NamingStrategy int

const (
	// NativeNaming is the default. Column and table names are the snake_case of
	// the Go name with a run of capitals kept as one word: UserID -> "user_id",
	// TLSMode -> "tlsmode", APIKey -> "apikey". Table names are singular unless
	// UsePluralTableNames is on.
	NativeNaming NamingStrategy = iota
	// GormNaming reproduces GORM's default naming strategy exactly, for ASCII
	// identifiers: capital runs split before the next word and GORM's fixed list
	// of common initialisms is honoured (TLSMode -> "tls_mode", APIKey ->
	// "api_key", HAProxyHTTPSRule -> "ha_proxy_http_s_rule"), and table names
	// are GORM's plurals (ALBSnippet -> "alb_snippets", Person -> "people").
	// Use it to open a database GORM created without tagging every field.
	GormNaming
)

// UseNamingStrategy sets the process-wide naming strategy for both the orm and
// query front-ends. Call it once at startup, before any model is used: it
// resets the orm schema cache and the scan plans, but a front-end that already
// used a model may have captured its names.
//
// Independently of the strategy, a GORM-tagged model — one with at least one
// `gorm:"…"` field tag, its own or an embedded struct's — always names its
// columns, and infers its relation keys, with GORM's rules, because GORM created
// its table. Its table name still follows the strategy (or its TableName
// method).
//
// AutoMigrate refuses to add a column whose name is the other strategy's name
// for a column the table already has (tlsmode next to tls_mode), whichever
// strategy is active, so a strategy that doesn't match the database fails
// loudly instead of adding an empty duplicate column.
func UseNamingStrategy(s NamingStrategy) {
	if s == GormNaming {
		scan.SetNaming(scan.GormNaming)
	} else {
		scan.SetNaming(scan.NativeNaming)
	}
	schemaCache.Clear()
	colSetCache.Clear()
	goNameCache.Clear()
}

// UsePluralTableNames switches NativeNaming's default table names to pluralized
// snake_case — User -> "users", Category -> "categories", UserProfile ->
// "user_profiles". It is off by default: liteorm otherwise uses the exact
// snake_case of the type name. The plurals are not GORM-exact (ALBSnippet ->
// "albsnippets", where GORM writes "alb_snippets"); use
// UseNamingStrategy(GormNaming) for GORM's names. It has no effect under
// GormNaming, whose table names are always GORM's plurals. A model's own
// TableName() method always wins, regardless of this setting.
//
// It applies to both the orm and query front-ends (they share the naming
// resolver). Call it once at startup, before any schema is resolved; it resets
// the orm schema cache so a toggle takes effect, but other components may have
// already captured a name. Register irregular plurals the rules miss with
// RegisterPlural.
func UsePluralTableNames(on bool) {
	scan.SetPluralTableNames(on)
	schemaCache.Clear()
}

// RegisterPlural overrides the pluralization of a single irregular word for the
// pluralized table-name convention — e.g. RegisterPlural("quiz", "quizzes"). Only
// the last snake_case segment of a table name is inflected, so register the bare
// word, not a compound (register "person", which also covers "blog_person").
// Common irregulars (person, child, man, …) are built in; use this for the rest,
// or for domain words the rule-based pluralizer gets wrong.
//
// Under GormNaming a registered word extends GORM's built-in irregulars: it
// matches the end of the whole table name and is tried after them, as an
// irregular added to GORM's pluralizer would be.
func RegisterPlural(singular, plural string) { scan.RegisterPlural(singular, plural) }
