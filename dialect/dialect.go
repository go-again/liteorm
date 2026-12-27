// Package dialect defines the SQL-dialect contract liteorm's core depends on.
// It is driver-free: each backend implements [Dialect]; the internal query
// builder consumes it. Kept deliberately lean (the hot SQL-generation methods
// only). Every difference between dialects is expressed through the dialect
// itself, never by testing its [Dialect.Name]: a yes/no difference in SQL shape
// is a [Feature] flag, and a difference that produces SQL text or a value is a
// method of an optional capability interface ([Introspector], [TableRenamer],
// [Savepointer], [ColumnTypeAlterer], [ColumnTypeCanonicalizer], …) that callers
// type-assert, falling back to the standard form when a dialect lacks it.
//
// Application code reads a session's dialect (liteorm.Session.Dialect) to ask
// what it supports: d.Features().Has(FeatReturning), or a type assertion to a
// capability interface. [Dialect.Name] is a label for messages only.
//
// # For backend authors
//
// A backend implements [Dialect] and the capability interfaces its database
// has, and advertises its [Feature] flags; the core module's SQL generator and
// both front-ends consume them. A new flag is appended to the end of the
// Feature constants so the existing bit positions stay stable.
package dialect

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"liteorm.org/internal/goclass"
)

// Feature is a bitset of optional SQL capabilities a [Dialect] advertises:
// a dialect opts into what it supports instead of growing the interface. How it writes
// schema statements is in its [SchemaRules].
type Feature uint64

