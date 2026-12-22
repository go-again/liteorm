package orm

import "liteorm.org/internal/scan"

// NamingStrategy selects how default column and table names are derived from Go
// identifiers — for fields without an explicit column name and types without a
// TableName method. Explicit names always win. A value other than NativeNaming
// and GormNaming derives native names.
type NamingStrategy = scan.Naming

const (
	// NativeNaming is the default. Column and table names are the snake_case of
	// the Go name with a run of capitals kept as one word: UserID -> "user_id",
	// TLSMode -> "tlsmode", APIKey -> "apikey". Table names are singular unless
	// UsePluralTableNames is on.
	NativeNaming = scan.NativeNaming
	// GormNaming reproduces GORM's default naming strategy exactly, for ASCII
	// identifiers: capital runs split before the next word and GORM's fixed list
	// of common initialisms is honoured (TLSMode -> "tls_mode", APIKey ->
	// "api_key", HAProxyHTTPSRule -> "ha_proxy_http_s_rule"), and table names
	// are GORM's plurals (ALBSnippet -> "alb_snippets", Person -> "people").
	// An index declared without a name is named as GORM names it,
	// idx_<table>_<column>. Use it to open a database GORM created without
	// tagging every field.
	GormNaming = scan.GormNaming
)

// UseNamingStrategy sets the process-wide naming strategy for both the orm and
// query front-ends. Call it once at startup, before any model is used; it
// invalidates every cache of derived names (orm schemas, scan plans, the query
// builder's column lists), so models resolve afresh under the new strategy.
//
// Independently of the strategy, a field that itself carries a `gorm:"…"` tag
// without column: always gets GORM's column name, because GORM created that
// column. The rule is per field: untagged fields of the same model, or of a
// struct it embeds, follow the strategy, so an unported GORM model with
// untagged acronym fields needs GormNaming or explicit column names. Inferred
// relation keys accept either the native or the GORM name under NativeNaming,
// whichever column the model has, and only GORM's under GormNaming (GPU ->
// "gp_uid", as GORM names a GPUID field). Table names follow the strategy (or a
// TableName method), never gorm tags.
//
// AutoMigrate refuses to add a column whose name is the other strategy's name
// for a column the table already has (tlsmode next to tls_mode), whichever
// strategy is active, so a strategy that doesn't match the database fails
// loudly instead of adding an empty duplicate column.
func UseNamingStrategy(s NamingStrategy) { scan.SetNaming(s) }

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
// resolver). Call it once at startup, before any schema is resolved; every cache
// of derived names re-derives them after a toggle, but a component that copied
// a name earlier keeps it. Register irregular plurals the rules miss with
// RegisterPlural.
func UsePluralTableNames(on bool) {
	scan.SetPluralTableNames(on)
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
// irregular added to GORM's pluralizer would be. Register plurals at startup;
// a schema resolved before the registration is resolved again afterwards.
func RegisterPlural(singular, plural string) { scan.RegisterPlural(singular, plural) }
