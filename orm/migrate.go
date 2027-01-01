package orm

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// MigrateOption configures AutoMigrate and AutoMigrateAll. Every option is
// opt-in: without one, no foreign-key constraint is created but those a tag declares, and
// no live index is replaced.
type MigrateOption func(*migrateConfig)

type migrateConfig struct {
	foreignKeys bool
	// lobOverrides holds per-field mutators (keyed by Go field name) applied over a
	// LOB field's tag-derived options at provision time, so an operator can pick
	// chunk size / compression per database (e.g. from a CLI flag) while the tag
	// stays the default. Each WithLOB* option appends one mutator; unset knobs keep
	// the tag value (merge, not replace).
	lobOverrides map[string][]func(*LOBProvisionOptions)
	// optErr is the first invalid-option error (e.g. a non-positive chunk size).
	// Options can't return errors, so they record it here and AutoMigrate surfaces
	// it before doing any work.
	optErr error
	// previousTables are WithPreviousTableNames entries, merged with the model's
	// PreviousTableNames method when AutoMigrate plans an adoption.
	previousTables []string
	// changedIndexFuncs are the WithChangedIndexReport callbacks.
	changedIndexFuncs []func(IndexChange)
	// replaceChangedIndexes is set by WithReplaceChangedIndexes.
	replaceChangedIndexes bool
	// missingForeignKeys is set by WithMissingForeignKeys.
	missingForeignKeys bool
	// models are the schemas AutoMigrateAll migrates in the call.
	models []*Schema
}

// WithForeignKeys makes AutoMigrate emit a FOREIGN KEY constraint for every
// belongs-to relation on a NEWLY created table (referencing the target's primary
// key). It is off by default — liteorm ships relations as plain columns so additive
// migration and bulk loads stay simple. A table that exists gets no
// constraint, since that can fail on its rows; [WithMissingForeignKeys] adds them. A single relation of any kind can opt in without this global flag via
// the `orm:"constraint:fk"` tag, or by naming what the constraint does, as in
// `orm:"ondelete:cascade"`; `constraint:-` keeps the flag off a relation. Migrate
// referenced tables first, so the target exists when the constraint is created. The
// database names the constraint, except under GormNaming.
func WithForeignKeys() MigrateOption { return func(c *migrateConfig) { c.foreignKeys = true } }

// WithLOBChunkSize overrides the per-object chunk size for the named orm.LOB field
// (by Go field name) when AutoMigrate provisions its content store, taking
// precedence over the field's `lob:"chunk=…"` tag. This makes chunk size an
// operator decision per database — e.g. wired to a CLI flag — while the tag stays
// the default. The size must be positive and at most 1 GiB. It overrides only
// the chunk size; compression keeps its tag value
// unless WithLOBCompression is also given. Like the tag, the value is frozen per
// object at creation and is a default for newly created objects, not a persisted
// property of the database — pass it consistently across launches, and run
// AutoMigrate before the first lob.OpenWriter so the store is provisioned with it.
func WithLOBChunkSize(field string, bytes int) MigrateOption {
	return func(c *migrateConfig) {
		if bytes <= 0 || bytes > maxLOBChunkSize {
			c.recordOptErr(fmt.Errorf("orm: WithLOBChunkSize(%q, %d): chunk size must be between 1 and %d bytes (1 GiB)", field, bytes, maxLOBChunkSize))
			return
		}
		c.addLOBOverride(field, func(o *LOBProvisionOptions) { o.ChunkSize = bytes })
	}
}

// WithLOBCompression overrides the at-rest compression level for the named orm.LOB
// field (by Go field name) when AutoMigrate provisions its content store, taking
// precedence over the field's `lob:"compress=…"` tag. See WithLOBChunkSize for the
// per-object/per-launch semantics; it overrides only compression.
func WithLOBCompression(field string, c Compression) MigrateOption {
	return func(cfg *migrateConfig) {
		if c < CompressionNone || c > CompressionBest {
			cfg.recordOptErr(fmt.Errorf("orm: WithLOBCompression(%q, %v): unknown compression level", field, c))
			return
		}
		cfg.addLOBOverride(field, func(o *LOBProvisionOptions) { o.Compression = c })
	}
}

// WithLOBDedup enables or disables content-addressed block deduplication for the
// named orm.LOB field's store when AutoMigrate provisions it, overriding the
// `lob:"dedup"` tag. Dedup is a store-wide setting fixed at the store's first open
// (see WithLOBChunkSize for the per-database / first-open semantics).
func WithLOBDedup(field string, dedup bool) MigrateOption {
	return func(c *migrateConfig) {
		c.addLOBOverride(field, func(o *LOBProvisionOptions) { o.Dedup = dedup })
	}
}

// WithChangedIndexReport calls fn for each live index that AutoMigrate leaves in
// place although the model declares it differently: the entries of
// [Changes].ChangedIndexes, without a second read of the catalog. The database
// keeps enforcing the live index, so an application that must not run on another
// rule than its model's can fail or alert on it. fn runs after the changes to
// the index's table have been applied, once per index, in the model's index
// order; it is not called for an index [WithReplaceChangedIndexes] replaced.
// Several reports accumulate. AutoMigrate logs a warning for each such index
// whether or not there is a report.
func WithChangedIndexReport(fn func(IndexChange)) MigrateOption {
	return func(c *migrateConfig) {
		if fn == nil {
			c.recordOptErr(fmt.Errorf("orm: WithChangedIndexReport: nil function"))
			return
		}
		c.changedIndexFuncs = append(c.changedIndexFuncs, fn)
	}
}

// WithReplaceChangedIndexes makes AutoMigrate replace each live index the model
// declares differently (an entry of [Changes].ChangedIndexes): it drops the live
// index and creates the model's, so the table ends with the indexes a new one
// would have. It is off by default, because a stricter index can refuse writes
// the live one allowed, and building an index on a large table takes time.
//
// A replacement is all or nothing. On a dialect with transactional DDL (SQLite,
// Postgres, SQL Server) it runs in the transaction of the table's other changes;
// on MySQL it is one ALTER TABLE statement. When the model's index can't be
// built, because live rows already break it, AutoMigrate returns the error and
// the live index stays.
//
// An index a foreign key needs is not replaced. A foreign key references a unique
// index over exactly its referenced columns and every row, and on Postgres and SQL
// Server that very index. MySQL and MariaDB also need an index that starts with the
// referencing columns of each of the table's own foreign keys. When neither the
// model's index nor another live one can take over, AutoMigrate returns an error
// naming the index and the foreign key, before it changes the model's table. On a
// dialect without [dialect.ReferencedIndexIntrospector] the server's own error is
// returned instead.
//
// Nor is an index replaced that a migration's down side could not restore, because
// it has a property LiteORM does not render, such as a Postgres access method other
// than btree or a SQL Server fill factor. AutoMigrate then returns an error naming
// the index and the property, before it changes the model's table.
//
// Only superseded indexes are replaced: a live index the model does not declare
// at all is never dropped. Two are left and reported like any changed index without
// this option, with the reason in [IndexChange].Kept: a UNIQUE table constraint on
// SQLite, which can't be dropped in place, and a unique index with NULLS NOT
// DISTINCT (Postgres), or with a prefix length (MySQL, MariaDB) where the model
// declares none, since the model's unique index refuses other rows.
func WithReplaceChangedIndexes() MigrateOption {
	return func(c *migrateConfig) { c.replaceChangedIndexes = true }
}

func (c *migrateConfig) addLOBOverride(field string, mut func(*LOBProvisionOptions)) {
	if c.lobOverrides == nil {
		c.lobOverrides = map[string][]func(*LOBProvisionOptions){}
	}
	c.lobOverrides[field] = append(c.lobOverrides[field], mut)
}

func (c *migrateConfig) recordOptErr(err error) {
	if c.optErr == nil {
		c.optErr = err
	}
}