const (
	// FeatReturning: RETURNING clause at statement end (Postgres, SQLite).
	FeatReturning Feature = 1 << iota
	// FeatOutput: T-SQL OUTPUT clause instead of RETURNING (SQL Server). Unlike
	// RETURNING (which trails the statement), OUTPUT is positional — after the
	// column list on INSERT, after SET on UPDATE, after the table on DELETE.
	FeatOutput
	// FeatInsertOnConflict: ON CONFLICT (...) DO UPDATE upsert (Postgres, SQLite).
	FeatInsertOnConflict
	// FeatOnDuplicateKey: ON DUPLICATE KEY UPDATE upsert (MySQL).
	FeatOnDuplicateKey
	// FeatMerge: MERGE-based upsert (SQL Server).
	FeatMerge
	// FeatOffsetFetch: OFFSET .. FETCH pagination instead of LIMIT/OFFSET (SQL Server).
	FeatOffsetFetch
	// FeatCTE: WITH common table expressions (incl. recursive). All four dialects
	// support them; FeatRecursiveKeyword says how a recursive one is spelled.
	FeatCTE
	// FeatJSON: native JSON/JSONB column type.
	FeatJSON
	// FeatArray: native array column type (Postgres).
	FeatArray
	// FeatIdentity: IDENTITY/SERIAL/AUTO_INCREMENT autoincrement of any column of a table,
	// so also of a part of a composite primary key, or of one outside the key.
	FeatIdentity
	// FeatLastInsertID: driver returns a usable LastInsertId (SQLite, MySQL).
	FeatLastInsertID
	// FeatJSONB: Postgres binary-JSON containment operators (@>, <@) — narrower
	// than FeatJSON, which only means a native JSON type exists (SQLite/MySQL
	// have JSON but not these operators).
	FeatJSONB
	// FeatRowLocking: a SELECT can lock the rows it reads, for update or shared,
	// fail at once on a locked one, and skip the locked ones (Postgres, MySQL, SQL
	// Server; not SQLite, which has no row locks). FeatRowLockHint and
	// FeatLockInShareMode say how the lock is spelled.
	FeatRowLocking
	// FeatDistinctOn: SELECT DISTINCT ON (cols) (Postgres only).
	FeatDistinctOn
	// FeatIntersectExcept: INTERSECT / EXCEPT compound set operators (SQLite,
	// Postgres, SQL Server; MySQL only since 8.0.31, so it is left off there).
	FeatIntersectExcept
	// FeatLateral: LATERAL joins — a joined subquery may reference columns from
	// earlier FROM items (Postgres; MySQL 8.0.14+ uses the same keyword but is left
	// off conservatively).
	FeatLateral
	// FeatUpdateFrom: correlated UPDATE … FROM <source> WHERE … (Postgres, SQLite
	// 3.33+, and T-SQL's UPDATE … FROM on SQL Server). MySQL uses UPDATE … JOIN instead,
	// so it is left off.
	FeatUpdateFrom
	// FeatMatch: the MATCH operator for SQLite virtual-table predicates (FTS5,
	// spellfix1, sqlite-vec). SQLite only — Postgres/MySQL full-text use different
	// operators and are not covered by this bit.
	FeatMatch
	// FeatTransactionalDDL: schema changes (CREATE/ALTER/DROP) take part in the
	// surrounding transaction and roll back with it (SQLite, Postgres, SQL Server).
	// MySQL commits implicitly on DDL, so it is left off. The migration runner
	// wraps each step in a transaction only when this bit is set.
	FeatTransactionalDDL
	// FeatFunctionalIndex: an index key part may be an expression (SQLite,
	// Postgres, MySQL 8.0.13+). MariaDB and older MySQL lack it; SQL Server
	// indexes computed columns instead. On a dialect without FeatPartialIndex,
	// AutoMigrate uses it to build a soft-delete unique index as a functional
	// one.
	FeatFunctionalIndex
	// FeatPartialIndex: CREATE INDEX … WHERE <predicate> (SQLite, Postgres, SQL
	// Server; not MySQL or MariaDB). AutoMigrate builds a soft-delete unique
	// index, and any index with a where: predicate, as a partial index only on a
	// dialect with this flag.
	FeatPartialIndex
	// FeatRecursiveKeyword: a recursive common table expression is introduced by
	// WITH RECURSIVE (SQLite, Postgres, MySQL). T-SQL has no such keyword — a CTE
	// that refers to itself is recursive — so SQL Server leaves this off and the
	// keyword is omitted there.
	FeatRecursiveKeyword
	// FeatJSONPath: JSON path extraction with the -> / ->> operators taking a
	// bound object key (SQLite, Postgres). MySQL's ->> takes a '$.path' literal
	// rather than a key, and SQL Server has no such operator, so both leave it
	// off and a JSON key comparison is rejected there at build time.
	FeatJSONPath
	// FeatSnapshotIsolation: the database has a SNAPSHOT isolation level apart
	// from the four standard ones, so a transaction can begin at
	// liteorm.IsoSnapshot (SQL Server, once ALLOW_SNAPSHOT_ISOLATION is on for
	// the database). Without it, IsoSnapshot is an error from BeginTx.
	FeatSnapshotIsolation
	// FeatFullJoin: FULL [OUTER] JOIN, which keeps the unmatched rows of both
	// sides (SQLite, Postgres, SQL Server; not MySQL).
	FeatFullJoin
	// FeatInsertDefaultValues: INSERT INTO t DEFAULT VALUES, the standard form
	// of an insert that writes no column and leaves every one to its default
	// (SQLite, Postgres, SQL Server). Without it such an insert renders as
	// INSERT INTO t () VALUES () (MySQL).
	FeatInsertDefaultValues
	// FeatOffsetRequiresLimit: an OFFSET must follow a LIMIT (SQLite, MySQL).
	// An offset with no limit then renders the largest LIMIT the dialect
	// accepts, which stands for "no limit".
	FeatOffsetRequiresLimit
	// FeatHashComment: '#' starts a comment that runs to the end of its line
	// (MySQL). Elsewhere '#' is an operator (Postgres) or not SQL at all. With this
	// flag '--' starts a comment only before whitespace: x--1 is x - -1.
	FeatHashComment
	// FeatExecutableComment: a /*! … */ comment holds SQL the server runs,
	// optionally only from a server version on (/*!40101 SET … */), so it is
	// part of the statement, not a comment to drop (MySQL).
	FeatExecutableComment
	// FeatNestedComment: block comments nest, so /* a /* b */ c */ is one
	// comment (Postgres, SQL Server). Without it the first */ ends the comment.
	FeatNestedComment
	// FeatBracketQuote: [name] quotes an identifier (SQLite, SQL Server).
	// Without it '[' is an ordinary character, as in a Postgres array subscript.
	FeatBracketQuote
	// FeatBatchSeparator: in a SQL script, a line holding only GO (in any case)
	// ends a batch, which is sent to the server as a whole (SQL Server, as its
	// command-line tools read scripts).
	FeatBatchSeparator
	// FeatRegexp: the GLOB operator and the REGEXP operator, evaluated by a
	// regular-expression function registered on the connection (SQLite with
	// gosqlite's RE2 REGEXP).
	FeatRegexp
	// FeatAggregateInColumnType: AVG and SUM over an integer column compute in
	// an integer type of the column's width, so AVG drops the fraction and SUM
	// over a 32-bit column overflows past 32 bits (SQL Server). The query
	// builder then casts the argument to the dialect's float and 64-bit integer
	// types. Without it AVG over integers has a fraction and SUM widens.
	FeatAggregateInColumnType
	// FeatJSONKeyIsPath: the right operand of -> and ->> is a JSON path when it
	// is text starting with '$' or in brackets, and an object key otherwise
	// (SQLite). An object key is then bound as the path that quotes it, $."key",
	// so every key is read literally. Without it a text operand is always a key
	// (Postgres).
	FeatJSONKeyIsPath
	// FeatNullsOrder: NULLS FIRST and NULLS LAST after an ORDER BY term (SQLite,
	// Postgres). Without it a placement other than the dialect's own renders as
	// a sort key on whether the column is NULL.
	FeatNullsOrder
	// FeatNullsSortHigh: ORDER BY treats NULL as greater than every value, last
	// ascending and first descending (Postgres). Without it NULL is smaller than
	// every value, first ascending and last descending.
	FeatNullsSortHigh
	// FeatUniqueNullsNotDistinct: a unique index counts two NULLs as equal, so it
	// admits a single NULL key (SQL Server). AutoMigrate then builds a unique
	// index over a nullable column as a partial one, WHERE column IS NOT NULL, so
	// that it admits any number of NULLs, as a unique index does on the other
	// dialects.
	FeatUniqueNullsNotDistinct
	// FeatCompoundRowLock: each arm of a UNION, INTERSECT or EXCEPT may take a
	// row lock of its own, in parentheses, (SELECT … FOR UPDATE) UNION (SELECT …
	// FOR UPDATE) (MySQL). A lock on a compound query is then rendered on every
	// arm, because one written after the last arm locks that arm's rows only. With
	// FeatRowLockHint each arm takes the hint, with no parentheses (SQL Server).
	// Postgres allows no row lock in a compound, so there it is a build error.
	FeatCompoundRowLock
	// FeatCountBig: COUNT returns a 32-bit integer, and fails past it, while
	// COUNT_BIG counts in 64 bits (SQL Server). The query builder then renders
	// COUNT_BIG. Without it COUNT is 64-bit.
	FeatCountBig
	// FeatIntegerAvgIsDecimal: AVG over an integer column is a decimal rounded to
	// a few fractional digits, so the average of 1, 0 and 0 is 0.3333 (MySQL,
	// whose div_precision_increment sets how many). The query builder then
	// averages the column as a double. Unlike [FeatAggregateInColumnType] it says
	// nothing about SUM, which widens.
	FeatIntegerAvgIsDecimal
	// FeatLockInShareMode: a shared row lock is spelled LOCK IN SHARE MODE, with
	// the same wait policies after it (MariaDB). Without it a
	// dialect with FeatRowLocking spells one FOR SHARE.
	FeatLockInShareMode
	// FeatMariaDBExecutableComment: a /*M! … */ comment holds SQL the server
	// runs, optionally only from a server version on (/*M!100100 SET … */), as a
	// /*! … */ comment does under [FeatExecutableComment] (MariaDB). Without it
	// /*M! … */ is a plain comment, as on MySQL.
	FeatMariaDBExecutableComment
	// FeatRowLockHint: a row lock is a hint on the table, FROM t WITH (UPDLOCK,
	// ROWLOCK), instead of a clause at the end of the SELECT (SQL Server). It
	// covers that table alone, so a lock on a select with a join, or from a
	// subquery, is a build error. An update lock and a shared one do not exclude
	// each other; each still keeps other transactions from changing the row.
	FeatRowLockHint
	// FeatReturningOld: an UPDATE can return each row as it was before the
	// statement beside the row after it: OUTPUT DELETED with FeatOutput (SQL
	// Server), else RETURNING WITH (OLD AS …, NEW AS …) (Postgres since 18).
	FeatReturningOld
	// FeatBackslashEscapes: a backslash in a string literal, '…' or "…",
	// escapes the character after it, so 'it\'s ?' is one literal holding a
	// '?' (MySQL and MariaDB, unless the session's sql_mode has
	// NO_BACKSLASH_ESCAPES, which mysql.Open detects). The SQL text LiteORM
	// scans for ? markers and for the statements of a migration is read that
	// way. Without it a backslash is an ordinary character of a plain literal,
	// in which only a doubled quote stands for a quote; an E'…' string is
	// [SchemaRules.EscapeString].
	FeatBackslashEscapes
	// FeatIdentityInsert: a statement that gives an auto-increment column a value of
	// its own runs between SET IDENTITY_INSERT table ON and OFF (SQL Server).
	// Elsewhere such a column takes a value like any other. Nor can an update change it.
	FeatIdentityInsert
	// FeatSequentialSet: the assignments of a statement run one after another, so
	// that an expression reads the new value of a column assigned before it (MySQL
	// and MariaDB). Elsewhere every expression reads the row as it was before the
	// statement. With this flag an assignment that is given a column to read is
	// written before the assignment of that column.
	FeatSequentialSet
	// FeatSelectItemShadowsColumn: next to a derived table or view that reads the table it is
	// joined with, an ORDER BY, GROUP BY or OVER with a column of that table goes by an item
	// of the select list with the same name instead, a bug of MySQL that MariaDB doesn't
	// have. The query builder then gives the item an alias.
	FeatSelectItemShadowsColumn
	// FeatNoKeyUpdate: a row lock for update can let other transactions refer to the row by a
	// foreign key, FOR NO KEY UPDATE, and a shared one can keep out only those that delete the
	// row or change its key, FOR KEY SHARE (Postgres). Without it they are the locks for update
	// and share.
	FeatNoKeyUpdate
	// FeatIntersectBindsTighter: INTERSECT applies before a UNION or EXCEPT that stands before
	// it, as standard SQL has it (Postgres, SQL Server). A dialect with it takes a compound in
	// parentheses as an arm, which is how the query builder has every operator apply to the
	// result of those before. Without it they do so on their own (SQLite).
	FeatIntersectBindsTighter
)

