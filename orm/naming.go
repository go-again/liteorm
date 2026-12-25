package orm

import "liteorm.org/internal/scan"

// NamingStrategy selects how default column and table names are derived from Go
// identifiers — for fields without an explicit column name and types without a
// TableName method. Explicit names always win. A value outside the constants
// below derives native names. It prints as "native", "native-plural" or "gorm".
type NamingStrategy = scan.Naming

const (
	// NativeNaming is the default. Column and table names are the snake_case of
	// the Go name with a run of capitals kept as one word: UserID -> "user_id",
	// TLSMode -> "tlsmode", APIKey -> "apikey". Table names are singular.
	NativeNaming = scan.NativeNaming
	// NativePluralNaming is NativeNaming with pluralized table names: User ->
	// "users", Category -> "categories", UserProfile -> "user_profiles". The
	// plurals are not GORM-exact (ALBSnippet -> "albsnippets", where GORM writes
	// "alb_snippets"); use GormNaming for GORM's names. Register irregular
	// plurals the rules miss with RegisterPlural.
	NativePluralNaming = scan.NativePluralNaming
	// GormNaming reproduces GORM's default naming strategy exactly, for ASCII
	// identifiers: capital runs split before the next word and GORM's fixed list
	// of common initialisms is honoured (TLSMode -> "tls_mode", APIKey ->
	// "api_key", HAProxyHTTPSRule -> "ha_proxy_http_s_rule"), and table names
	// are GORM's plurals (ALBSnippet -> "alb_snippets", Person -> "people").
	// An index declared without a name is named as GORM names it,
	// idx_<table>_<column>; only where the database keeps less of an identifier than
	// that name has (Postgres, 63 bytes) is it cut and ended in a hash, so that two
	// long names stay two. A foreign key constraint is named as GORM names it too,
	// fk_<table>_<relation> or as a gorm tag says. Use it to open a database GORM created without tagging
	// every field.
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
// relation keys accept either the native or the GORM name under NativeNaming
// and NativePluralNaming, whichever column the model has, and only GORM's
// under GormNaming (GPU -> "gp_uid", as GORM names a GPUID field). Under GormNaming,
// and in a field with a gorm tag, a relation is also resolved in GORM's order, which
// tries a has-one before a belongs-to. Table names follow the strategy (or a
// TableName method), never gorm tags.
//
// AutoMigrate refuses to add a column whose name is the other strategy's name
// for a column the table already has (tlsmode next to tls_mode), whichever
// strategy is active, so a strategy that doesn't match the database fails
// loudly instead of adding an empty duplicate column.
func UseNamingStrategy(s NamingStrategy) { scan.SetNaming(s) }

// RegisterPlural overrides the pluralization of a single irregular word for
// NativePluralNaming's table names — e.g. RegisterPlural("quiz", "quizzes"). Only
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