// AutoMigrate brings the table for T into being and in sync, additively. It is
// introspection-gated: a non-existent table is CREATEd (with its indexes and any
// m2m junction tables); a failed catalog read is returned as an error naming the
// table, never taken for a missing table; an existing one is synced by ADD COLUMN for anything the
// model gained and by creating each model index (see [Schema.Indexes]) the live
// table has no equivalent of — it never drops or alters types (those are a
// reviewable migration via GenerateMigration). Iterating the model (never the
// live DB) is what makes "never drop" structural. A nomigrate field (gorm
// -:migration) is left out: its column is never created or added, and Diff and
// GenerateMigration never report it.
//
// On a dialect that sorts NULL as the largest value (dialect.FeatNullsSortHigh:
// Postgres), an index column that can hold NULL, by its Go type and without
// notnull, is built NULLS FIRST, the order query.Asc asks for and, read backward, query.Desc, so one index serves
// both. The index options nullsfirst and nullslast choose the place there, and are an error
// that matches errors.ErrUnsupported on any other dialect.
//
// Live indexes are matched by definition — the same ordered columns, uniqueness,
// predicate, directions, prefix lengths and order of NULLs, under any name not taken by another
// model index (see planIndexes). A live index with the model index's columns and
// uniqueness but another predicate, direction, prefix length or order of NULLs, a
// unique one with NULLS NOT DISTINCT, which no model declares, or one with the
// model index's name but another definition is left in place and nothing is created
// over it — no index is ever created under a name a live index holds. The table then keeps enforcing the live index, so AutoMigrate
// logs one warning per such index on the session's logger, naming both indexes
// and how they differ, or one line at Info where only the order of NULLs differs,
// which changes no rule; WithChangedIndexReport hands each to a function,
// WithReplaceChangedIndexes replaces it, Diff reports the pair and
// GenerateMigration emits the SQL that replaces it.
//
// Unique indexes get the soft-delete fix: a partial unique index (... WHERE
// deleted_at IS NULL) where the dialect has partial indexes
// (dialect.FeatPartialIndex: SQLite, Postgres, SQL Server), else a functional
// unique index where it has those (dialect.FeatFunctionalIndex: MySQL 8.0.13+)
// — so a soft-deleted row stops occupying the unique key. A server with neither
// (MariaDB, MySQL before 8.0.13) gets a plain unique index over all rows, so a
// soft-deleted row's value can't be reused there. A unique index with the
// includedeleted option covers every row on each of them. A soft-delete model also gets
// a plain index on its soft-delete column. A model whose index tags can't be
// honored fails schema resolution, so AutoMigrate returns the error before
// running any DDL.
//
// MySQL with restrict_fk_on_non_standard_key on, its default, refuses to change a
// table that a foreign key references by columns without a unique index over exactly
// them, even to add a column. AutoMigrate then returns an error naming the foreign
// key before it changes the table.
//
// A unique index admits any number of rows with NULL in its key. SQL Server
// counts NULLs as equal (dialect.FeatUniqueNullsNotDistinct), so there the index
// of a key with nullable columns is a filtered one, … WHERE column IS NOT NULL
// for each of them. SQL Server doesn't accept a filtered index as the target of
// a foreign key: tag a unique column that others reference notnull.
//
// Processes that start at the same time may all call AutoMigrate. When a table
// needs a change, the changes to it are made under a lock that serializes every
// AutoMigrate of the database (SQLite's write lock, an advisory lock on
// Postgres, a named lock on MySQL, an application lock on SQL Server), after
// reading the catalog again, so each change is made once. On a dialect with
// transactional DDL they also run in one transaction, or in a savepoint of the
// caller's transaction, so a failure leaves the table as it was; on MySQL the
// statements before the failure stay applied. A table that needs no change is
// only read. On Postgres and SQL Server, a call inside a caller's transaction
// holds the lock until that transaction ends.
//
// Before any of that, a model that declares previous table names (its
// PreviousTableNames method, or WithPreviousTableNames) adopts the one that still
// exists by renaming it to the current table, so a renamed model keeps its data;
// an ambiguous state (both tables holding rows, or several previous tables) is an
// error raised before anything changes. See WithPreviousTableNames for the rules
// and for what is atomic on which dialect.
//
// On MySQL 9 and later it logs a warning when the foreign keys of the live tables are ones whose
// ondelete actions that server can leave out, unless it was started with
// innodb_native_foreign_keys=ON.
func AutoMigrate[T any](ctx context.Context, sess liteorm.Session, opts ...MigrateOption) error {
	s, err := SchemaOf[T]()
	if err == nil {
		err = s.storableOn(sess)
	}
	if err != nil {
		return err
	}
	cfg := buildMigrateConfig(opts)
	if cfg.optErr != nil {
		return cfg.optErr
	}
	if err := checkLOBOverrides(cfg, s); err != nil {
		return err
	}
	targets := []adoptTarget{{s: s, extra: cfg.previousTables}}
	if err := checkMissingForeignKeys(ctx, sess, targets, cfg); err != nil {
		return err
	}
	if err := adopt(ctx, sess, targets); err != nil {
		return err
	}
	if _, err = migrateSchema(ctx, sess, s, cfg); err != nil {
		return err
	}
	if err := addMissingForeignKeys(ctx, sess, []*Schema{s}, cfg); err != nil {
		return err
	}
	return warnLostDeletes(ctx, sess, []*Schema{s}, cfg)
}

// AutoMigrateAll runs AutoMigrate for several models in one call, in the order
// given — a one-liner for bringing a whole set of tables into sync:
//
//	orm.AutoMigrateAll(ctx, db, []any{Org{}, Member{}, Project{}}, orm.WithForeignKeys())
//
// Each model is identified by a zero value of its struct type (a value or a
// pointer both work). Migration runs in argument order, so list a referenced table
// before the table that points at it. A foreign key constraint that a has-many or
// has-one relation declares goes on the other model's table when both are in the
// set, and a join table with constraints is created once both of its tables exist.
// With WithMissingForeignKeys the order doesn't matter: a constraint on a table that
// is listed later is added at the end.
//
// Every option applies to every model. An option that names one model's parts is
// an error, reported before anything changes: WithPreviousTableNames always (use
// the model's PreviousTableNames method, or AutoMigrate[T]), and a WithLOB*
// option when a model of the set has no orm.LOB field of that name.
//
// Every model is resolved, and every previous-table adoption (see
// WithPreviousTableNames) is planned and applied as one unit, before any table is
// created or synced — so a foreign key from one adopted table to another still
// resolves. Empty current tables are dropped before any rename, referencing
// tables first. An invalid adoption anywhere in the set is reported before
// anything changes; on a dialect with transactional DDL (SQLite, Postgres, SQL
// Server) the drops and renames also run in one transaction, so a failure part way
// rolls all of them back (on MySQL it leaves the earlier statements applied). The
// tables are then created or synced one at a time, so a failure leaves the ones
// before it done.
func AutoMigrateAll(ctx context.Context, sess liteorm.Session, models []any, opts ...MigrateOption) error {
	schemas := make([]*Schema, 0, len(models))
	for _, m := range models {
		s, err := SchemaOfType(reflect.TypeOf(m))
		if err == nil {
			err = s.storableOn(sess)
		}
		if err != nil {
			return err
		}
		schemas = append(schemas, s)
	}
	cfg := buildMigrateConfig(opts)
	if cfg.optErr != nil {
		return cfg.optErr
	}
	if len(cfg.previousTables) > 0 {
		return fmt.Errorf("orm: AutoMigrateAll: WithPreviousTableNames(%q) names the previous tables of one model; declare them with the model's PreviousTableNames method, or migrate that model with AutoMigrate", cfg.previousTables)
	}
	for _, s := range schemas {
		if err := checkLOBOverrides(cfg, s); err != nil {
			return err
		}
	}
	cfg.models = schemas
	targets := make([]adoptTarget, len(schemas))
	for i, s := range schemas {
		targets[i] = adoptTarget{s: s}
	}
	if err := checkMissingForeignKeys(ctx, sess, targets, cfg); err != nil {
		return err
	}
	if err := adopt(ctx, sess, targets); err != nil {
		return err
	}
	var postponed []*Schema
	for _, s := range schemas {
		later, err := migrateSchema(ctx, sess, s, cfg)
		if err != nil {
			return err
		}
		if later {
			postponed = append(postponed, s)
		}
	}
	for _, s := range postponed { // every table exists now
		if _, err := applySchema(ctx, sess, s, cfg); err != nil {
			return err
		}
	}
	if err := addMissingForeignKeys(ctx, sess, schemas, cfg); err != nil {
		return err
	}
	return warnLostDeletes(ctx, sess, schemas, cfg)
}

func buildMigrateConfig(opts []MigrateOption) migrateConfig {
	var cfg migrateConfig
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}