// Has reports whether f includes all of the given feature bits.
func (f Feature) Has(bits Feature) bool { return f&bits == bits }

// Field describes a planned column for type mapping and DDL generation. Name
// identifies the column; the remaining fields drive ColumnType/AutoIncrement.
type Field struct {
	Name          string // column name
	GoType        string // canonical Go type, e.g. "int64", "string", "time.Time"
	Nullable      bool   // the column may hold NULL
	PrimaryKey    bool   // the column is the primary key, or part of a composite one
	AutoIncrement bool   // the database assigns the column's value on insert
	Size          int    // length of a text or binary column; 0 is the dialect's default, negative is no limit
	NoZone        bool   // a time column holds the wall clock of some zone, so its type must have none
}

// ColumnTyper is implemented by a Go type that names the column type its values are
// stored in, such as a type kept as JSON on a server that has the type. The method is
// called on the zero value and must always return the same. It counts for a field of the
// type, a pointer to it or a sql.Null of it. A `type:` option and a codec on the field
// come first.
//
//	func (Tags) ColumnTypes() dialect.ColumnTypes {
//		return dialect.ColumnTypes{Postgres: "JSONB", MySQL: "JSON"}
//	}
type ColumnTyper interface {
	ColumnTypes() ColumnTypes
}

// ColumnTypes is a SQL column type for each database, written as in a `type:` option. An
// empty one leaves the choice to LiteORM, and so does a dialect that isn't one of LiteORM's
// own.
type ColumnTypes struct {
	SQLite    string
	Postgres  string
	MySQL     string // MySQL and MariaDB
	SQLServer string
}

// Introspector is implemented by dialects that can describe an existing table's
// columns. ColumnsQuery returns SQL yielding rows of (name, type), in table order,
// for the table an unqualified reference to that name resolves to; a table of the
// same name in another schema is not read. It powers auto-migrate's additive
// column sync and the diff→migration generator.
type Introspector interface {
	// ColumnsQuery returns the SQL listing table's columns as (name, type) rows.
	ColumnsQuery(table string) string
}

// IndexIntrospector is an optional capability (checked separately from
// Introspector) for listing an existing table's index names. IndexesQuery returns
// SQL yielding one row per index with a single `name` column, for the same table
// ColumnsQuery reads. Auto-migrate's additive index sync uses it to match indexes
// by name when the dialect lacks [IndexDefinitionIntrospector]: a model index
// whose name is missing is created; dropping one is left to a reviewable
// migration.
type IndexIntrospector interface {
	// IndexesQuery returns the SQL listing table's index names.
	IndexesQuery(table string) string
}

// TableLister is an optional capability for enumerating the base tables of the
// connected database: those of the default schema, or of every schema for a dialect that is
// a [SchemaTableLister] too. TablesQuery returns SQL yielding one row per table with a
// single `name` column. It powers schema browsers and admin
// tooling such as liteorm.org/studio.
type TableLister interface {
	// TablesQuery returns the SQL listing the base table names.
	TablesQuery() string
}

// ColumnIntrospector is an optional capability returning richer per-column
// metadata than [Introspector]. ColumnsFullQuery returns SQL yielding, per
// column, the FIXED five-column shape:
//
//	name    TEXT     -- column name
//	type    TEXT     -- declared/affinity type
//	notnull INTEGER  -- 1 if NOT NULL, else 0
//	dflt    TEXT     -- default expression, or NULL
//	pk      INTEGER  -- 0 if not part of the primary key, else its 1-based position
//
// so a single driver-neutral scan reads it on every dialect that implements it.
type ColumnIntrospector interface {
	// ColumnsFullQuery returns the SQL describing table's columns in the five-column
	// shape.
	ColumnsFullQuery(table string) string
}