// migrateSchema is the additive, introspection-gated migration for one resolved
// schema — the shared core of AutoMigrate[T] and AutoMigrateAll: it brings the
// schema's tables, indexes and search sidecars up to the model, reports the
// changed indexes and foreign keys it left, then provisions the large-object stores.
// postponed says that a join table waits for a table that doesn't exist yet.
func migrateSchema(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) (postponed bool, err error) {
	plan, err := applySchema(ctx, sess, s, cfg)
	if err != nil {
		return false, err
	}
	for _, f := range plan.driftedKeys {
		attrs := f.logAttrs()
		if f.live == nil && addsConstraints(sess.Dialect()) {
			if cfg.missingForeignKeys {
				continue // it is added when every table exists
			}
			attrs = append(attrs, slog.String("added_by", "orm.WithMissingForeignKeys"))
		}
		sess.Logger().LogAttrs(ctx, slog.LevelWarn, "orm: a foreign key differs from the model's constraint and was left as it is", attrs...)
	}
	for _, c := range plan.replaced {
		sess.Logger().LogAttrs(ctx, slog.LevelInfo, "orm: replaced a live index that differed from the model", c.logAttrs()...)
	}
	for _, c := range plan.changed {
		level := slog.LevelWarn
		if c.nullOrderOnly {
			level = slog.LevelInfo
		}
		sess.Logger().LogAttrs(ctx, level, "orm: a live index differs from the model and was left in place", c.logAttrs()...)
		for _, fn := range cfg.changedIndexFuncs {
			fn(c.IndexChange)
		}
	}
	for _, f := range plan.created {
		if method := unheardGormType(f, sess.Dialect()); method != "" {
			sess.Logger().LogAttrs(ctx, slog.LevelWarn, "orm: a column may have another type than the one its Go type names for gorm; declare it with type:, or give the Go type a ColumnTypes method",
				slog.String("table", s.Table), slog.String("column", f.Column), slog.String("go_type", f.goType.String()),
				slog.String("created_as", columnType(f, sess.Dialect())), slog.String("method", method))
		}
	}
	// Loud error if a LOB field is present but no provisioner is registered (the
	// dialect/sqlite/lob import is missing); a no-op for a model with no LOB
	// fields. A provisioner works on the database handle, not in a transaction.
	return plan.postponed, provisionLOBs(ctx, sess, s, cfg)
}

// logAttrs describes the change for a log record.
func (c IndexChange) logAttrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("table", c.Table), slog.String("live_index", c.Live.Name),
		slog.String("model_index", c.Model.Name), slog.String("difference", c.Difference),
	}
	if c.Kept != "" {
		attrs = append(attrs, slog.String("kept", c.Kept))
	}
	return attrs
}

// schemaPlan is what one model's tables need to match it.
type schemaPlan struct {
	// stmts are the DDL statements to run, in order; none when the tables match.
	stmts []string
	// refresh are idempotent statements to run after stmts: those of a search
	// sidecar that exists, which restore a missing sync trigger. They are no
	// reason to take a lock.
	refresh  []string
	changed  []keptIndex   // superseded live indexes left in place
	replaced []IndexChange // superseded live indexes stmts replaces
	created  []*Field      // the columns stmts create

	constraints map[string]tableForeignKeys // the foreign keys that a statement of stmts creates
	added       map[string]foreignKeyDrift  // the foreign key that a statement of stmts adds to a table that exists
	driftedKeys []foreignKeyDrift           // declared foreign keys that existing tables have otherwise
	postponed   bool                        // a join table waits for the table of its target
}

// keptIndex is a superseded live index left in place.
type keptIndex struct {
	IndexChange
	// nullOrderOnly: it enforces the model's rule, and only keeps NULLs elsewhere.
	nullOrderOnly bool
}

// planSchema reads the catalog and plans, without changing anything, what s's
// tables need: the table itself with its indexes, or the columns and indexes an
// existing one lacks, then the absent junction tables, then the search
// sidecars.
func planSchema(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) (schemaPlan, error) {
	d := sess.Dialect()
	var plan schemaPlan
	if err := checkNameLengths(s, d); err != nil {
		return plan, err
	}
	// Render every index first: one the dialect can't build fails here, before
	// any DDL runs.
	creates, err := indexSQL(s, d)
	if err != nil {
		return plan, err
	}
	existing, err := tryIntrospect(ctx, sess, s.Table)
	if err != nil {
		return plan, err
	}
	if err := checkColumnTypes(s, d, existing); err != nil {
		return plan, err
	}
	creating := len(existing) == 0
	fks, err := foreignKeysFor(s, cfg)
	if err != nil {
		return plan, err
	}
	declared, err := constraintsOfChildren(ctx, sess, s, cfg, creating)
	if err != nil {
		return plan, err
	}
	if creating {
		if err := checkForeignKeys(d, s.Table, fks, s.notNullColumn); err != nil {
			return plan, err
		}
		if err := findMissingTables(ctx, sess, fks, s.Table); err != nil {
			return plan, err
		}
		migrates := func(table string) bool { return table == s.Table || cfg.migrates(table) }
		if err := checkReferencedKeys(ctx, sess, s.Table, fks, migrates); err != nil {
			return plan, err
		}
		typed, err := withKeyTypes(ctx, sess, s, fks, func(*Field) bool { return true })
		if err != nil {
			return plan, err
		}
		fks = slices.DeleteFunc(fks, func(fk foreignKey) bool { return cfg.addableLater(d, fk) })
		// The unique index that a constraint on the table's own column needs comes after the table.
		var onIndex []foreignKey
		if addsConstraints(d) {
			onIndex = slices.DeleteFunc(slices.Clone(fks), func(fk foreignKey) bool { return !s.refersToOwnIndex(fk) })
			fks = slices.DeleteFunc(fks, s.refersToOwnIndex)
		}
		plan.stmts = append([]string{plan.withConstraints(createTableSQL(typed, d, fks), s.Table, fks)}, creates...)
		for _, fk := range onIndex {
			plan.addForeignKey(d, foreignKeyDrift{table: s.Table, want: fk})
		}
		plan.created = s.Fields
	} else {
		if err := plan.syncTable(ctx, sess, s, existing, fks, cfg); err != nil {
			return plan, err
		}
		declared = append(declared, tableForeignKeys{table: s.Table, keys: fks})
	}
	joins, err := plan.addJunctionTables(ctx, sess, s, cfg)
	if err != nil {
		return plan, err
	}
	if plan.driftedKeys, err = driftedForeignKeys(ctx, sess, append(declared, joins...)); err != nil {
		return plan, err
	}
	return plan, plan.addSearch(ctx, sess, s)
}

// checkNameLengths refuses a name of a table or column of s that the database would cut:
// it creates the shorter one without an error, and the next migration, which looks for the
// whole name, creates it again.
func checkNameLengths(s *Schema, d dialect.Dialect) error {
	l, ok := d.(dialect.IdentifierLimiter)
	if !ok {
		return nil
	}
	limit := l.MaxIdentifierBytes()
	check := func(what, name, remedy string) error {
		if len(name) <= limit {
			return nil
		}
		return fmt.Errorf("orm: model %s: the name of %s %q has %d bytes and %s keeps %d: %s", s.Type.Name(), what, name, len(name), d.Name(), limit, remedy)
	}
	if err := check("table", s.Table, "give the model a shorter TableName"); err != nil {
		return err
	}
	for _, f := range s.Fields {
		if f.NoMigrate {
			continue
		}
		if err := check("column", f.Column, "name a shorter column in the tag of field "+f.GoName); err != nil {
			return err
		}
	}
	for _, rel := range relationsByName(s) {
		if rel.Kind != RelManyToMany {
			continue
		}
		remedy := "name a shorter one in the tag of field " + rel.GoName
		if err := cmp.Or(check("join table", rel.JoinTable, remedy), check("join column", rel.OwnerFK, remedy), check("join column", rel.TargetFK, remedy)); err != nil {
			return err
		}
	}
	return nil
}

// checkColumnTypes refuses a field whose column is not among existing and that can only have
// one of a type that the model doesn't name: no value would go into any other.
func checkColumnTypes(s *Schema, d dialect.Dialect, existing []ColumnInfo) error {
	for _, f := range s.Fields {
		if f.NoMigrate || f.Codec != "" || !scan.NeedsColumnType(d, f.goType) || declaredType(f, d) != "" ||
			slices.ContainsFunc(existing, func(c ColumnInfo) bool { return strings.EqualFold(c.Name, f.Column) }) {
			continue
		}
		return fmt.Errorf("orm: model %s: field %s: %s has no column type for a %s: name one with type:, or store it through a codec, such as codec:json", s.Type.Name(), f.GoName, d.Name(), f.goType)
	}
	return nil
}

// syncTable plans the model columns the live table (existing) lacks, each in the type that
// the constraint the model wants on it, one of fks, needs, the model
// indexes it has no equivalent of and, when cfg asks for it, the replacement of
// the live indexes the model supersedes. It refuses the whole table if one
// column would duplicate another under its other naming, or if the server refuses to
// change the table because of a foreign key that references it.
func (p *schemaPlan) syncTable(ctx context.Context, sess liteorm.Session, s *Schema, existing []ColumnInfo, fks []foreignKey, cfg migrateConfig) error {
	d := sess.Dialect()
	have := map[string]bool{}
	for _, c := range existing {
		have[strings.ToLower(c.Name)] = true
	}
	claimed := modelColumns(s)
	for _, f := range s.Fields {
		if live, ok := namingVariant(f, have, claimed); ok {
			return namingCollisionError(s.Table, f, live)
		}
	}
	if err := checkEmbeddedIDs(ctx, sess, s); err != nil {
		return err
	}
	missing := func(f *Field) bool { return !f.NoMigrate && !have[strings.ToLower(f.Column)] }
	typed, err := withKeyTypes(ctx, sess, s, fks, missing)
	if err != nil {
		return err
	}
	// built is the index each statement creates, nil for one that adds a column.
	var built []*indexSpec
	for _, f := range inAddOrder(typed.Fields) {
		if missing(f) {
			if f.PrimaryKey && f.AutoIncrement && !d.Features().Has(dialect.FeatIdentity) {
				return fmt.Errorf("orm: table %q has no column %q, the auto-increment key of the model %s, and %s can't add one to a table that exists: the rows inserted into it would have no key; rebuild the table, or, for the join table of a relation, migrate its own model before that of the relation or in the same AutoMigrateAll", s.Table, f.Column, s.Type.Name(), d.Name())
			}
			p.stmts = append(p.stmts, addColumnSQL(s.Table, f, d))
			p.created = append(p.created, f)
			built = append(built, nil)
		}
	}
	idx, err := planIndexes(ctx, sess, s, d)
	if err != nil {
		return err
	}
	var refs referencedIndexes
	if len(built) > 0 || len(idx.create) > 0 || cfg.replaceChangedIndexes && len(idx.changed) > 0 {
		if refs, err = readReferencedIndexes(ctx, sess, s.Table); err != nil {
			return err
		}
	}
	for _, c := range idx.changed {
		change := c.change(s.Table, d)
		if !cfg.replaceChangedIndexes || change.Kept != "" {
			p.changed = append(p.changed, keptIndex{change, c.nullOrderOnly(d)})
			continue
		}
		stmts, _, err := replaceIndexSQL(d, c.live, c.spec)
		if err != nil {
			return err
		}
		if r := refuseReplacement(d, c, refs); r.why != "" {
			return fmt.Errorf("orm: table %s: %s; %s, or migrate without WithReplaceChangedIndexes to keep the index", s.Table, r.why, r.yourself)
		}
		p.stmts = append(p.stmts, stmts...)
		p.replaced = append(p.replaced, change)
		built = append(built, &c.spec)
	}
	for _, c := range idx.create {
		stmt, err := createIndexSQL(d, c.spec)
		if err != nil {
			return err
		}
		p.stmts = append(p.stmts, stmt)
		built = append(built, &c.spec)
	}
	if fks := refs.blocking(built); len(fks) > 0 {
		return fmt.Errorf("orm: table %s: %s", s.Table, blockedBy(fks))
	}
	return nil
}

// checkEmbeddedIDs returns an error when the live table of s has the ID of a struct that s
// embeds with a prefix in its primary key, which the model hasn't. Such a table doesn't
// count the model's key, and may hold one value of it in several rows.
func checkEmbeddedIDs(ctx context.Context, sess liteorm.Session, s *Schema) error {
	if !slices.ContainsFunc(s.Fields, func(f *Field) bool { return f.embeddedID }) {
		return nil
	}
	cols, err := columnsOf(ctx, sess, s.Table)
	if err != nil {
		return fmt.Errorf("orm: reading the columns of %q: %w", s.Table, err)
	}
	keyed := func(name string) bool {
		return slices.ContainsFunc(cols, func(c ColumnInfo) bool { return c.PKPos > 0 && strings.EqualFold(c.Name, name) })
	}
	for _, f := range s.Fields {
		if f.embeddedID && keyed(f.Column) {
			return fmt.Errorf("orm: the primary key of table %q includes %q, but the model %s has it as an ordinary column, since it is the ID of an embedded struct; make the key of the table (%s), or tag %s pk to keep it in the key",
				s.Table, f.Column, s.Type.Name(), strings.Join(s.pkColumns(), ", "), scan.FieldPath(s.Type, f.GoIndex))
		}
	}
	return nil
}

// addJunctionTables plans the junction table of each many-to-many relation of
// s that does not yet exist, in the order of the relations' field names so the
// DDL sequence is stable. Two relations may share one table. One that is the table of a
// model in the same call is left to that model. It returns the foreign keys
// declared on those that exist. One with foreign keys waits for the table of its target:
// for the end of the call that migrates the target too, else for the target's own migration
// if its model has a relation through the same table.
func (p *schemaPlan) addJunctionTables(ctx context.Context, sess liteorm.Session, s *Schema, cfg migrateConfig) ([]tableForeignKeys, error) {
	d := sess.Dialect()
	var declared []tableForeignKeys
	planned := tableSet{fold: foldsTableNames(d)}
	for _, rel := range relationsByName(s) {
		if rel.Kind != RelManyToMany || planned.has(rel.JoinTable) {
			continue
		}
		planned.names = append(planned.names, rel.JoinTable)
		fks, err := joinTableForeignKeys(s, rel, cfg)
		if err != nil {
			return nil, err
		}
		jcols, err := tryIntrospect(ctx, sess, rel.JoinTable)
		if err != nil {
			return nil, err
		}
		if len(jcols) > 0 {
			if !cfg.migrates(rel.JoinTable) { // else its own model has compared them
				declared = append(declared, tableForeignKeys{table: rel.JoinTable, keys: fks})
			}
			continue
		}
		if cfg.migrates(rel.JoinTable) { // its own model, later in the call, creates it
			continue
		}
		if err := checkForeignKeys(d, rel.JoinTable, fks, func(string) bool { return true }); err != nil {
			return nil, err
		}
		if err := findMissingTables(ctx, sess, fks, s.Table); err != nil {
			return nil, err
		}
		if err := checkReferencedKeys(ctx, sess, rel.JoinTable, fks, func(table string) bool { return table == s.Table || cfg.migrates(table) }); err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(fks, func(fk foreignKey) bool { return fk.noTable }); i >= 0 {
			later := cfg.migrates(fks[i].RefTable)
			if t, err := schemaOf(rel.Target); err == nil && !later {
				later = slices.ContainsFunc(t.relations, func(r *Relation) bool { return r.Kind == RelManyToMany && r.JoinTable == rel.JoinTable })
			}
			if !later {
				return nil, fmt.Errorf("orm: %s: the join table %s refers to %s, which doesn't exist: migrate %s first, or both with AutoMigrateAll", fks[i].source, rel.JoinTable, fks[i].RefTable, rel.Target.Name())
			}
			p.postponed = true
			continue
		}
		constrained := func(column string) bool {
			return slices.ContainsFunc(fks, func(fk foreignKey) bool { return fk.Column == column })
		}
		owner, err := keyAsLive(ctx, sess, s.Table, s.fieldByColumn(rel.OwnerKey), constrained(rel.OwnerFK))
		if err != nil {
			return nil, err
		}
		target, err := keyAsLive(ctx, sess, scan.TableNameOf(rel.Target), columnsOnly(rel.Target).fieldByColumn(rel.TargetKey), constrained(rel.TargetFK))
		if err != nil {
			return nil, err
		}
		p.stmts = append(p.stmts, p.withConstraints(createJoinTableSQL(rel, owner, target, fks, d), rel.JoinTable, fks))
	}
	return declared, nil
}

// withConstraints records the foreign keys that stmt, which creates table, declares, and
// returns stmt.
func (p *schemaPlan) withConstraints(stmt, table string, fks []foreignKey) string {
	if len(fks) > 0 {
		if p.constraints == nil {
			p.constraints = map[string]tableForeignKeys{}
		}
		p.constraints[stmt] = tableForeignKeys{table: table, keys: fks}
	}
	return stmt
}