// AllColumnsIntrospector returns rich column metadata for EVERY base table of the
// connected schema in a single query — so a schema browser scales to hundreds of
// tables without one round-trip per table. AllColumnsFullQuery returns SQL
// yielding the [ColumnIntrospector] five-column shape prefixed with the table
// name, the FIXED six-column shape:
//
//	tbl     TEXT     -- table name
//	name    TEXT     -- column name
//	type    TEXT     -- declared/affinity type
//	notnull INTEGER  -- 1 if NOT NULL, else 0
//	dflt    TEXT     -- default expression, or NULL
//	pk      INTEGER  -- 0 if not part of the primary key, else its 1-based position
type AllColumnsIntrospector interface {
	// AllColumnsFullQuery returns the SQL describing every table's columns in the
	// six-column shape.
	AllColumnsFullQuery() string
}

// ColumnDefaultReader is an optional capability of a dialect whose catalog can't
// report every column default in full, such as a binary string with bytes that
// are not text, which the dialect can read from the table instead.
// CatalogDefaultLossy reports whether dflt, the default of a column of type typ as
// [ColumnIntrospector] and [AllColumnsIntrospector] report them, may not be all
// of it. ColumnDefaultsQuery returns SQL yielding a single row, whether or not
// table holds any, with one column per entry of columns: the default of that
// column of table, in the form the catalog reports a default it has in full.
type ColumnDefaultReader interface {
	// CatalogDefaultLossy reports whether the catalog's dflt for a column of type
	// typ is to be read from the table.
	CatalogDefaultLossy(typ, dflt string) bool
	// ColumnDefaultsQuery returns the SQL reading the defaults of columns of table.
	ColumnDefaultsQuery(table string, columns []string) string
}

// ForeignKeyIntrospector returns the foreign keys of EVERY base table of the
// connected schema in a single query (so model-less schema browsers get
// foreign-key navigation without per-table queries). ForeignKeysQuery returns SQL
// yielding one row per foreign-key column, in this FIXED shape:
//
//	tbl        TEXT  -- the referencing table
//	from_col   TEXT  -- the referencing column in tbl
//	ref_table  TEXT  -- the referenced table
//	ref_col    TEXT  -- the referenced column
//	on_delete  TEXT  -- the action on a delete: NO ACTION, RESTRICT, CASCADE, SET NULL or SET DEFAULT
//	on_update  TEXT  -- the action on a change of the referenced key
//	name       TEXT  -- the constraint's name, the same in each row of a constraint of several columns
//
// The rows of one constraint are in the order of its columns. A query may leave out the
// last column, or the last three; the name, or the actions too, are then unknown.
type ForeignKeyIntrospector interface {
	// ForeignKeysQuery returns the SQL listing every foreign-key column in that
	// shape.
	ForeignKeysQuery() string
}

// QueryPlanExplainer is an optional capability that turns a statement into its
// query-plan form: executing the wrapped SQL yields the plan instead of the
// statement's own results. It powers [liteorm.ExplainPlan], the query builder's
// ExplainPlan, and admin tooling such as liteorm.org/studio. QueryPlanSQL returns
// SQL yielding the SQLite EXPLAIN QUERY PLAN shape — id, parent, notused, detail —
// so a single driver-neutral scan reads it (and it works unchanged over a remote
// backend, being ordinary SQL).
type QueryPlanExplainer interface {
	// QueryPlanSQL returns the SQL that yields the plan of stmt instead of running it.
	QueryPlanSQL(stmt string) string
}

// IndexDefinitionIntrospector is an optional capability (checked separately from
// [IndexIntrospector], which lists names only) describing each index of an
// existing table by definition, so auto-migrate can recognize an equivalent
// index under any name. IndexDefinitionsQuery returns SQL yielding one row per
// index key part, or per column of an index without key columns, ordered by index
// name then key position, the FIXED fourteen-column shape:
//
//	name  TEXT     -- index name
//	seq   INTEGER  -- position of the key part within the index; NULL in every row
//	                  of an index of another kind than CREATE INDEX builds, such
//	                  as a hash, GIN, FULLTEXT, columnstore or XML index
//	col   TEXT     -- key column, or NULL for an expression key part
//	expr  TEXT     -- the expression of an expression key part, else NULL
//	uniq  INTEGER  -- 1 if the index is unique, else 0
//	cons  INTEGER  -- 1 if the index backs a UNIQUE table constraint, else 0
//	pred  TEXT     -- the partial-index predicate, or NULL for a full index
//	nulls INTEGER  -- 1 if the key part keeps NULL below every value (NULLS FIRST
//	                  ascending, NULLS LAST descending), 0 if above; NULL if the
//	                  index keeps no order, or the dialect lets none be chosen
//	descending INTEGER -- 1 if the key part is kept in descending order, else 0
//	opts  TEXT     -- the SQL between the column of the key part and its order: a
//	                  collation, an operator class or, on a dialect with
//	                  [SchemaRules.IndexPrefixLength], a prefix length as "(N)"; or NULL
//	kind  TEXT     -- the SQL after CREATE [UNIQUE], or after UNIQUE in a table
//	                  constraint, such as CLUSTERED; or NULL
//	tail  TEXT     -- the SQL between the key and the predicate, such as an
//	                  INCLUDE clause; or NULL
//	lost  TEXT     -- what sets the index apart that no other column tells, named
//	                  for a message, such as "hash access method"; or NULL
//	rules TEXT     -- what makes a unique index refuse other rows than a plain
//	                  unique index on the same key does, named for a message, such
//	                  as "NULLS NOT DISTINCT"; or NULL
//
// An index of another kind than CREATE INDEX builds never equals a model index,
// which is always of that kind. The last five
// describe what a model index never has, except for a prefix length. opts, kind and tail are for restoring
// the index after another replaced it. kind, tail and lost are the same
// in every row of an index; those of rules add up. An index with a lost
// property can't be restored, so auto-migrate refuses to replace it. One with a
// value in rules never equals a model's unique index and is not replaced by it.
//
// Indexes backing the primary key are excluded; indexes backing UNIQUE
// constraints are included.
//
// ForeignKeyColumnsQuery returns SQL yielding one row per referencing column of
// the table's foreign keys, a single `col` TEXT column, resolving the table the
// same way as IndexDefinitionsQuery. Schema diffing uses it to leave alone a
// non-unique index a foreign key may need.
type IndexDefinitionIntrospector interface {
	// IndexDefinitionsQuery returns the SQL listing the key parts of table's indexes
	// in the fourteen-column shape.
	IndexDefinitionsQuery(table string) string
	// ForeignKeyColumnsQuery returns the SQL listing table's referencing columns.
	ForeignKeyColumnsQuery(table string) string
}