// addSearch plans the model's declared search sidecars (full-text / vector) on
// a backend that implements dialect.SearchProvisioner; on any other the
// capability is optional and nothing is planned.
func (p *schemaPlan) addSearch(ctx context.Context, sess liteorm.Session, s *Schema) error {
	sp, ok := sess.Dialect().(dialect.SearchProvisioner)
	if !ok {
		return nil
	}
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return err
		}
		stmts, err := sp.ProvisionSearchSQL(spec)
		if err != nil {
			return err
		}
		live, err := tryIntrospect(ctx, sess, spec.Name)
		if err != nil {
			return err
		}
		if len(live) == 0 {
			p.stmts = append(p.stmts, stmts...)
		} else {
			p.refresh = append(p.refresh, stmts...)
		}
	}
	return nil
}

// exec runs the plan's statements on sess.
func (p *schemaPlan) exec(ctx context.Context, sess liteorm.Session) error {
	for _, stmt := range slices.Concat(p.stmts, p.refresh) {
		if _, err := sess.Exec(ctx, stmt); err != nil {
			if c, ok := p.constraints[stmt]; ok {
				return foreignKeyError(sess.Dialect(), c.table, c.keys, err)
			}
			if f, ok := p.added[stmt]; ok {
				return addForeignKeyError(f.table, f.want, err)
			}
			return err
		}
	}
	return nil
}

// searchSpecOf lowers a SearchIndex into the dialect-neutral dialect.SearchSpec,
// resolving Go field names to columns and supplying the base table's primary key
// (which keys the sidecar).
func searchSpecOf(s *Schema, ix SearchIndex) (dialect.SearchSpec, error) {
	if err := s.requireSinglePK(fmt.Sprintf("search index %q", ix.Name)); err != nil {
		return dialect.SearchSpec{}, err
	}
	colOf := make(map[string]string, len(s.Fields))
	for _, f := range s.Fields {
		colOf[f.GoName] = f.Column
	}
	spec := dialect.SearchSpec{
		Name:     ix.Name,
		Table:    s.Table,
		PKColumn: s.PK.Column,
		PKType:   s.PK.dialField.GoType,
	}
	switch ix.Kind {
	case dialect.SearchVector:
		spec.Kind = dialect.SearchVector
		spec.Dim, spec.Metric, spec.Encoding = ix.Dim, ix.Metric, ix.Encoding
		col, stored := colOf[ix.Fields[0]] // stored == the embedding is a real base column
		if !stored {
			col = ix.Fields[0]
		}
		spec.Columns = []string{col}
		// Trigger mode copies a stored base column into the sidecar; hook mode keeps
		// the embedding sidecar-only. Auto picks triggers when it can (the embedding
		// is stored), else hooks.
		switch ix.Sync {
		case SyncTriggers:
			if !stored {
				return dialect.SearchSpec{}, fmt.Errorf("orm: vector index %q is trigger-synced but field %q is not a stored column (remove orm:%q to store it, or use hook sync)", ix.Name, ix.Fields[0], "-")
			}
			spec.Sync = dialect.SearchSyncTriggers
		case SyncHooks:
			spec.Sync = dialect.SearchSyncHooks
		default:
			if stored {
				spec.Sync = dialect.SearchSyncTriggers
			} else {
				spec.Sync = dialect.SearchSyncHooks
			}
		}
	case dialect.SearchFullText:
		// FTS5 external content is keyed by the integer rowid, so a non-integer PK
		// can't drive it (the trigger would assign a TEXT key to rowid and fail at
		// the first write). Reject it at migrate time, not as a datatype mismatch later.
		if !spec.RowidKeyed() {
			return dialect.SearchSpec{}, fmt.Errorf("orm: full-text index %q requires an integer primary key — FTS5 is keyed by integer rowid, but %q has a %q key", ix.Name, s.Table, spec.PKType)
		}
		spec.Kind = dialect.SearchFullText
		spec.Tokenizer, spec.Prefix, spec.Detail, spec.Content = ix.Tokenizer, ix.Prefix, ix.Detail, ix.Content
		spec.Sync = dialect.SearchSyncTriggers // FTS external-content is kept in sync by triggers
		for _, fn := range ix.Fields {
			c, ok := colOf[fn]
			if !ok {
				return dialect.SearchSpec{}, fmt.Errorf("orm: full-text index %q field %q is not a column", ix.Name, fn)
			}
			spec.Columns = append(spec.Columns, c)
		}
	}
	return spec, nil
}

// SearchSpecs returns the resolved, dialect-neutral search specifications for T —
// sidecar names defaulted, field names resolved to columns, sync mode resolved.
// The typed search helpers use it to locate a model's sidecars without
// re-deriving them. The result is in the same order as Schema.SearchIndexes.
func SearchSpecs[T any]() ([]dialect.SearchSpec, error) {
	s, err := SchemaOf[T]()
	if err != nil {
		return nil, err
	}
	out := make([]dialect.SearchSpec, 0, len(s.SearchIndexes))
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, nil
}

// DropSearchIndexes drops the search sidecars declared by T (idempotent). It is a
// no-op on a backend without dialect.SearchProvisioner.
func DropSearchIndexes[T any](ctx context.Context, sess liteorm.Session) error {
	s, err := SchemaOf[T]()
	if err != nil {
		return err
	}
	sp, ok := sess.Dialect().(dialect.SearchProvisioner)
	if !ok {
		return nil
	}
	for _, ix := range s.SearchIndexes {
		spec, err := searchSpecOf(s, ix)
		if err != nil {
			return err
		}
		stmts, err := sp.DropSearchSQL(spec)
		if err != nil {
			return err
		}
		for _, stmt := range stmts {
			if _, err := sess.Exec(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

// plannedIndex pairs a model index with its rendering and, when it supersedes
// one, the live index.
type plannedIndex struct {
	model Index
	spec  indexSpec
	info  IndexInfo // superseded live index (changed only)
	live  indexSpec // superseded live index, rendered (changed only)
}

// change describes a superseded pair on table.
func (p plannedIndex) change(table string, d dialect.Dialect) IndexChange {
	return IndexChange{Table: table, Live: p.info, Model: p.model, Difference: indexDifference(p.live, p.spec, syntaxOf(d)), Kept: keptBecause(d, p.live, p.spec)}
}

// nullOrderOnly reports whether the pair differs in the order of NULLs and nothing else.
func (p plannedIndex) nullOrderOnly(d dialect.Dialect) bool {
	live := p.live
	live.Nulls = p.spec.Nulls
	return !sameNullOrder(p.live.Nulls, p.spec.Nulls) && indexDifference(live, p.spec, syntaxOf(d)) == ""
}

// indexPlan is the outcome of comparing the model's indexes with the live
// table's: the model indexes to create, the live ones the model supersedes, and
// the live ones no model index claimed (see unmatchedIndexes for which of those
// Diff reports).
type indexPlan struct {
	create    []plannedIndex
	changed   []plannedIndex
	unclaimed []IndexInfo
}

// planIndexes compares the model's indexes with the live table's. Each live
// index is claimed by at most one model index, in four steps, each run over
// every model index before the next starts:
//
//  1. Same-name exact match. A model index claims the live index with its name
//     when that has the same ordered columns, uniqueness, an equivalent
//     predicate (see canonicalSQL), the same directions, the same prefix lengths
//     (see samePrefix) and the same order of NULLs (see nullOrder), and no rule of its own (see indexProperties). A live index
//     of another kind than CREATE INDEX builds (see IndexInfo.Columns) never
//     matches, in this step or the next, and is claimed by none in step 3 but
//     the model index with its name.
//  2. Any-name exact match. A model index still unmatched claims an unclaimed
//     live index with the same definition under another name. A live index
//     named after another model index is reserved for that index: a first
//     sweep skips every such live index; each further sweep may take one
//     whose namesake matched in step 1 or an earlier sweep, since that model
//     index no longer needs it. Sweeps repeat until one matches nothing new,
//     so a chain of such hand-offs resolves in full.
//  3. Supersede. A model index still unmatched claims the live index with its
//     name. If that is an expression index (a key part that is not a plain
//     column), which can't be compared by definition, the model index counts
//     as present and nothing is reported; otherwise the definitions differ.
//     Failing a same-named one, it claims an unclaimed live index with its
//     ordered columns and uniqueness but another predicate, direction, prefix
//     length, order of NULLs or rule, never one still reserved for another model index. A superseded
//     pair is reported (ChangedIndexes) and nothing is created.
//  4. Create. A model index left without a claim is created. No live index
//     holds its name: a model index unmatched after step 2 has its namesake
//     reserved for it, so step 3 claims that live index for it.
//
// Each step visits model indexes with a generated name (ux_/ix_<table>_<column>,
// or idx_<table>_<column> under GormNaming)
// first and the rest by name, and tries live candidates by name, so the plan
// does not depend on field, tag or catalog order; when two model indexes could
// supersede one live index, the one named in a tag is the one created. A live
// index left unclaimed matches no model index.
//
// Dialects with only [dialect.IndexIntrospector] match by name and report no
// changed or unclaimed indexes (a name says nothing about the definition, nor
// whether the index backs the primary key); dialects with neither plan nothing.
func planIndexes(ctx context.Context, sess liteorm.Session, s *Schema, d dialect.Dialect) (indexPlan, error) {
	specs, err := modelIndexSpecs(s, d)
	if err != nil {
		return indexPlan{}, err
	}
	models := slices.Clone(s.Indexes)
	for i := range models {
		models[i].Name = specs[i].Name
	}
	if _, ok := d.(dialect.IndexDefinitionIntrospector); !ok {
		var plan indexPlan
		if _, ok := d.(dialect.IndexIntrospector); !ok {
			return plan, nil // optional capability — skip the additive index sync
		}
		names, err := introspectIndexNames(ctx, sess, s.Table)
		if err != nil {
			return plan, err
		}
		for i, spec := range specs {
			if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, spec.Name) }) {
				plan.create = append(plan.create, plannedIndex{model: models[i], spec: spec})
			}
		}
		return plan, nil
	}
	live, err := IntrospectIndexes(ctx, sess, s.Table)
	if err != nil {
		return indexPlan{}, err
	}
	if err := dropFullPrefixes(ctx, sess, s.Table, specs, live); err != nil {
		return indexPlan{}, err
	}
	return claimIndexes(s.Table, models, specs, live, syntaxOf(d)), nil
}

// dropFullPrefixes clears each prefix length in specs that reaches the length of its
// live column: the server indexes such a column whole and reports no prefix length.
// It reads the columns only when a live index holds whole a column that a model
// index declares a prefix length for.
func dropFullPrefixes(ctx context.Context, sess liteorm.Session, table string, specs []indexSpec, live []IndexInfo) error {
	whole := func(col string) bool {
		return slices.ContainsFunc(live, func(l IndexInfo) bool {
			for i, c := range l.Columns {
				if strings.EqualFold(c, col) && l.prefix[i] == 0 {
					return true
				}
			}
			return false
		})
	}
	var width map[string]int
	for s, spec := range specs {
		if spec.Where != "" {
			continue // key parts are expressions, which keep the length they were given
		}
		for i, n := range spec.Prefix {
			if n == 0 || !whole(spec.Columns[i]) {
				continue
			}
			if width == nil {
				cols, err := columnsOf(ctx, sess, table)
				if err != nil {
					return err
				}
				width = make(map[string]int, len(cols))
				for _, c := range cols {
					if m := limitedType.FindStringSubmatch(c.Type); m != nil {
						width[strings.ToLower(c.Name)], _ = strconv.Atoi(m[1])
					}
				}
			}
			if w := width[strings.ToLower(spec.Columns[i])]; w > 0 && n >= w {
				spec.Prefix = slices.Clone(spec.Prefix) // the schema's
				spec.Prefix[i] = 0
				specs[s] = spec
			}
		}
	}
	return nil
}

// limitedType matches a catalog type whose only parameter is a length in
// characters or bytes, varchar(255) or varbinary(16).
var limitedType = regexp.MustCompile(`(?i)(?:char|binary)\((\d+)\)`)

// claimIndexes is planIndexes' claiming over introspected live indexes; specs
// renders models one for one, and predicates compare under syn. The plan lists model indexes in models' order and
// unclaimed live indexes in live's order.
func claimIndexes(table string, models []Index, specs []indexSpec, live []IndexInfo, syn sqlSyntax) indexPlan {
	c := newIndexClaimer(table, models, specs, live)
	c.syn = syn
	c.claimByName()
	c.claimByDefinition()
	c.claimSuperseded()
	return c.plan()
}

// indexClaimer holds the state planIndexes' claiming steps share: which live
// index each model index claimed, and how.
type indexClaimer struct {
	table  string
	models []Index
	specs  []indexSpec // models, rendered
	live   []IndexInfo
	syn    sqlSyntax
	// modelOrder visits model indexes with a generated name first, the rest by
	// name; liveOrder visits live indexes by name.
	modelOrder, liveOrder []int
	claimedBy             []int  // model index claiming each live index, or -1
	matched               []bool // model indexes that claimed a live index
	superseded            []int  // live index each model index supersedes, or -1
	// settled marks the model indexes matched before the current sweep of
	// claimByDefinition; nil during the first sweep.
	settled []bool
}

func newIndexClaimer(table string, models []Index, specs []indexSpec, live []IndexInfo) *indexClaimer {
	c := &indexClaimer{
		table: table, models: models, specs: specs, live: live,
		modelOrder: make([]int, len(specs)),
		liveOrder:  make([]int, len(live)),
		claimedBy:  make([]int, len(live)),
		matched:    make([]bool, len(specs)),
		superseded: make([]int, len(specs)),
	}
	for i := range c.modelOrder {
		c.modelOrder[i] = i
		c.superseded[i] = -1
	}
	slices.SortStableFunc(c.modelOrder, func(a, b int) int {
		ga, gb := generatedIndexName(table, models[a]), generatedIndexName(table, models[b])
		if ga != gb {
			if ga {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(specs[a].Name), strings.ToLower(specs[b].Name))
	})
	for j := range c.liveOrder {
		c.liveOrder[j] = j
		c.claimedBy[j] = -1
	}
	slices.SortStableFunc(c.liveOrder, func(a, b int) int {
		return strings.Compare(strings.ToLower(live[a].Name), strings.ToLower(live[b].Name))
	})
	return c
}

// claimByName is step 1: a model index claims the live index with its name
// and definition.
func (c *indexClaimer) claimByName() {
	c.step(func(i, j int) bool { return c.sameName(i, j) && c.exact(i, j) }, c.match)
}

// claimByDefinition is step 2: a model index claims a live index with its
// definition under any name, never one reserved for another model index:
// first while every namesake is still open, then again, with the namesakes
// matched so far settled, until a sweep matches nothing new.
func (c *indexClaimer) claimByDefinition() {
	for {
		c.step(func(i, j int) bool { return c.exact(i, j) && !c.reserved(i, j) }, c.match)
		if slices.Equal(c.settled, c.matched) {
			return
		}
		c.settled = slices.Clone(c.matched)
	}
}

// claimSuperseded is step 3: a model index claims the live index with its name
// (an expression index there counts as a match), else one with its shape that
// is not reserved for another model index, and supersedes it.
func (c *indexClaimer) claimSuperseded() {
	c.step(c.sameName, func(i, j int) {
		if !c.live[j].Expression {
			c.superseded[i] = j
		}
	})
	c.step(func(i, j int) bool { return c.sameShape(i, j) && !c.reserved(i, j) }, func(i, j int) { c.superseded[i] = j })
}

// plan is step 4: it lists the superseded pairs, the model indexes left
// without a claim (to create) and the live indexes left unclaimed.
func (c *indexClaimer) plan() indexPlan {
	var plan indexPlan
	for i, spec := range c.specs {
		p := plannedIndex{model: c.models[i], spec: spec}
		switch j := c.superseded[i]; {
		case j >= 0:
			p.info, p.live = c.live[j], liveIndexSpec(c.table, c.live[j])
			plan.changed = append(plan.changed, p)
		case !c.matched[i]:
			plan.create = append(plan.create, p)
		}
	}
	for j, l := range c.live {
		if c.claimedBy[j] < 0 {
			plan.unclaimed = append(plan.unclaimed, l)
		}
	}
	return plan
}

// step runs one claiming step over every model index still unmatched: each
// claims the first unclaimed live index ok accepts, and onClaim records it.
func (c *indexClaimer) step(ok func(i, j int) bool, onClaim func(i, j int)) {
	for _, i := range c.modelOrder {
		if c.matched[i] {
			continue
		}
		if j := c.claim(i, ok); j >= 0 {
			c.matched[i] = true
			onClaim(i, j)
		}
	}
}

// claim gives model index i the first unclaimed live index (in live order)
// that ok accepts, and returns it, or -1.
func (c *indexClaimer) claim(i int, ok func(i, j int) bool) int {
	for _, j := range c.liveOrder {
		if c.claimedBy[j] < 0 && ok(i, j) {
			c.claimedBy[j] = i
			return j
		}
	}
	return -1
}

// match is the onClaim of an exact match, which records nothing beyond the
// claim itself.
func (c *indexClaimer) match(int, int) {}

// reserved reports whether live index j is reserved for a model index other
// than i: it carries that index's name, and that index has not settled.
func (c *indexClaimer) reserved(i, j int) bool {
	for k, spec := range c.specs {
		if k != i && strings.EqualFold(spec.Name, c.live[j].Name) && (c.settled == nil || !c.settled[k]) {
			return true
		}
	}
	return false
}

func (c *indexClaimer) sameName(i, j int) bool {
	return strings.EqualFold(c.live[j].Name, c.specs[i].Name)
}

// sameShape reports whether live index j has model index i's ordered columns
// and uniqueness, whatever its predicate, directions, prefix lengths and order of
// NULLs. A live
// index of another kind than CREATE INDEX builds has no shape a model index has.
func (c *indexClaimer) sameShape(i, j int) bool {
	l := c.live[j]
	return !l.Expression && !l.otherKind && l.Unique == c.specs[i].Unique && sameColumns(l.Columns, c.specs[i].Columns)
}

// exact reports whether live index j has model index i's definition, and no rule of
// its own that the model's lacks (see indexProperties).
func (c *indexClaimer) exact(i, j int) bool {
	return c.sameShape(i, j) && samePredicate(c.live[j].Where, c.specs[i].Where, c.syn) &&
		sameDirection(c.live[j].desc, c.specs[i].Desc) && samePrefix(liveIndexSpec(c.table, c.live[j]), c.specs[i]) && sameNullOrder(c.live[j].nulls, c.specs[i].Nulls) && len(c.live[j].properties.rules) == 0
}

// generatedIndexName reports whether ix carries a name LiteORM gives an unnamed
// single-column index: ux_<table>_<column> or ix_<table>_<column>, or GORM's
// idx_<table>_<column> (under GormNaming).
func generatedIndexName(table string, ix Index) bool {
	if len(ix.Columns) != 1 {
		return false
	}
	col := ix.Columns[0]
	return ix.full != "" || strings.EqualFold(ix.Name, scan.NativeNaming.IndexName(table, "", col, ix.Unique)) ||
		strings.EqualFold(ix.Name, scan.FitGormName(scan.GormIndexName(table, col), 0))
}

// unmatchedIndexes returns the unclaimed live indexes Diff reports for review:
// all but expression indexes and non-unique indexes whose first key column is a
// foreign-key column, which a foreign key may need (MySQL creates one for every
// foreign key), or which the key of s needs (see needsKeyIndex). The index a foreign key needs is of the kind CREATE INDEX builds,
// so one of another kind is reported whatever its first column. Only Diff and
// GenerateMigration need it; AutoMigrate never looks at unclaimed indexes.
func unmatchedIndexes(ctx context.Context, sess liteorm.Session, s *Schema, unclaimed []IndexInfo) ([]IndexInfo, error) {
	var out []IndexInfo
	var fkCols map[string]bool
	for _, l := range unclaimed {
		if l.Expression {
			continue
		}
		if !l.Unique && !l.otherKind {
			if fkCols == nil {
				var err error
				if fkCols, err = foreignKeyColumns(ctx, sess, s.Table); err != nil {
					return nil, err
				}
			}
			if fkCols[strings.ToLower(l.Columns[0])] {
				continue
			}
			if f := indexedCounter(sess.Dialect(), s); f != nil && len(l.Columns) == 1 && strings.EqualFold(l.Columns[0], f.Column) {
				continue
			}
		}
		out = append(out, l)
	}
	return out, nil
}

// liveIndexSpec renders a live index for DROP / re-CREATE statements.
func liveIndexSpec(table string, l IndexInfo) indexSpec {
	return indexSpec{
		Name: l.Name, Table: table, Columns: l.Columns, Unique: l.Unique, Where: l.Where,
		Constraint: l.Constraint, Opaque: l.Expression, OtherKind: l.otherKind, Nulls: l.nulls, Desc: l.desc, Prefix: l.prefix,
		indexProperties: l.properties,
	}
}

// foreignKeyColumns returns the lowercased referencing columns of table's
// foreign keys, read through the dialect's ForeignKeyColumnsQuery, which
// resolves the table as its IndexDefinitionsQuery does.
func foreignKeyColumns(ctx context.Context, sess liteorm.Session, table string) (map[string]bool, error) {
	out := map[string]bool{}
	di, ok := sess.Dialect().(dialect.IndexDefinitionIntrospector)
	if !ok {
		return out, nil
	}
	rows, err := sess.Query(ctx, di.ForeignKeyColumnsQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			return nil, err
		}
		out[strings.ToLower(col)] = true
	}
	return out, rows.Err()
}

// indexedCounter returns the auto-increment field of s for which its table needs an index of
// its own, or nil: d wants such a column first in some index, and it isn't in the key.
func indexedCounter(d dialect.Dialect, s *Schema) *Field {
	leads, ok := d.(interface{ AutoIncrementLeadsIndex() bool })
	if !ok || !leads.AutoIncrementLeadsIndex() {
		return nil
	}
	for _, f := range s.counters {
		if !f.NoMigrate && (len(s.PKs) == 0 || f != s.PKs[0]) {
			return f
		}
	}
	return nil
}

func createTableSQL(s *Schema, d dialect.Dialect, fks []foreignKey) string {
	// A single PK renders inline ("id INTEGER PRIMARY KEY"); a composite PK renders
	// as a table-level constraint, so the per-column defs omit PRIMARY KEY.
	inlinePK := len(s.PKs) == 1
	var b strings.Builder
	b.WriteString("CREATE TABLE ")
	b.Write(d.QuoteIdent(nil, s.Table))
	b.WriteString(" (\n")
	first := true
	for _, f := range s.Fields {
		if f.NoMigrate {
			continue
		}
		if !first {
			b.WriteString(",\n")
		}
		first = false
		b.WriteString("  ")
		b.WriteString(columnDef(f, d, inlinePK))
	}
	if len(s.PKs) > 1 {
		b.WriteString(",\n  PRIMARY KEY (")
		for i, pk := range s.PKs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.Write(d.QuoteIdent(nil, pk.Column))
		}
		b.WriteByte(')')
	}
	if f := indexedCounter(d, s); f != nil {
		b.WriteString(",\n  INDEX (") // named by the server, so that it takes no model index's name
		b.Write(d.QuoteIdent(nil, f.Column))
		b.WriteByte(')')
	}
	for _, fk := range fks {
		b.WriteString(",\n  ")
		b.WriteString(fk.sql(d))
	}
	b.WriteString("\n)")
	return b.String()
}