// SearchKind distinguishes the sidecar kinds a [SearchProvisioner] builds.
type SearchKind int

const (
	// SearchFullText is a full-text sidecar (e.g. SQLite FTS5).
	SearchFullText SearchKind = iota
	// SearchVector is a nearest-neighbor vector sidecar (e.g. sqlite-vec vec0).
	SearchVector
)

// SearchSync is the resolved strategy that keeps a search sidecar current with
// its base table. Its String form is the token used in a search tag's sync key.
type SearchSync uint8

const (
	// SearchSyncTriggers keeps the sidecar current with SQL triggers on the base
	// table, so every write is indexed, including writes outside the ORM.
	SearchSyncTriggers SearchSync = iota
	// SearchSyncHooks keeps the sidecar current from the ORM write path through a
	// [SearchRowSyncer]; writes that bypass the ORM are not indexed.
	SearchSyncHooks
)

// FTSDetail is a full-text index's FTS5 detail level: how much position
// information the index stores. The orm package names it orm.FTSDetail.
type FTSDetail uint8

const (
	// FTSDetailFull stores every token position (the FTS5 default).
	FTSDetailFull FTSDetail = iota
	// FTSDetailColumn stores which columns hold each token, not positions.
	FTSDetailColumn
	// FTSDetailNone stores only which rows hold each token.
	FTSDetailNone
)

// FTSContent is a full-text index's FTS5 content mode: where the indexed text
// lives. The orm package names it orm.FTSContent.
type FTSContent uint8

const (
	// FTSContentExternal reads the text from the base table by rowid; the
	// sidecar stores only the index.
	FTSContentExternal FTSContent = iota
	// FTSContentInTable stores a copy of the text in the sidecar itself.
	FTSContentInTable
	// FTSContentless stores no text at all, only the index.
	FTSContentless
)

// VectorMetric is a vector index's distance function. It is the one metric
// type: orm.Metric and the SQLite search package's Metric are aliases of it.
type VectorMetric uint8

const (
	// VectorMetricL2 is Euclidean distance (the vec0 default).
	VectorMetricL2 VectorMetric = iota
	// VectorMetricCosine is cosine distance.
	VectorMetricCosine
	// VectorMetricL1 is Manhattan distance.
	VectorMetricL1
	// VectorMetricHamming is bit-vector Hamming distance.
	VectorMetricHamming
)

// VectorEncoding is a vector index's storage encoding: the element type of the
// embedding column. The orm package names it orm.VectorEncoding.
type VectorEncoding uint8

const (
	// VectorEncodingFloat32 stores 32-bit floats.
	VectorEncodingFloat32 VectorEncoding = iota
	// VectorEncodingInt8 stores each component quantized to an 8-bit integer.
	VectorEncodingInt8
	// VectorEncodingBit stores one bit per component (its sign).
	VectorEncodingBit
)

var (
	searchKindTokens     = []string{"fulltext", "vector"}
	searchSyncTokens     = []string{"triggers", "hooks"}
	ftsDetailTokens      = []string{"full", "column", "none"}
	ftsContentTokens     = []string{"external", "intable", "contentless"}
	vectorMetricTokens   = []string{"l2", "cosine", "l1", "hamming"}
	vectorEncodingTokens = []string{"float32", "int8", "bit"}
)

// enumToken returns tokens[v], or "<typ>(v)" for a value outside the set.
func enumToken(typ string, tokens []string, v uint8) string {
	if int(v) < len(tokens) {
		return tokens[v]
	}
	return typ + "(" + strconv.Itoa(int(v)) + ")"
}

// parseEnum returns the index of tok in tokens, or an error naming the set.
func parseEnum(what string, tokens []string, tok string) (uint8, error) {
	if i := slices.Index(tokens, tok); i >= 0 {
		return uint8(i), nil
	}
	return 0, fmt.Errorf("dialect: unknown %s %q (want %s)", what, tok, strings.Join(tokens, ", "))
}

// String returns the sync token: "triggers" or "hooks".
func (s SearchSync) String() string { return enumToken("SearchSync", searchSyncTokens, uint8(s)) }

// String returns the sidecar kind's token: "fulltext" or "vector".
func (k SearchKind) String() string {
	if k >= 0 && int(k) < len(searchKindTokens) {
		return searchKindTokens[k]
	}
	return "SearchKind(" + strconv.Itoa(int(k)) + ")"
}

// String returns the FTS5 detail token: "full", "column" or "none".
func (d FTSDetail) String() string { return enumToken("FTSDetail", ftsDetailTokens, uint8(d)) }

// String returns the content-mode token: "external", "intable" or "contentless".
func (c FTSContent) String() string { return enumToken("FTSContent", ftsContentTokens, uint8(c)) }

// String returns the distance token: "l2", "cosine", "l1" or "hamming".
func (m VectorMetric) String() string {
	return enumToken("VectorMetric", vectorMetricTokens, uint8(m))
}

// String returns the encoding token: "float32", "int8" or "bit".
func (e VectorEncoding) String() string {
	return enumToken("VectorEncoding", vectorEncodingTokens, uint8(e))
}

// parseSearchSync returns the [SearchSync] whose String form is tok; any other
// token is an error.
func parseSearchSync(tok string) (SearchSync, error) {
	v, err := parseEnum("search sync", searchSyncTokens, tok)
	return SearchSync(v), err
}

// ParseFTSDetail returns the [FTSDetail] whose String form is tok; any other
// token is an error.
func ParseFTSDetail(tok string) (FTSDetail, error) {
	v, err := parseEnum("full-text detail", ftsDetailTokens, tok)
	return FTSDetail(v), err
}

// parseFTSContent returns the [FTSContent] whose String form is tok; any other
// token is an error.
func parseFTSContent(tok string) (FTSContent, error) {
	v, err := parseEnum("full-text content mode", ftsContentTokens, tok)
	return FTSContent(v), err
}

// ParseVectorMetric returns the [VectorMetric] whose String form is tok; any
// other token is an error.
func ParseVectorMetric(tok string) (VectorMetric, error) {
	v, err := parseEnum("vector metric", vectorMetricTokens, tok)
	return VectorMetric(v), err
}

// ParseVectorEncoding returns the [VectorEncoding] whose String form is tok;
// any other token is an error.
func ParseVectorEncoding(tok string) (VectorEncoding, error) {
	v, err := parseEnum("vector encoding", vectorEncodingTokens, tok)
	return VectorEncoding(v), err
}

// SearchSpec is a dialect-neutral description of one search sidecar, resolved
// from a model's declared index (columns already mapped to their SQL names). It
// is the hand-off type between the orm front-end and a [SearchProvisioner]
// backend, so the dialect package needs no dependency on orm. The zero value of
// each option is its default.
type SearchSpec struct {
	Kind     SearchKind // full-text or vector; selects which options below apply
	Name     string     // sidecar table name
	Table    string     // base table the sidecar mirrors
	Columns  []string   // indexed columns (text columns for full-text; the embedding column for vector)
	PKColumn string     // base-table primary-key column the sidecar is keyed by
	PKType   string     // canonical Go type of the PK ("int64", "string", …)
	Sync     SearchSync // resolved sync strategy

	// Full-text options.
	Tokenizer string     // FTS5 tokenizer with its arguments, e.g. "porter unicode61"; "" is the FTS5 default
	Prefix    []int      // prefix lengths, in characters, to build prefix indexes for; none when empty
	Detail    FTSDetail  // how much position information the index stores
	Content   FTSContent // where the indexed text lives

	// Vector options.
	Dim      int            // number of components in an embedding
	Metric   VectorMetric   // distance function the sidecar ranks by
	Encoding VectorEncoding // element type the sidecar stores
}

// RowidKeyed reports whether the sidecar is keyed by the table's implicit integer
// rowid — true for any integer primary key (int, int32, uint, …, not just int64),
// since SQLite aliases an integer PK to the rowid. A non-integer PK (e.g. string)
// is keyed by an explicit key column instead.
func (s SearchSpec) RowidKeyed() bool {
	return goclass.Of(s.PKType).Integer()
}

// SearchProvisioner is an optional capability: a backend that supports search
// sidecars (full-text / vector) returns the DDL to create or drop one. The
// methods only build SQL — the caller (orm's AutoMigrate) executes it — so the
// dialect stays free of any session or orm dependency. Creation DDL must be
// idempotent (IF NOT EXISTS); drop DDL must tolerate a missing sidecar.
type SearchProvisioner interface {
	// ProvisionSearchSQL returns the statements that create the sidecar.
	ProvisionSearchSQL(spec SearchSpec) ([]string, error)
	// DropSearchSQL returns the statements that drop the sidecar.
	DropSearchSQL(spec SearchSpec) ([]string, error)
}

// SearchStmt is one SQL statement plus its bind arguments, produced by a
// [SearchRowSyncer] to maintain a sidecar for a single row.
type SearchStmt struct {
	SQL  string // the statement, in the dialect's placeholder style
	Args []any  // its bind arguments
}

// SearchRowSyncer is an optional capability for keeping a hook-synced sidecar in
// step from the ORM write path — used when a sidecar is not trigger-synced (e.g.
// a vector whose embedding is sidecar-only, not a stored base column). value
// carries the indexed payload for the row: a vector embedding as []float32, or a
// pre-encoded []byte.
type SearchRowSyncer interface {
	// UpsertSearchRowSQL returns the statements that write the sidecar row for
	// key with value.
	UpsertSearchRowSQL(spec SearchSpec, key any, value any) ([]SearchStmt, error)
	// DeleteSearchRowSQL returns the statements that remove the sidecar row
	// for key.
	DeleteSearchRowSQL(spec SearchSpec, key any) ([]SearchStmt, error)
}

// Dialect is the contract each backend implements. AppendPlaceholder is an
// explicit, position-aware bind-var writer (sqlite/mysql -> "?", pg -> "$n",
// mssql -> "@pN"), so a generics-first builder emits the right placeholder
// directly with no rewrite pass.
type Dialect interface {
	// Name is a label for messages and logs: "sqlite", "postgres", "mysql"
	// (MySQL and MariaDB alike) or "mssql" for the bundled dialects. Never
	// branch on it; what a dialect supports is read from Features and from
	// the optional capability interfaces it implements.
	Name() string
	// Features reports the optional SQL capabilities the dialect has.
	Features() Feature
	// AppendPlaceholder writes the bind var for parameter #n (1-based) into b.
	AppendPlaceholder(b []byte, n int) []byte
	// QuoteIdent writes a safely-quoted identifier, escaping the quote char.
	QuoteIdent(b []byte, ident string) []byte
	// ColumnType returns the SQL column type for a planned column.
	ColumnType(f *Field) string
	// AutoIncrement returns the autoincrement/identity DDL fragment, or "".
	AutoIncrement(f *Field) string
	// DefaultSchema is the implicit schema name ("public"/"main"/"dbo"/"").
	DefaultSchema() string
}