// columnDef renders one column definition, ordering the autoincrement keyword
// per dialect: after PRIMARY KEY with dialect.SchemaRules.AutoIncrementAfterPrimaryKey
// ("INTEGER PRIMARY KEY AUTOINCREMENT"), else before it ("BIGINT IDENTITY(1,1)
// PRIMARY KEY"). Postgres encodes it in the type (BIGSERIAL) so AutoIncrement is
// empty.
func columnDef(f *Field, d dialect.Dialect, inlinePK bool) string {
	var b strings.Builder
	b.Write(d.QuoteIdent(nil, f.Column))
	b.WriteByte(' ')
	typ := columnType(f, d)
	if !f.NotNull && !f.PrimaryKey {
		typ = sqlgen.NullableType(d, typ)
	}
	b.WriteString(typ)
	auto := ""
	if f.AutoIncrement {
		auto = d.AutoIncrement(&f.dialField)
	}
	pk := f.PrimaryKey && inlinePK // composite-PK columns render their key as a table-level constraint
	if sqlgen.SchemaRules(d).AutoIncrementAfterPrimaryKey {
		if pk {
			b.WriteString(" PRIMARY KEY")
		}
		if auto != "" && pk { // it generates nothing but the key
			b.WriteByte(' ')
			b.WriteString(auto)
		}
	} else {
		if auto != "" {
			b.WriteByte(' ')
			b.WriteString(auto)
		}
		if pk {
			b.WriteString(" PRIMARY KEY")
		}
	}
	// The row id takes a NULL for the next number, which NOT NULL wouldn't change.
	nullableKey := sqlgen.SchemaRules(d).NullablePrimaryKey && !strings.EqualFold(typ, "INTEGER")
	if f.NotNull && (!pk || nullableKey) {
		b.WriteString(" NOT NULL")
	}
	if f.migratesDefault() {
		b.WriteString(" DEFAULT ")
		b.WriteString(defaultLiteral(f, d))
	}
	if f.Check != "" {
		b.WriteString(" CHECK (")
		b.WriteString(f.Check)
		b.WriteByte(')')
	}
	return b.String()
}