// SchemaRules says how a dialect writes and reads schema statements, for auto-migrate,
// generated migrations and the migration runner. Every rule is off in the zero value.
type SchemaRules struct {
	// CreateTableIfNotExists: CREATE TABLE IF NOT EXISTS (SQLite, Postgres, MySQL). SQL
	// Server has no such form.
	CreateTableIfNotExists bool
	// AddColumnKeyword: ALTER TABLE … ADD COLUMN, with the COLUMN keyword (SQLite,
	// Postgres, MySQL). T-SQL's ALTER TABLE … ADD takes none, so it is omitted without
	// this rule.
	AddColumnKeyword bool
	// AutoIncrementAfterPrimaryKey: in a column definition the [Dialect.AutoIncrement]
	// fragment follows PRIMARY KEY, as in SQLite's INTEGER PRIMARY KEY AUTOINCREMENT.
	// Without it the fragment precedes PRIMARY KEY, as in BIGINT IDENTITY(1,1) PRIMARY KEY
	// (SQL Server) and BIGINT AUTO_INCREMENT PRIMARY KEY (MySQL).
	AutoIncrementAfterPrimaryKey bool
	// NullablePrimaryKey: the column of a primary key holds NULL, in any number of rows,
	// unless it is declared NOT NULL or is the row id, INTEGER PRIMARY KEY (SQLite).
	// Elsewhere a primary key is never NULL.
	NullablePrimaryKey bool
	// CaseInsensitiveTableNames: a table name refers to an existing table whatever its
	// letter case, so "Users" and "users" cannot both exist (SQLite always; SQL Server
	// under its default case-insensitive collation). Postgres quoted names, and MySQL on a
	// case-sensitive file system, are exact, so they leave it off. Auto-migrate compares
	// table names case-insensitively when this is set.
	CaseInsensitiveTableNames bool
	// DropIndexOnTable: DROP INDEX names the table the index belongs to, DROP INDEX ix ON
	// t (MySQL, SQL Server), because an index name is only unique within its table.
	// Without it an index name is unique within the schema and DROP INDEX ix is the whole
	// statement (SQLite, Postgres).
	DropIndexOnTable bool
	// AlterTableIndexes: ALTER TABLE t DROP INDEX a, ADD INDEX b (…) changes several
	// indexes of a table in one statement that applies in full or not at all (MySQL). On a
	// dialect without [FeatTransactionalDDL] it is how one index replaces another without
	// a failure losing both.
	AlterTableIndexes bool
	// AlterUniqueConstraint: a UNIQUE table constraint that introspection reports apart
	// from plain indexes is removed with ALTER TABLE … DROP CONSTRAINT and restored with
	// ALTER TABLE … ADD CONSTRAINT … UNIQUE (Postgres, SQL Server). SQLite cannot change a
	// table's constraints in place, so it leaves this off and a generated migration
	// carries a rebuild note instead; MySQL reports a UNIQUE constraint as an ordinary
	// unique index, so the rule never applies there.
	AlterUniqueConstraint bool
	// IndexPrefixLength: an index can hold only the first N characters of a text column,
	// or bytes of a binary one, KEY (col(N)), and must do so for a column whose type has
	// no length limit (MySQL and MariaDB). The length: option of a model's index takes
	// effect only with this rule; elsewhere the index holds the whole column.
	IndexPrefixLength bool
	// ForeignKeyRestrict: a foreign key constraint has the action RESTRICT (all but SQL
	// Server). Without it a model that declares the action is an error when its table is
	// created.
	ForeignKeyRestrict bool
	// ForeignKeySetDefault: a foreign key constraint has the action SET DEFAULT (SQLite,
	// Postgres, SQL Server). InnoDB accepts the words and refuses the statement instead,
	// so without this rule a model that declares the action is an error when its table is
	// created.
	ForeignKeySetDefault bool
	// FoldsUnquotedIdentifiers: an unquoted identifier is folded to one case while a
	// quoted one keeps its own, so "Name" and name are two different columns (Postgres).
	// Elsewhere a column name matches in any letter case, quoted or not. It counts where
	// the predicates of two indexes are compared.
	FoldsUnquotedIdentifiers bool
	// EscapeString: E'…' is a string literal in which a backslash escapes the next
	// character, whatever a plain '…' does with it (Postgres). The catalog reports the
	// string as a plain literal.
	EscapeString bool
}

// SchemaRuler is an optional capability stating the [SchemaRules] of a dialect. One without
// it has the zero value.
type SchemaRuler interface {
	// SchemaRules returns the rules of the dialect.
	SchemaRules() SchemaRules
}

// InsertLimiter is an optional capability stating how much one multi-row INSERT
// may carry, which is what bulk inserts are split by. A dialect without it gets a
// conservative cap of 900 bind arguments and no row cap.
type InsertLimiter interface {
	// MaxInsertArgs is the most bind arguments a multi-row INSERT carries. It
	// lies below the server's own limit for a statement.
	MaxInsertArgs() int
	// MaxInsertRows is the most rows one VALUES list holds, or 0 when only the
	// bind arguments limit it.
	MaxInsertRows() int
}

// TableRenamer is an optional capability for renaming a table in place.
// RenameTableSQL returns the single statement that renames table from to to in
// the connected schema, keeping its rows, primary-key/identity sequence, indexes
// and the foreign keys other tables hold against it (SQLite, Postgres, MySQL/InnoDB
// and SQL Server all re-point those references as part of the rename). It powers
// auto-migrate's adoption of a table under its previous name.
type TableRenamer interface {
	// RenameTableSQL returns the statement that renames table from to to.
	RenameTableSQL(from, to string) string
}

// LockMode is how much of a table a TableLocker statement locks.
type LockMode int

const (
	// LockBlockWriters blocks every other writer of the table, including an
	// insert into an empty table, and every other LockBlockWriters lock on it;
	// readers go on.
	LockBlockWriters LockMode = iota
	// LockBlockAll blocks every other access to the table, readers included —
	// on Postgres the lock DROP TABLE and ALTER TABLE take. On SQL Server it is
	// an exclusive table lock, which DROP and ALTER raise to a schema
	// modification lock; readers that use row versioning (READ COMMITTED with
	// READ_COMMITTED_SNAPSHOT on, or SNAPSHOT isolation) take no shared lock, so
	// they read the last committed rows and go on until then, while writers are
	// blocked. Take it up front in a transaction that will drop or rename the
	// table: starting from LockBlockWriters and upgrading at the DROP deadlocks
	// with a session that read the table and then writes it.
	LockBlockAll
)

// String returns the mode's token: "block-writers" or "block-all".
func (m LockMode) String() string {
	switch m {
	case LockBlockWriters:
		return "block-writers"
	case LockBlockAll:
		return "block-all"
	}
	return "LockMode(" + strconv.Itoa(int(m)) + ")"
}

// TableLocker is an optional capability for serializing access to one table
// inside a transaction. LockTableSQL returns a statement that, run in a
// transaction, holds a lock of the given mode on table until the transaction
// ends, so concurrent lockers queue on it and each then sees what the previous
// one committed. A transaction that must create a single row exactly once (row
// locks cannot guard an insert into an empty table) asks for LockBlockWriters;
// one that changes the table's schema asks for LockBlockAll. A dialect may
// render a stronger lock than the mode asks for. SQLite needs no such statement
// (its first write in a transaction already takes the database's write lock;
// see DatabaseLocker), so only row-locking dialects implement it.
type TableLocker interface {
	// LockTableSQL returns the statement that locks table in the given mode until the
	// transaction ends.
	LockTableSQL(table string, mode LockMode) string
}