// migratesDefault reports whether the DDL of f's column has a DEFAULT. With default:(-)
// the database gives the column its value in a way the tag doesn't say.
func (f *Field) migratesDefault() bool {
	return f.HasDefault && strings.TrimSpace(f.Default) != "(-)"
}

// bareDate matches a date, or a date and a time, without quotes.
var bareDate = regexp.MustCompile(`^\d{4}-\d\d-\d\d([ T]\d\d:\d\d(:\d\d(\.\d+)?)?(Z|[+-]\d\d:?\d\d)?)?$`)

// defaultLiteral renders a column's DEFAULT value for DDL. A string/text column
// gets its default quoted as d's string literal, which stores exactly the tag's
// value — matching how gorm treats a bare `default:` on a string field (e.g. gorm
// `default:user` or `default:#fff`), so models ported from gorm migrate without
// rewriting their tags. The value is left verbatim when it is already a quoted
// literal, a parenthesized expression (the escape hatch for a SQL expression
// default) or NULL, and for non-string columns (numbers, booleans, CURRENT_TIMESTAMP, …).
// The literal of a text column without a limit is in parentheses where that is a type of
// its own, since a server may give such a column no other default than an expression.
// A bare date, or date and time, is quoted for a time column: as SQL it is a subtraction.
// A spelling of true or false that would fail, or store something else, is written as one
// the server takes.
func defaultLiteral(f *Field, d dialect.Dialect) string {
	v := f.Default
	if t := strings.TrimSpace(v); goclass.Of(f.dialField.GoType) == goclass.Time && bareDate.MatchString(t) {
		return "'" + t + "'"
	}
	if bd, ok := d.(boolDefaulter); ok && goclass.Of(f.dialField.GoType) == goclass.Bool {
		return bd.BoolDefaultSQL(columnType(f, d), v)
	}
	if f.dialField.GoType != "string" || v != "" && v[0] == '(' || strings.EqualFold(strings.TrimSpace(v), "null") {
		return v
	}
	if v == "" || v[0] != '\'' {
		v = sqlgen.StringLiteral(d, v)
	}
	if declaredType(f, d) == "" && f.dialField.Size < 0 {
		sized := f.dialField
		if sized.Size = 1; d.ColumnType(&sized) != d.ColumnType(&f.dialField) {
			return "(" + v + ")"
		}
	}
	return v
}

// boolDefaulter is implemented by a dialect that doesn't take every spelling of true and
// false as the default of a column, or stores something else.
type boolDefaulter interface {
	// BoolDefaultSQL returns the default v of a boolean field, whose column is a columnType,
	// in a form that stores the truth value v spells, or v as it is when it spells none.
	BoolDefaultSQL(columnType, v string) string
}

// declaredType returns the column type f declares on d, by its tag, else by its Go type
// (dialect.ColumnTyper); "" when neither names one.
func declaredType(f *Field, d dialect.Dialect) string {
	if f.typeNamed {
		return scan.NamedColumnType(d, f.goType)
	}
	if f.precise != nil {
		return scan.ChosenColumnType(d, f.precise)
	}
	return f.sqlType
}

// unheardGormType returns the gorm method by which f's Go type names a column type that f's
// column may not have on d, or "" when it has none or something else decides the type.
func unheardGormType(f *Field, d dialect.Dialect) string {
	if f.NoMigrate || f.Codec != "" || declaredType(f, d) != "" {
		return ""
	}
	return scan.UnheardGormType(f.goType)
}

// columnType returns f's column type on d: the declared one, else the one d has of
// its own for the field's Go type (dialect.NativeTypeMapper), else the one of its
// storage class.
func columnType(f *Field, d dialect.Dialect) string {
	if t := declaredType(f, d); t != "" {
		return t
	}
	if f.Codec == "" {
		if t, ok := scan.NativeColumnType(d, f.goType); ok {
			return t
		}
	}
	return d.ColumnType(&f.dialField)
}

// indexSQL renders the CREATE statement of every model index (the
// table-creation path runs them all).
func indexSQL(s *Schema, d dialect.Dialect) ([]string, error) {
	specs, err := modelIndexSpecs(s, d)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(specs))
	for i, spec := range specs {
		stmt, err := createIndexSQL(d, spec)
		if err != nil {
			return nil, err
		}
		out[i] = stmt
	}
	return out, nil
}

// createJoinTableSQL renders the join table of the many-to-many relation rel, whose rows
// refer to the keys owner and target, with the constraints fks.
func createJoinTableSQL(rel *Relation, owner, target *Field, fks []foreignKey, d dialect.Dialect) string {
	var b strings.Builder
	b.WriteString("CREATE TABLE ")
	b.Write(d.QuoteIdent(nil, rel.JoinTable))
	b.WriteString(" (\n  ")
	b.Write(d.QuoteIdent(nil, rel.OwnerFK))
	b.WriteByte(' ')
	b.WriteString(fkColumnType(owner, d))
	b.WriteString(" NOT NULL,\n  ")
	b.Write(d.QuoteIdent(nil, rel.TargetFK))
	b.WriteByte(' ')
	b.WriteString(fkColumnType(target, d))
	b.WriteString(" NOT NULL,\n  PRIMARY KEY (")
	b.Write(d.QuoteIdent(nil, rel.OwnerFK))
	b.WriteString(", ")
	b.Write(d.QuoteIdent(nil, rel.TargetFK))
	b.WriteByte(')')
	for _, fk := range fks {
		b.WriteString(",\n  ")
		b.WriteString(fk.sql(d))
	}
	b.WriteString("\n)")
	return b.String()
}

// fkColumnType returns the column type of a column referencing the key pk: the
// key's own column type, including an explicit type: (a string key tagged
// type:uuid gives a uuid column) and size:. An auto-increment key's type names
// its generator (BIGSERIAL, or an explicit type:bigserial), so its referencing
// column takes the plain type of its Go type (int64 -> BIGINT).
func fkColumnType(pk *Field, d dialect.Dialect) string {
	if pk.AutoIncrement {
		f := pk.dialField
		f.AutoIncrement = false
		return d.ColumnType(&f)
	}
	return columnType(pk, d)
}

// namingVariant reports the live column that holds field f under the other
// naming strategy, when f's own column is missing from the table (have, keyed by
// lower-cased name). The variants come from the Go field name — native "tlsmode"
// and GORM "tls_mode" for TLSMode — keeping any embedded-struct column prefix; a
// column named explicitly in a tag, neither variant, has none. A live column
// another field of the model maps to (claimed, lower-cased) is that field's, not
// a variant of f. A nomigrate field has none: its column is never added.
func namingVariant(f *Field, have, claimed map[string]bool) (string, bool) {
	col := strings.ToLower(f.Column)
	if f.NoMigrate || have[col] {
		return "", false
	}
	native := scan.NativeNaming.Column(f.GoName)
	gorm := scan.GormNaming.Column(f.GoName)
	if native == gorm {
		return "", false
	}
	for _, pair := range [2][2]string{{native, gorm}, {gorm, native}} {
		if prefix, ok := strings.CutSuffix(col, pair[0]); ok && have[prefix+pair[1]] && !claimed[prefix+pair[1]] {
			return prefix + pair[1], true
		}
	}
	return "", false
}

// modelColumns is the set of s's column names, lower-cased.
func modelColumns(s *Schema) map[string]bool {
	m := make(map[string]bool, len(s.Fields))
	for _, f := range s.Fields {
		m[strings.ToLower(f.Column)] = true
	}
	return m
}

func namingCollisionError(table string, f *Field, live string) error {
	return fmt.Errorf("orm: table %s: field %s resolves to column %q, but the table has %q, the same field under the other naming strategy; "+
		"refusing to add a duplicate column (name the column explicitly, e.g. orm:%q, or use the naming strategy the table was created with)",
		table, f.GoName, f.Column, live, live)
}