// DatabaseLocker is an optional capability for a dialect whose write lock covers
// the whole database (SQLite). LockDatabaseSQL returns a statement that, run as
// the first statement of a transaction, takes that write lock without reading or
// writing any table, so it fires no trigger or foreign key action. Concurrent
// writers then queue on it, and every read after it in the transaction sees what
// they committed. Auto-migrate takes it before adopting a table under its
// previous name.
type DatabaseLocker interface {
	// LockDatabaseSQL returns the statement that takes the database's write lock
	// until the transaction ends.
	LockDatabaseSQL() string
}

// SchemaTableLister is an optional capability for a dialect whose TablesQuery
// lists the tables of every schema the connection can see (SQL Server).
// SchemaTablesQuery lists only the base tables of the connection's default
// schema — the ones an unqualified table name resolves to first. Auto-migrate
// uses it to check which previous table names exist before adopting one.
type SchemaTableLister interface {
	// SchemaTablesQuery returns the SQL listing the base table names of the default
	// schema.
	SchemaTablesQuery() string
}

// Savepointer is an optional capability for a dialect whose savepoint
// statements differ from the standard SAVEPOINT name / ROLLBACK TO SAVEPOINT
// name / RELEASE SAVEPOINT name, which a dialect without it uses. A nested
// transaction runs SavepointSQL when it begins and RollbackToSavepointSQL when
// it rolls back; ReleaseSavepointSQL, run when it commits and after a rollback,
// returns "" when the dialect has no release statement (on SQL Server a
// savepoint lasts until its transaction ends).
type Savepointer interface {
	// SavepointSQL returns the statement that sets the savepoint.
	SavepointSQL(name string) string
	// RollbackToSavepointSQL returns the statement that rolls back to the savepoint.
	RollbackToSavepointSQL(name string) string
	// ReleaseSavepointSQL returns the statement that releases the savepoint, or ""
	// when the dialect has none.
	ReleaseSavepointSQL(name string) string
}

// ColumnTypeAlterer is an optional capability for changing a column's type in
// place. AlterColumnTypeSQL returns the single statement that changes column of
// table to newType, a type as [Dialect.ColumnType] renders it. A dialect that
// cannot change a column's type in place (SQLite) does not implement it, and a
// generated migration carries a rebuild note instead.
type ColumnTypeAlterer interface {
	// AlterColumnTypeSQL returns the statement that changes column's type to newType.
	// What the server resets with the type is left to the caller: on MySQL everything
	// else of the column's definition (NOT NULL, the default, AUTO_INCREMENT, …), on SQL
	// Server NOT NULL and the collation, on Postgres the collation. A generated migration
	// repeats what the live column has.
	AlterColumnTypeSQL(table, column, newType string) string
}

// ColumnTypeCanonicalizer is an optional capability for comparing column types.
// CanonicalColumnType maps a column type, as [Dialect.ColumnType] renders it or
// as the catalog reports it through [Introspector] (in any letter case, with or
// without a size such as "(255)" or "(10,2)"), to a token that is the same for
// every spelling of one type and different for different types. Size and
// precision are dropped, so it tells int from text but not varchar(100) from
// varchar(255). known is false for a spelling the dialect does not recognize.
// Schema diffing reports a column's type as changed only when both its live and
// its model type are known and their tokens differ; on a dialect without this
// capability it reports no type changes.
type ColumnTypeCanonicalizer interface {
	// CanonicalColumnType returns the token of the type raw spells, and whether the
	// dialect recognizes that spelling.
	CanonicalColumnType(raw string) (canonical string, known bool)
}

// ReferencedIndexIntrospector is an optional capability for finding the foreign
// keys that need an index of an existing table. A foreign key references a unique
// index over exactly its referenced columns and every row, and does not work
// without one. Some databases (MySQL, MariaDB) also need an index on its
// referencing columns, and may accept a non-unique index on the referenced ones.
// ReferencedIndexesQuery returns SQL yielding, per foreign key that needs an index
// of table and per index of table that serves it, one row for each column of the
// foreign key in table, in order, or a single row where col is NULL, the FIXED
// five-column shape:
//
//	idx  TEXT  -- the index name
//	name TEXT  -- the foreign key's name, or its referencing columns in
//	              parentheses, (a, b), where the database keeps no names
//	tbl  TEXT  -- the referencing table, with its schema when that is another one;
//	              NULL when the foreign key is table's own and needs idx on its
//	              referencing columns
//	col  TEXT  -- the column of table: a referenced one, or a referencing one where
//	              tbl is NULL; NULL when the foreign key is bound to idx
//	blocks INTEGER -- 1 if the server refuses to change table at all until the
//	              foreign key references a unique index over exactly its columns,
//	              else 0
//
// The rows of one foreign key and index follow each other. A database that binds
// a foreign key to one index when it creates the key (Postgres, SQL Server)
// reports that index only, and no other can take its place. Elsewhere any index
// listed for a foreign key can take over from another, and so can a new one: a
// unique index over exactly the referenced columns, or, where tbl is NULL, any
// index whose key starts with the referencing ones. A foreign key that the primary
// key serves may be left out. The table is resolved the same way as by
// [IndexDefinitionIntrospector]. Auto-migrate refuses to replace the last index a
// foreign key has by one that can't take over, and to change a table while a
// foreign key blocks it; on a dialect without this capability the server decides.
type ReferencedIndexIntrospector interface {
	// ReferencedIndexesQuery returns the SQL listing the foreign keys that need an
	// index of table with the indexes that serve them.
	ReferencedIndexesQuery(table string) string
}

// IdentifierLimiter is an optional capability of a dialect whose database keeps
// fewer than 64 characters of an identifier, the length of the longest index name
// or constraint name the orm generates (under GormNaming). Auto-migrate shortens a
// generated name that is longer; a name given in a tag is used as it is.
type IdentifierLimiter interface {
	// MaxIdentifierBytes returns the length, in bytes, of the longest identifier
	// the database keeps whole.
	MaxIdentifierBytes() int
}
