package sqlgen

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"

	"liteorm.org/dialect"
	"liteorm.org/internal/goclass"
)

// sqlLit returns a single-quoted SQL string literal (single quotes doubled).
func sqlLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// pgLit is sqlLit for Postgres, where a string holding a backslash is written as
// an escape string: in it a backslash is always the escape character, whatever
// standard_conforming_strings says.
func pgLit(s string) string {
	if !strings.Contains(s, `\`) {
		return sqlLit(s)
	}
	return "E" + sqlLit(strings.ReplaceAll(s, `\`, `\\`))
}

// mysqlLit is MySQL's literal for s, one that reads as s whether or not
// sql_mode has NO_BACKSLASH_ESCAPES: a string holding a backslash is written as
// a hexadecimal literal of its UTF-8 bytes, and any other as sqlLit, which only
// doubles its quotes.
func mysqlLit(s string) string {
	if strings.Contains(s, `\`) {
		return "_utf8mb4 0x" + hex.EncodeToString([]byte(s))
	}
	return sqlLit(s)
}

// The four render-only dialects. Each implements dialect.Dialect. SQLite is the
// dialect wired to a live DB; the other three exist so the builder's correctness
// is proven across placeholder/quote/limit/upsert/returning divergences in
// sqlgen_test.go.
var (
	SQLite   dialect.Dialect = sqliteDialect{}
	Postgres dialect.Dialect = postgresDialect{}
	MySQL    dialect.Dialect = mysqlDialect{}
	MSSQL    dialect.Dialect = mssqlDialect{}
	// MySQLWithoutFunctionalIndexes is the MySQL dialect for a server without
	// functional key parts or information_schema.STATISTICS.EXPRESSION: MySQL
	// just before 8.0.13. It renders the same SQL as MySQL but does not advertise
	// dialect.FeatFunctionalIndex, and its index-definition query doesn't read the
	// EXPRESSION column. MySQLFor describes a server that lacks more, such as
	// MariaDB.
	MySQLWithoutFunctionalIndexes dialect.Dialect = mysqlDialect{NoFunctionalIndexes: true}
)

// PostgresServer says what a Postgres server has beyond what every supported
// version does, which is the zero value.
type PostgresServer struct {
	// ReturningOld: RETURNING can read the row from before an UPDATE.
	ReturningOld bool
}

// PostgresFor returns the Postgres dialect for a server that has what s says.
func PostgresFor(s PostgresServer) dialect.Dialect { return postgresDialect(s) }

// MySQLServer says how a MySQL-family server differs from MySQL 8.0.13 and later,
// which is the zero value.
type MySQLServer struct {
	// NoFunctionalIndexes: no functional key parts, and no
	// information_schema.STATISTICS.EXPRESSION.
	NoFunctionalIndexes bool
	// NoForShare: a shared row lock is LOCK IN SHARE MODE, not FOR SHARE.
	NoForShare bool
	// NoJSONType: JSON is an alias of LONGTEXT, which is the type the catalog
	// reports for a JSON column.
	NoJSONType bool
	// MariaDBComments: the server runs the SQL of a /*M! … */ comment.
	MariaDBComments bool
	// SQLDefaults: information_schema.COLUMNS reports a column default as SQL (a
	// string in quotes, and the word NULL for a nullable column without one), not
	// as its value.
	SQLDefaults bool
	// NoBackslashEscapes: the session's sql_mode has NO_BACKSLASH_ESCAPES, so a
	// backslash in a string literal is an ordinary character.
	NoBackslashEscapes bool
	// FullBinaryDefaults: information_schema.COLUMNS reports a BINARY or VARBINARY
	// column's constant default in full, as x'…'. MySQL cuts it at the first zero
	// byte and leaves out a BINARY column's padding; a MariaDB server before 11.7
	// writes its bytes as text in quotes, where a byte that is not UTF-8 reads as ?.
	// Without it, the defaults of those columns are read from the table
	// ([dialect.ColumnDefaultReader]).
	FullBinaryDefaults bool
	// NoMD5: the server has no MD5 function. MySQL 9.6 moved it to a component that
	// is not installed by default.
	NoMD5 bool
}

// MySQLFor returns the MySQL dialect for a server that differs as s says.
func MySQLFor(s MySQLServer) dialect.Dialect { return mysqlDialect(s) }

// quoteWith quotes ident using the given quote bytes, doubling an embedded
// close byte (so ] -> ]] for brackets, " -> "" for double quotes, and a
// backtick -> two backticks).
func quoteWith(b []byte, openCh, closeCh byte, ident string) []byte {
	b = append(b, openCh)
	for i := 0; i < len(ident); i++ {
		if ident[i] == closeCh {
			b = append(b, closeCh)
		}
		b = append(b, ident[i])
	}
	b = append(b, closeCh)
	return b
}

// typeTable is a dialect's column type for each Go storage class. A class with a sized
// type takes that for the field's Size, and the one in classes, if it has any, only for a
// field without a Size.
type typeTable struct {
	classes [goclass.Count]string
	sized   map[goclass.Class]sizedType
}

// sizedType is a type with a length, in characters or bytes: name(n) for a Size up to max.
// A larger Size takes the first of larger that holds it, else unbounded, as does a negative
// one.
type sizedType struct {
	name      string
	max       int
	larger    []sizeTier
	unbounded string
	dflt      int // the length without a Size; 0 leaves that to typeTable.classes
}

// sizeTier is a type holding up to max characters or bytes.
type sizeTier struct {
	max int
	typ string
}

// columnType returns the column type for f's Go type.
func (t *typeTable) columnType(f *dialect.Field) string {
	c := goclass.Of(f.GoType)
	sized, ok := t.sized[c]
	size := f.Size
	if size == 0 {
		size = sized.dflt
	}
	switch {
	case !ok || size == 0:
		return t.classes[c]
	case size < 0:
		return sized.unbounded
	case size <= sized.max:
		return sized.name + "(" + strconv.Itoa(size) + ")"
	}
	for _, tier := range sized.larger {
		if size <= tier.max {
			return tier.typ
		}
	}
	return sized.unbounded
}

// --- SQLite ---------------------------------------------------------------

type sqliteDialect struct{}

func (sqliteDialect) Name() string { return "sqlite" }
func (sqliteDialect) Features() dialect.Feature {
	return dialect.FeatReturning | dialect.FeatInsertOnConflict | dialect.FeatCTE |
		dialect.FeatJSON | dialect.FeatLastInsertID | dialect.FeatIntersectExcept |
		dialect.FeatUpdateFrom | dialect.FeatMatch | dialect.FeatTransactionalDDL |
		dialect.FeatFunctionalIndex | dialect.FeatPartialIndex | dialect.FeatRecursiveKeyword |
		dialect.FeatJSONPath | dialect.FeatFullJoin |
		dialect.FeatInsertDefaultValues | dialect.FeatOffsetRequiresLimit | dialect.FeatBracketQuote |
		dialect.FeatRegexp | dialect.FeatJSONKeyIsPath | dialect.FeatNullsOrder
}

// SchemaRules says how the dialect writes schema statements.
func (sqliteDialect) SchemaRules() dialect.SchemaRules {
	return dialect.SchemaRules{
		CreateTableIfNotExists:       true,
		AddColumnKeyword:             true,
		AutoIncrementAfterPrimaryKey: true,
		NullablePrimaryKey:           true,
		CaseInsensitiveTableNames:    true,
		ForeignKeyRestrict:           true,
		ForeignKeySetDefault:         true,
	}
}
func (sqliteDialect) AppendPlaceholder(b []byte, _ int) []byte { return append(b, '?') }
func (sqliteDialect) QuoteIdent(b []byte, ident string) []byte { return quoteWith(b, '"', '"', ident) }
func (sqliteDialect) ColumnType(f *dialect.Field) string       { return sqliteTypes.columnType(f) }

// ChooseColumnType returns the type of types for this database.
func (sqliteDialect) ChooseColumnType(types dialect.ColumnTypes) string { return types.SQLite }

func (sqliteDialect) AutoIncrement(*dialect.Field) string { return "AUTOINCREMENT" }
func (sqliteDialect) DefaultSchema() string               { return "main" }

// ColumnsQuery lists the generated columns too, which pragma_table_info leaves out, but
// not the hidden columns of a virtual table (hidden = 1).
func (sqliteDialect) ColumnsQuery(table string) string {
	return "SELECT name, type FROM pragma_table_xinfo(" + sqlLit(table) + ") WHERE hidden <> 1"
}
func (sqliteDialect) IndexesQuery(table string) string {
	return "SELECT name FROM pragma_index_list(" + sqlLit(table) + ")"
}

// IndexDefinitionsQuery reads pragma_index_list / pragma_index_xinfo, of which
// only the key columns count (the others locate the row); origin
// tells a CREATE INDEX ('c') from a UNIQUE constraint ('u') and the primary key
// ('pk', excluded). The partial predicate is the text after WHERE in the stored
// CREATE INDEX statement (whitespace normalized in place, so offsets agree). A
// key part's collation is told when the statement names one; otherwise it is the
// column's own, which an index created without one takes again.
func (sqliteDialect) IndexDefinitionsQuery(table string) string {
	flat := "replace(replace(replace(m.sql, char(10), ' '), char(13), ' '), char(9), ' ')"
	return `SELECT il.name AS name, ii.seqno AS seq, ii.name AS col, NULL AS expr,
	il."unique" AS uniq, CASE WHEN il.origin = 'u' THEN 1 ELSE 0 END AS cons,
	CASE WHEN il.partial = 1 THEN trim(substr(m.sql, instr(upper(` + flat + `), ' WHERE ') + 7)) END AS pred, NULL AS nulls,
	ii."desc" AS descending,
	CASE WHEN m.sql LIKE '%collate%' THEN 'COLLATE "' || replace(ii.coll, '"', '""') || '"' END AS opts,
	NULL AS kind, NULL AS tail, NULL AS lost, NULL AS rules
FROM pragma_index_list(` + sqlLit(table) + `) il
JOIN pragma_index_xinfo(il.name) ii ON ii."key" = 1
LEFT JOIN sqlite_master m ON m.type = 'index' AND m.name = il.name
WHERE il.origin <> 'pk'
ORDER BY il.name, ii.seqno`
}
func (sqliteDialect) ForeignKeyColumnsQuery(table string) string {
	return `SELECT "from" AS col FROM pragma_foreign_key_list(` + sqlLit(table) + `)`
}

// notInternalTable is the condition that name, a sqlite_master name column, is
// not one of SQLite's own tables, whose names all start with "sqlite_". The
// underscore is escaped: it is a LIKE wildcard, and a table may be named
// "sqlitedata".
func notInternalTable(name string) string { return name + ` NOT LIKE 'sqlite\_%' ESCAPE '\'` }

func (sqliteDialect) TablesQuery() string {
	return "SELECT name FROM sqlite_master WHERE type='table' AND " + notInternalTable("name") + " ORDER BY name"
}
func (sqliteDialect) ColumnsFullQuery(table string) string {
	return `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_xinfo(` + sqlLit(table) + `) WHERE hidden <> 1`
}

// ComputedColumnsQuery lists the generated columns: virtual ones are hidden = 2, and
// stored ones 3.
func (sqliteDialect) ComputedColumnsQuery(table string) string {
	return "SELECT name FROM pragma_table_xinfo(" + sqlLit(table) + ") WHERE hidden IN (2, 3)"
}
func (sqliteDialect) QueryPlanSQL(stmt string) string { return "EXPLAIN QUERY PLAN " + stmt }

// AllColumnsFullQuery and ForeignKeysQuery JOIN the table-valued pragma functions
// against sqlite_master so the whole schema's columns / foreign keys come back in
// one query each (no per-table round trips).
func (sqliteDialect) AllColumnsFullQuery() string {
	return `SELECT m.name AS tbl, ti.name, ti.type, ti."notnull", ti.dflt_value, ti.pk
FROM sqlite_master m JOIN pragma_table_xinfo(m.name) ti
WHERE m.type = 'table' AND ti.hidden <> 1 AND ` + notInternalTable("m.name") + `
ORDER BY m.name, ti.cid`
}
func (sqliteDialect) ForeignKeysQuery() string {
	// No name: the pragma has none, only the text of CREATE TABLE.
	// "to" is NULL for a constraint that names no column, which is one to the primary key.
	return `SELECT m.name AS tbl, fk."from" AS from_col, fk."table" AS ref_table,
	COALESCE(fk."to", (SELECT ti.name FROM pragma_table_info(fk."table") ti WHERE ti.pk = fk.seq + 1), '') AS ref_col,
	fk.on_delete, fk.on_update
FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) fk
WHERE m.type = 'table' AND ` + notInternalTable("m.name")
}

// ProvisionSearchSQL builds the CREATE VIRTUAL TABLE for a search sidecar — an
// FTS5 table for full-text, a sqlite-vec vec0 table for vector — keyed by the
// base table's primary key, plus the AFTER INSERT/UPDATE/DELETE triggers that
// keep it in sync when Sync is [dialect.SearchSyncTriggers] (FTS external-content
// always; vectors when the embedding is a stored column). Idempotent via IF NOT
// EXISTS. An option value outside its set is an error.
func (d sqliteDialect) ProvisionSearchSQL(spec dialect.SearchSpec) ([]string, error) {
	switch spec.Kind {
	case dialect.SearchVector:
		create, err := d.vec0CreateSQL(spec)
		if err != nil {
			return nil, err
		}
		switch spec.Sync {
		case dialect.SearchSyncTriggers:
			return append([]string{create}, d.vecTriggerSQL(spec)...), nil
		case dialect.SearchSyncHooks:
			return []string{create}, nil
		}
		return nil, fmt.Errorf("liteorm: vector sidecar %q has unknown sync %v", spec.Name, spec.Sync)
	case dialect.SearchFullText:
		if spec.Content != dialect.FTSContentExternal {
			// Only external-content FTS5 is sync-wired (its triggers mirror the base
			// table). Refuse other content modes rather than create a sidecar that
			// silently never updates.
			return nil, fmt.Errorf("liteorm: full-text content=%q is not supported yet — only external content is kept in sync", spec.Content)
		}
		create, err := d.fts5CreateSQL(spec)
		if err != nil {
			return nil, err
		}
		return append([]string{create}, d.ftsTriggerSQL(spec)...), nil
	}
	return nil, fmt.Errorf("liteorm: unknown search kind %d", spec.Kind)
}

// DropSearchSQL drops a search sidecar and its sync triggers (idempotent).
func (d sqliteDialect) DropSearchSQL(spec dialect.SearchSpec) ([]string, error) {
	var stmts []string
	for _, suffix := range []string{"_ai", "_au", "_ad"} {
		stmts = append(stmts, "DROP TRIGGER IF EXISTS "+string(d.QuoteIdent(nil, spec.Name+suffix)))
	}
	stmts = append(stmts, "DROP TABLE IF EXISTS "+string(d.QuoteIdent(nil, spec.Name)))
	return stmts, nil
}

// vecKeyToken is the SQL token a vec0 sidecar is keyed by: the implicit "rowid"
// for an int64 primary key, else the explicit (quoted) key column.
func (d sqliteDialect) vecKeyToken(spec dialect.SearchSpec) string {
	if !spec.RowidKeyed() {
		return string(d.QuoteIdent(nil, spec.PKColumn))
	}
	return "rowid"
}

// UpsertSearchRowSQL replaces one row's embedding in a hook-synced vec0 sidecar
// (DELETE then INSERT — vec0's portable replace). DeleteSearchRowSQL removes it.
func (d sqliteDialect) UpsertSearchRowSQL(spec dialect.SearchSpec, key any, value any) ([]dialect.SearchStmt, error) {
	if spec.Kind != dialect.SearchVector {
		return nil, fmt.Errorf("liteorm: hook-mode sync is implemented for vector sidecars only")
	}
	blob, err := vecBlob(value)
	if err != nil {
		return nil, err
	}
	// A []float32 embedding is bound as a float32 blob; an int8 or bit column
	// quantizes it in SQL. A pre-encoded []byte is bound as given.
	ph := "?"
	if _, raw := value.([]byte); !raw {
		switch spec.Encoding {
		case dialect.VectorEncodingFloat32:
		case dialect.VectorEncodingInt8:
			ph = "vec_quantize_int8(vec_f32(?), 'unit')"
		case dialect.VectorEncodingBit:
			ph = "vec_quantize_binary(vec_f32(?))"
		default:
			return nil, fmt.Errorf("liteorm: vector sidecar %q has unknown encoding %v", spec.Name, spec.Encoding)
		}
	}
	name, keyCol := string(d.QuoteIdent(nil, spec.Name)), d.vecKeyToken(spec)
	return []dialect.SearchStmt{
		{SQL: "DELETE FROM " + name + " WHERE " + keyCol + " = ?", Args: []any{key}},
		{SQL: "INSERT INTO " + name + "(" + keyCol + ", embedding) VALUES (?, " + ph + ")", Args: []any{key, blob}},
	}, nil
}

func (d sqliteDialect) DeleteSearchRowSQL(spec dialect.SearchSpec, key any) ([]dialect.SearchStmt, error) {
	name, keyCol := string(d.QuoteIdent(nil, spec.Name)), d.vecKeyToken(spec)
	return []dialect.SearchStmt{
		{SQL: "DELETE FROM " + name + " WHERE " + keyCol + " = ?", Args: []any{key}},
	}, nil
}

// vecBlob encodes an embedding into sqlite-vec's compact little-endian float32
// blob, or passes a pre-encoded []byte through unchanged.
func vecBlob(value any) ([]byte, error) {
	switch v := value.(type) {
	case []byte:
		return v, nil
	case []float32:
		b := make([]byte, len(v)*4)
		for i, x := range v {
			binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
		}
		return b, nil
	}
	return nil, fmt.Errorf("liteorm: vector embedding must be []float32 or []byte, got %T", value)
}

// ftsTriggerSQL builds the standard FTS5 external-content sync triggers: insert
// mirrors the new row, delete emits the FTS5 'delete' command, update does both.
func (d sqliteDialect) ftsTriggerSQL(spec dialect.SearchSpec) []string {
	qi := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	fts, base, pk := qi(spec.Name), qi(spec.Table), qi(spec.PKColumn)
	cols := make([]string, len(spec.Columns))
	for i, c := range spec.Columns {
		cols[i] = qi(c)
	}
	colList := strings.Join(cols, ", ")
	newParts := []string{"new." + pk}
	oldParts := []string{"old." + pk}
	for _, c := range cols {
		newParts = append(newParts, "new."+c)
		oldParts = append(oldParts, "old."+c)
	}
	newVals := strings.Join(newParts, ", ")
	oldVals := strings.Join(oldParts, ", ")
	ins := func(prefixCol bool, vals string) string {
		if prefixCol { // FTS5 'delete' command form: INSERT INTO fts(fts, rowid, cols)
			return "INSERT INTO " + fts + "(" + fts + ", rowid, " + colList + ") VALUES('delete', " + vals + ")"
		}
		return "INSERT INTO " + fts + "(rowid, " + colList + ") VALUES (" + vals + ")"
	}
	return []string{
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_ai") + " AFTER INSERT ON " + base +
			" BEGIN " + ins(false, newVals) + "; END",
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_ad") + " AFTER DELETE ON " + base +
			" BEGIN " + ins(true, oldVals) + "; END",
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_au") + " AFTER UPDATE ON " + base +
			" BEGIN " + ins(true, oldVals) + "; " + ins(false, newVals) + "; END",
	}
}

// vecTriggerSQL builds the vec0 sync triggers for trigger mode (the embedding is
// a stored base column copied into the sidecar). int64 PKs key the sidecar by
// rowid; other PKs by an explicit key column.
func (d sqliteDialect) vecTriggerSQL(spec dialect.SearchSpec) []string {
	qi := func(s string) string { return string(d.QuoteIdent(nil, s)) }
	vec, base, pk, emb := qi(spec.Name), qi(spec.Table), qi(spec.PKColumn), qi(spec.Columns[0])
	keyCol := d.vecKeyToken(spec)
	return []string{
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_ai") + " AFTER INSERT ON " + base +
			" WHEN new." + emb + " IS NOT NULL BEGIN " +
			"INSERT INTO " + vec + "(" + keyCol + ", embedding) VALUES (new." + pk + ", new." + emb + "); END",
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_ad") + " AFTER DELETE ON " + base +
			" BEGIN DELETE FROM " + vec + " WHERE " + keyCol + " = old." + pk + "; END",
		"CREATE TRIGGER IF NOT EXISTS " + qi(spec.Name+"_au") + " AFTER UPDATE ON " + base +
			" BEGIN DELETE FROM " + vec + " WHERE " + keyCol + " = old." + pk + "; " +
			"INSERT INTO " + vec + "(" + keyCol + ", embedding) SELECT new." + pk + ", new." + emb +
			" WHERE new." + emb + " IS NOT NULL; END",
	}
}

func (d sqliteDialect) vec0CreateSQL(spec dialect.SearchSpec) (string, error) {
	var colType string
	switch spec.Encoding {
	case dialect.VectorEncodingFloat32:
		colType = "float"
	case dialect.VectorEncodingInt8:
		colType = "int8"
	case dialect.VectorEncodingBit:
		colType = "bit"
	default:
		return "", fmt.Errorf("liteorm: vector sidecar %q has unknown encoding %v", spec.Name, spec.Encoding)
	}
	switch spec.Metric {
	case dialect.VectorMetricL2, dialect.VectorMetricCosine, dialect.VectorMetricL1, dialect.VectorMetricHamming:
	default:
		return "", fmt.Errorf("liteorm: vector sidecar %q has unknown metric %v", spec.Name, spec.Metric)
	}
	embed := "embedding " + colType + "[" + strconv.Itoa(spec.Dim) + "]"
	if spec.Encoding != dialect.VectorEncodingBit { // bit[] ranks by Hamming implicitly and rejects a distance= clause
		embed += " distance=" + spec.Metric.String()
	}
	var b strings.Builder
	b.WriteString("CREATE VIRTUAL TABLE IF NOT EXISTS ")
	b.Write(d.QuoteIdent(nil, spec.Name))
	b.WriteString(" USING vec0(")
	if !spec.RowidKeyed() {
		// A non-integer key (e.g. string PK) needs an explicit primary-key column;
		// an integer PK maps onto vec0's implicit rowid. vec0's constructor parser
		// rejects a quoted identifier here, so the key-column name is written raw.
		b.WriteString(spec.PKColumn + " text primary key, ")
	}
	b.WriteString(embed)
	b.WriteByte(')')
	return b.String(), nil
}

func (d sqliteDialect) fts5CreateSQL(spec dialect.SearchSpec) (string, error) {
	var b strings.Builder
	b.WriteString("CREATE VIRTUAL TABLE IF NOT EXISTS ")
	b.Write(d.QuoteIdent(nil, spec.Name))
	b.WriteString(" USING fts5(")
	for i, c := range spec.Columns {
		if i > 0 {
			b.WriteString(", ")
		}
		b.Write(d.QuoteIdent(nil, c))
	}
	// External content (the only sync-wired mode; ProvisionSearchSQL rejects others):
	// the index reads the text from the base table by rowid, kept current by triggers.
	b.WriteString(", content=" + sqlLit(spec.Table))
	b.WriteString(", content_rowid=" + sqlLit(spec.PKColumn))
	if spec.Tokenizer != "" {
		b.WriteString(", tokenize=" + sqlLit(spec.Tokenizer))
	}
	if len(spec.Prefix) > 0 {
		parts := make([]string, len(spec.Prefix))
		for i, p := range spec.Prefix {
			parts[i] = strconv.Itoa(p)
		}
		b.WriteString(", prefix=" + sqlLit(strings.Join(parts, " ")))
	}
	switch spec.Detail {
	case dialect.FTSDetailFull: // the FTS5 default; no option written
	case dialect.FTSDetailColumn, dialect.FTSDetailNone:
		b.WriteString(", detail=" + spec.Detail.String())
	default:
		return "", fmt.Errorf("liteorm: full-text sidecar %q has unknown detail %v", spec.Name, spec.Detail)
	}
	b.WriteByte(')')
	return b.String(), nil
}

// sqliteTypes maps each Go storage class to its SQLite column type. Time takes
// a TIMESTAMP-affinity declared type, so the driver round-trips time.Time (and
// sql.NullTime) instead of returning a bare string.
var sqliteTypes = typeTable{classes: [goclass.Count]string{
	goclass.Text:      "TEXT",
	goclass.Bool:      "INTEGER",
	goclass.NarrowInt: "INTEGER",
	goclass.WideInt:   "INTEGER",
	goclass.Float:     "REAL",
	goclass.Bytes:     "BLOB",
	goclass.Time:      "TIMESTAMP",
}}

// --- Postgres -------------------------------------------------------------

type postgresDialect PostgresServer

// readsConflictAfterFrom says that an ON CONFLICT may follow the FROM of a SELECT.
func (postgresDialect) readsConflictAfterFrom() {}

func (postgresDialect) Name() string { return "postgres" }
func (d postgresDialect) Features() dialect.Feature {
	f := dialect.FeatReturning | dialect.FeatInsertOnConflict | dialect.FeatCTE |
		dialect.FeatJSON | dialect.FeatJSONB | dialect.FeatArray | dialect.FeatIdentity |
		dialect.FeatRowLocking | dialect.FeatDistinctOn | dialect.FeatIntersectExcept | dialect.FeatIntersectBindsTighter |
		dialect.FeatLateral | dialect.FeatUpdateFrom | dialect.FeatTransactionalDDL |
		dialect.FeatFunctionalIndex | dialect.FeatPartialIndex | dialect.FeatRecursiveKeyword |
		dialect.FeatJSONPath | dialect.FeatFullJoin | dialect.FeatInsertDefaultValues |
		dialect.FeatNestedComment | dialect.FeatNullsOrder | dialect.FeatNullsSortHigh |
		dialect.FeatNoKeyUpdate
	if d.ReturningOld {
		f |= dialect.FeatReturningOld
	}
	return f
}

// SchemaRules says how the dialect writes schema statements.
func (postgresDialect) SchemaRules() dialect.SchemaRules {
	return dialect.SchemaRules{
		CreateTableIfNotExists:   true,
		AddColumnKeyword:         true,
		AlterUniqueConstraint:    true,
		ForeignKeyRestrict:       true,
		ForeignKeySetDefault:     true,
		FoldsUnquotedIdentifiers: true,
		EscapeString:             true,
	}
}
func (postgresDialect) AppendPlaceholder(b []byte, n int) []byte {
	b = append(b, '$')
	return strconv.AppendInt(b, int64(n), 10)
}
func (postgresDialect) QuoteIdent(b []byte, ident string) []byte {
	return quoteWith(b, '"', '"', ident)
}
func (postgresDialect) ColumnType(f *dialect.Field) string { return postgresType(f) }

// ChooseColumnType returns the type of types for this database.
func (postgresDialect) ChooseColumnType(types dialect.ColumnTypes) string { return types.Postgres }

func (postgresDialect) AutoIncrement(*dialect.Field) string { return "" } // SERIAL/IDENTITY via ColumnType
func (postgresDialect) DefaultSchema() string               { return "public" }

// ColumnsQuery reads the table an unqualified reference resolves to through the
// search_path, as IndexDefinitionsQuery does.
func (postgresDialect) ColumnsQuery(table string) string {
	return `SELECT column_name AS name, data_type AS type FROM information_schema.columns
WHERE table_name = ` + pgLit(table) + ` AND table_schema = (SELECT n.nspname FROM pg_class r
	JOIN pg_namespace n ON n.oid = r.relnamespace WHERE r.oid = to_regclass(quote_ident(` + pgLit(table) + `)))
ORDER BY ordinal_position`
}

// ComputedColumnsQuery lists the columns that are GENERATED ALWAYS AS an expression.
func (postgresDialect) ComputedColumnsQuery(table string) string {
	return `SELECT column_name FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name = ` + pgLit(table) + ` AND is_generated = 'ALWAYS'`
}
func (postgresDialect) ColumnsFullQuery(table string) string {
	return pgColumnsFull("c.table_name = " + pgLit(table))
}
func (postgresDialect) AllColumnsFullQuery() string { return pgColumnsFull("") }

// pgColumnsFull builds the rich-column query; with an empty tableFilter it is the
// schema-wide form (table name prefixed onto each row), otherwise the per-table
// form. PK position comes from the table's PRIMARY KEY constraint.
func pgColumnsFull(tableFilter string) string {
	sel := "c.column_name AS name, c.data_type AS type, CASE WHEN c.is_nullable = 'NO' THEN 1 ELSE 0 END AS notnull, c.column_default AS dflt, COALESCE(k.ordinal_position, 0) AS pk"
	where := "c.table_schema = current_schema()"
	order := "c.table_name, c.ordinal_position"
	if tableFilter != "" {
		where += " AND " + tableFilter
		order = "c.ordinal_position"
	} else {
		sel = "c.table_name AS tbl, " + sel
	}
	return `SELECT ` + sel + `
FROM information_schema.columns c
LEFT JOIN information_schema.table_constraints tc ON tc.table_schema = c.table_schema AND tc.table_name = c.table_name AND tc.constraint_type = 'PRIMARY KEY'
LEFT JOIN information_schema.key_column_usage k ON k.constraint_name = tc.constraint_name AND k.table_schema = tc.table_schema AND k.column_name = c.column_name
WHERE ` + where + `
ORDER BY ` + order
}

// ForeignKeysQuery covers the tables that their name alone finds through the search path, as
// the queries of one table do.
func (postgresDialect) ForeignKeysQuery() string {
	action := func(col string) string {
		return "CASE " + col + " WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT' WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL' WHEN 'd' THEN 'SET DEFAULT' END"
	}
	return `SELECT t.relname AS tbl, a.attname AS from_col, rt.relname AS ref_table, ra.attname AS ref_col,
	` + action("c.confdeltype") + ` AS on_delete, ` + action("c.confupdtype") + ` AS on_update, c.conname AS name
FROM pg_constraint c
CROSS JOIN LATERAL unnest(c.conkey, c.confkey) WITH ORDINALITY AS k(col, ref, pos)
JOIN pg_class t ON t.oid = c.conrelid
JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.col
JOIN pg_class rt ON rt.oid = c.confrelid
JOIN pg_attribute ra ON ra.attrelid = c.confrelid AND ra.attnum = k.ref
WHERE c.contype = 'f' AND pg_table_is_visible(c.conrelid)
ORDER BY t.relname, c.conname, k.pos`
}

// LockTableSQL takes SHARE ROW EXCLUSIVE for dialect.LockBlockWriters (it
// conflicts with itself and with row writes, so concurrent lockers and writers
// queue until commit) and ACCESS EXCLUSIVE for dialect.LockBlockAll.
func (d postgresDialect) LockTableSQL(table string, mode dialect.LockMode) string {
	m := "SHARE ROW EXCLUSIVE"
	if mode == dialect.LockBlockAll {
		m = "ACCESS EXCLUSIVE"
	}
	return "LOCK TABLE " + string(d.QuoteIdent(nil, table)) + " IN " + m + " MODE"
}

func (postgresDialect) IndexesQuery(table string) string {
	return `SELECT i.relname AS name FROM pg_index ix JOIN pg_class i ON i.oid = ix.indexrelid
WHERE ix.indrelid = to_regclass(quote_ident(` + pgLit(table) + `))`
}

// IndexDefinitionsQuery reads pg_index for the table an unqualified reference
// resolves to through the search_path (to_regclass, as DDL naming the table
// does): key columns from indkey (0 = an expression, rendered by
// pg_get_indexdef), the predicate from indpred, and constraint backing from
// pg_constraint. A collation or an operator class is told when it is not the
// column's default. NULLS NOT DISTINCT is read through to_jsonb, since a server
// before Postgres 15 has no indnullsnotdistinct column; in a table constraint it
// stands before the key, in an index after it. An index of another access method
// than btree, the one CREATE INDEX builds, has a NULL seq.
func (postgresDialect) IndexDefinitionsQuery(table string) string {
	return `SELECT i.relname AS name, CASE WHEN am.amname = 'btree' THEN k.n END AS seq,
	CASE WHEN k.attnum > 0 THEN a.attname::text END AS col,
	CASE WHEN k.attnum = 0 THEN pg_get_indexdef(ix.indexrelid, k.n::int, true) END AS expr,
	CASE WHEN ix.indisunique THEN 1 ELSE 0 END AS uniq,
	CASE WHEN uc.oid IS NOT NULL THEN 1 ELSE 0 END AS cons,
	pg_get_expr(ix.indpred, ix.indrelid) AS pred,
	CASE WHEN pg_indexam_has_property(i.relam, 'can_order') THEN
		CASE WHEN (ix.indoption[k.n - 1] & 1 <> 0) <> (ix.indoption[k.n - 1] & 2 <> 0) THEN 1 ELSE 0 END
	END AS nulls,
	CASE WHEN ix.indoption[k.n - 1] & 1 <> 0 THEN 1 ELSE 0 END AS descending,
	NULLIF(concat_ws(' ',
		(SELECT 'COLLATE ' || CASE WHEN pg_collation_is_visible(o.oid) THEN '' ELSE quote_ident(n.nspname) || '.' END || quote_ident(o.collname)
			FROM pg_collation o JOIN pg_namespace n ON n.oid = o.collnamespace WHERE o.oid = ix.indcollation[k.n - 1] AND o.oid <> a.attcollation),
		(SELECT CASE WHEN pg_opclass_is_visible(o.oid) THEN '' ELSE quote_ident(n.nspname) || '.' END || quote_ident(o.opcname)
			FROM pg_opclass o JOIN pg_namespace n ON n.oid = o.opcnamespace WHERE o.oid = ix.indclass[k.n - 1] AND NOT o.opcdefault)), '') AS opts,
	CASE WHEN uc.oid IS NOT NULL AND x.nulls_equal THEN 'NULLS NOT DISTINCT' END AS kind,
	NULLIF(concat_ws(' ',
		(SELECT 'INCLUDE (' || string_agg(quote_ident(c.attname), ', ' ORDER BY n.n) || ')'
			FROM unnest(ix.indkey::int2[]) WITH ORDINALITY AS n(attnum, n) JOIN pg_attribute c ON c.attrelid = ix.indrelid AND c.attnum = n.attnum
			WHERE n.n > ix.indnkeyatts),
		CASE WHEN uc.oid IS NULL AND x.nulls_equal THEN 'NULLS NOT DISTINCT' END,
		'WITH (' || array_to_string(i.reloptions, ', ') || ')',
		(SELECT CASE WHEN uc.oid IS NOT NULL THEN 'USING INDEX ' ELSE '' END || 'TABLESPACE ' || quote_ident(s.spcname) FROM pg_tablespace s WHERE s.oid = i.reltablespace),
		CASE WHEN uc.condeferrable THEN 'DEFERRABLE' END, CASE WHEN uc.condeferred THEN 'INITIALLY DEFERRED' END), '') AS tail,
	NULLIF(concat_ws(', ',
		CASE WHEN ix.indisexclusion THEN 'exclusion constraint' END,
		CASE WHEN ix.indisreplident THEN 'REPLICA IDENTITY setting' END,
		CASE WHEN ix.indisclustered THEN 'CLUSTER setting' END,
		CASE WHEN am.amname <> 'btree' THEN am.amname || ' access method' END), '') AS lost,
	CASE WHEN ix.indisunique AND x.nulls_equal THEN 'NULLS NOT DISTINCT' END AS rules
FROM pg_index ix
JOIN pg_class i ON i.oid = ix.indexrelid
JOIN pg_am am ON am.oid = i.relam
LEFT JOIN pg_constraint uc ON uc.conindid = ix.indexrelid AND uc.contype = 'u'
CROSS JOIN LATERAL (SELECT COALESCE((to_jsonb(ix) ->> 'indnullsnotdistinct')::boolean, false) AS nulls_equal) x
CROSS JOIN LATERAL unnest(ix.indkey::int2[]) WITH ORDINALITY AS k(attnum, n)
LEFT JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum
WHERE ix.indrelid = to_regclass(quote_ident(` + pgLit(table) + `))
	AND NOT ix.indisprimary AND k.n <= ix.indnkeyatts
ORDER BY i.relname, k.n`
}
func (postgresDialect) ForeignKeyColumnsQuery(table string) string {
	return `SELECT a.attname::text AS col
FROM pg_constraint c
JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey)
WHERE c.contype = 'f' AND c.conrelid = to_regclass(quote_ident(` + pgLit(table) + `))`
}
func (postgresDialect) TablesQuery() string {
	return "SELECT table_name AS name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE' ORDER BY table_name"
}

// postgresTypes maps each Go storage class to its Postgres column type.
var postgresTypes = typeTable{classes: [goclass.Count]string{
	goclass.Text:      "TEXT",
	goclass.Bool:      "BOOLEAN",
	goclass.NarrowInt: "INTEGER",
	goclass.WideInt:   "BIGINT",
	goclass.Float:     "DOUBLE PRECISION",
	goclass.Bytes:     "BYTEA",
	goclass.Time:      "TIMESTAMPTZ",
}}

// postgresType renders an auto-increment column as BIGSERIAL, whatever its Go
// type, and any other column from postgresTypes.
func postgresType(f *dialect.Field) string {
	if f.AutoIncrement {
		return "BIGSERIAL"
	}
	if f.NoZone && goclass.Of(f.GoType) == goclass.Time {
		return "TIMESTAMP"
	}
	return postgresTypes.columnType(f)
}

// --- MySQL ----------------------------------------------------------------

// mysqlDialect renders MySQL SQL for the server it describes.
type mysqlDialect MySQLServer

func (mysqlDialect) Name() string { return "mysql" }
func (d mysqlDialect) Features() dialect.Feature {
	f := dialect.FeatOnDuplicateKey | dialect.FeatCTE | dialect.FeatJSON |
		dialect.FeatIdentity | dialect.FeatLastInsertID | dialect.FeatRowLocking |
		dialect.FeatRecursiveKeyword | dialect.FeatOffsetRequiresLimit | dialect.FeatHashComment |
		dialect.FeatExecutableComment | dialect.FeatCompoundRowLock | dialect.FeatIntegerAvgIsDecimal |
		dialect.FeatSequentialSet
	if !d.NoFunctionalIndexes {
		f |= dialect.FeatFunctionalIndex
	}
	if d.NoForShare {
		f |= dialect.FeatLockInShareMode
	}
	if d.MariaDBComments {
		f |= dialect.FeatMariaDBExecutableComment
	} else {
		f |= dialect.FeatSelectItemShadowsColumn // MariaDB doesn't have the bug
	}
	if !d.NoBackslashEscapes {
		f |= dialect.FeatBackslashEscapes
	}
	return f
}

// SchemaRules says how the dialect writes schema statements.
func (mysqlDialect) SchemaRules() dialect.SchemaRules {
	return dialect.SchemaRules{
		CreateTableIfNotExists: true,
		AddColumnKeyword:       true,
		DropIndexOnTable:       true,
		AlterTableIndexes:      true,
		IndexPrefixLength:      true,
		ForeignKeyRestrict:     true,
	}
}
func (mysqlDialect) AppendPlaceholder(b []byte, _ int) []byte { return append(b, '?') }
func (mysqlDialect) QuoteIdent(b []byte, ident string) []byte { return quoteWith(b, '`', '`', ident) }
func (mysqlDialect) ColumnType(f *dialect.Field) string       { return mysqlTypes.columnType(f) }

// ChooseColumnType returns the type of types for this database.
func (mysqlDialect) ChooseColumnType(types dialect.ColumnTypes) string { return types.MySQL }

func (mysqlDialect) AutoIncrement(*dialect.Field) string { return "AUTO_INCREMENT" }

// AutoIncrementLeadsIndex says that an AUTO_INCREMENT column has to be the first of some index.
func (mysqlDialect) AutoIncrementLeadsIndex() bool { return true }
func (mysqlDialect) DefaultSchema() string         { return "" }

// ColumnsQuery reports each column's data_type, with the fractional-seconds
// precision appended to a DATETIME, TIMESTAMP or TIME that has one
// ("datetime(6)"), so a DATETIME column and the DATETIME(6) a time.Time field
// declares compare as different types.
func (mysqlDialect) ColumnsQuery(table string) string {
	return `SELECT column_name AS name,
	CASE WHEN data_type IN ('datetime', 'timestamp', 'time') AND datetime_precision > 0
		THEN CONCAT(data_type, '(', datetime_precision, ')')
	WHEN numeric_precision IS NOT NULL AND column_type LIKE '% unsigned%' THEN CONCAT(data_type, ' unsigned')
	ELSE data_type END AS type
FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` ORDER BY ordinal_position`
}

// ComputedColumnsQuery lists the columns that are GENERATED ALWAYS AS an expression.
func (mysqlDialect) ComputedColumnsQuery(table string) string {
	return `SELECT column_name FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` AND generation_expression <> ''`
}

// ColumnsFullQuery yields the fixed five-column shape (name, type, notnull, dflt,
// pk) from information_schema, so the studio can introspect an existing MySQL
// database — including primary keys, which it needs to edit/delete rows — with no
// registered models. pk is the column's 1-based position in the PRIMARY key (0 if
// not part of it), read from key_column_usage.
func (d mysqlDialect) ColumnsFullQuery(table string) string {
	return `SELECT c.column_name AS name, c.column_type AS type,
	IF(c.is_nullable = 'NO', 1, 0) AS notnull, ` + d.columnDefault() + ` AS dflt,
	COALESCE(k.ordinal_position, 0) AS pk
FROM information_schema.columns c
LEFT JOIN information_schema.key_column_usage k
	ON k.table_schema = c.table_schema AND k.table_name = c.table_name
	AND k.column_name = c.column_name AND k.constraint_name = 'PRIMARY'
WHERE c.table_schema = DATABASE() AND c.table_name = ` + mysqlLit(table) + `
ORDER BY c.ordinal_position`
}

// columnDefault is the expression for the default of the column c describes, as
// MySQL reports it: a constant's value, or an expression's SQL. A server that
// reports SQL (SQLDefaults) writes a string in quotes with the backslash, the zero
// byte, the line break and the carriage return escaped by a backslash and the quote
// doubled, whatever sql_mode says, a binary string as x'…', and the current time
// as current_timestamp(). The backslash is spelled CHAR(92), since what it means in
// a literal depends on sql_mode. An escaped backslash and an escaped zero byte are
// held as a zero byte and a letter, which the server never writes, until the other
// escapes are undone. A binary string the server writes as text in quotes (without
// FullBinaryDefaults) is reported in hex as well, 0x…, from the bytes of that text.
func (d mysqlDialect) columnDefault() string {
	const col = "c.column_default"
	if !d.SQLDefaults {
		return col
	}
	char := func(code string) string { return "CHAR(" + code + " USING utf8mb4)" }
	heldBackslash, heldZero := char("0, 98"), char("0, 122")
	text := "SUBSTRING(" + col + ", 2, CHAR_LENGTH(" + col + ") - 2)"
	for _, r := range [][2]string{
		{char("92, 92"), heldBackslash}, {char("92, 48"), heldZero}, {"''''''", "''''"}, {char("92, 110"), char("10")}, {char("92, 114"), char("13")},
		{heldBackslash, char("92")}, {heldZero, char("0")},
	} {
		text = "REPLACE(" + text + ", " + r[0] + ", " + r[1] + ")"
	}
	binaryText := ""
	if !d.FullBinaryDefaults {
		binaryText = `WHEN c.data_type IN ('binary', 'varbinary') AND ` + col + ` LIKE '''_%''' THEN CONCAT('0x', UPPER(HEX(` + text + `)))
		`
	}
	return `CASE WHEN ` + col + ` = 'NULL' THEN NULL
		` + binaryText + `WHEN ` + col + ` LIKE '''%''' THEN ` + text + `
		WHEN ` + col + ` LIKE 'x''%''' THEN CONCAT('0x', UPPER(SUBSTRING(` + col + `, 3, CHAR_LENGTH(` + col + `) - 3)))
		WHEN ` + col + ` LIKE 'current_timestamp(%)' THEN REPLACE(UPPER(` + col + `), '()', '')
		ELSE ` + col + ` END`
}

// SQLDefaultsQuery lists the columns of table whose default columnDefault reads as SQL: an
// expression or, where the server reports SQL, whatever isn't a text. For any other column it
// is the value of a constant.
func (d mysqlDialect) SQLDefaultsQuery(table string) string {
	isSQL := "extra LIKE '%DEFAULT_GENERATED%'"
	if d.SQLDefaults {
		isSQL = "column_default NOT REGEXP '^''([^'']|'''')*''$'"
	}
	return `SELECT column_name FROM information_schema.columns
WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` AND ` + isSQL
}

// CatalogDefaultLossy reports whether dflt, the default columnDefault reads for a
// column of type typ, may not be all of it: a BINARY or VARBINARY column's
// constant, in hex, on a server without FullBinaryDefaults.
func (d mysqlDialect) CatalogDefaultLossy(typ, dflt string) bool {
	typ = strings.ToLower(typ)
	return !d.FullBinaryDefaults && (strings.HasPrefix(typ, "binary(") || strings.HasPrefix(typ, "varbinary(")) && strings.HasPrefix(dflt, "0x")
}

// ColumnDefaultsQuery reads the default of each of columns, binary strings, in
// hex: DEFAULT() of a column of the row a LEFT JOIN without a match makes, so it
// yields one row whether or not table holds any.
func (d mysqlDialect) ColumnDefaultsQuery(table string, columns []string) string {
	b := []byte("SELECT ")
	for i, c := range columns {
		if i > 0 {
			b = append(b, ", "...)
		}
		b = append(b, "CONCAT('0x', UPPER(HEX(DEFAULT(t."...)
		b = d.QuoteIdent(b, c)
		b = append(b, "))))"...)
	}
	b = append(b, " FROM (SELECT 1) AS one LEFT JOIN "...)
	b = d.QuoteIdent(b, table)
	return string(append(b, " AS t ON FALSE"...))
}

// AllColumnsFullQuery / ForeignKeysQuery return every table's columns / foreign
// keys for the connected database in one query each (schema-wide).
func (d mysqlDialect) AllColumnsFullQuery() string {
	return `SELECT c.table_name AS tbl, c.column_name AS name, c.column_type AS type,
	IF(c.is_nullable = 'NO', 1, 0) AS notnull, ` + d.columnDefault() + ` AS dflt,
	COALESCE(k.ordinal_position, 0) AS pk
FROM information_schema.columns c
LEFT JOIN information_schema.key_column_usage k
	ON k.table_schema = c.table_schema AND k.table_name = c.table_name
	AND k.column_name = c.column_name AND k.constraint_name = 'PRIMARY'
WHERE c.table_schema = DATABASE()
ORDER BY c.table_name, c.ordinal_position`
}
func (mysqlDialect) ForeignKeysQuery() string {
	return `SELECT k.table_name AS tbl, k.column_name AS from_col, k.referenced_table_name AS ref_table, k.referenced_column_name AS ref_col,
	r.delete_rule AS on_delete, r.update_rule AS on_update, k.constraint_name AS name
FROM information_schema.key_column_usage k
JOIN information_schema.referential_constraints r
	ON r.constraint_schema = k.constraint_schema AND r.constraint_name = k.constraint_name AND r.table_name = k.table_name
WHERE k.table_schema = DATABASE() AND k.referenced_table_name IS NOT NULL
ORDER BY k.table_name, k.constraint_name, k.ordinal_position`
}
func (mysqlDialect) IndexesQuery(table string) string {
	return "SELECT DISTINCT index_name AS name FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = " + mysqlLit(table)
}

// IndexDefinitionsQuery reads information_schema.statistics. MySQL has no
// partial indexes (pred is always NULL); a functional key part has a NULL
// column and its text in EXPRESSION, decoded by mysqlExpressionText. A UNIQUE
// constraint is an ordinary unique
// index here, so cons is 0. On a server without functional indexes there is no
// EXPRESSION column, and expr is always NULL. A FULLTEXT, SPATIAL or VECTOR index
// has options the catalog doesn't tell, such as a parser, and a NULL seq: it is of
// another kind than CREATE INDEX builds, a BTREE index, or a HASH index on a table
// whose engine builds those, such as MEMORY.
func (d mysqlDialect) IndexDefinitionsQuery(table string) string {
	expr := mysqlExpressionText("expression")
	if d.NoFunctionalIndexes {
		expr = "NULL"
	}
	return `SELECT index_name AS name, CASE WHEN index_type IN ('BTREE', 'HASH') THEN seq_in_index END AS seq, column_name AS col, ` + expr + ` AS expr,
	CASE WHEN non_unique = 0 THEN 1 ELSE 0 END AS uniq, 0 AS cons, NULL AS pred, NULL AS nulls,
	CASE WHEN collation = 'D' THEN 1 ELSE 0 END AS descending,
	CASE WHEN index_type IN ('BTREE', 'HASH') THEN CONCAT('(', sub_part, ')') END AS opts, NULL AS kind, NULL AS tail,
	CASE WHEN index_type NOT IN ('BTREE', 'HASH') THEN CONCAT(index_type, ' index type') END AS lost,
	NULL AS rules
FROM information_schema.statistics
WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` AND index_name <> 'PRIMARY'
ORDER BY index_name, seq_in_index`
}

// mysqlExpressionText is the SQL of the functional key part col holds:
// information_schema.STATISTICS.EXPRESSION reports it escaped as the body of a
// string literal, with a backslash before each backslash, quote, line feed and
// carriage return, whatever sql_mode says. The escapes are undone with the
// characters spelled CHAR(…), since what a backslash means in a literal depends
// on sql_mode, and an escaped backslash is held as a NUL, which an expression
// never holds, until the others are undone.
func mysqlExpressionText(col string) string {
	char := func(codes string) string { return "CHAR(" + codes + " USING utf8mb4)" }
	held := char("0")
	for _, r := range [][2]string{
		{char("92, 92"), held}, {char("92, 39"), "''''"}, {char("92, 34"), `'"'`},
		{char("92, 110"), char("10")}, {char("92, 114"), char("13")}, {held, char("92")},
	} {
		col = "REPLACE(" + col + ", " + r[0] + ", " + r[1] + ")"
	}
	return col
}

func (mysqlDialect) ForeignKeyColumnsQuery(table string) string {
	return `SELECT column_name AS col FROM information_schema.key_column_usage
WHERE table_schema = DATABASE() AND table_name = ` + mysqlLit(table) + ` AND referenced_table_name IS NOT NULL`
}
func (mysqlDialect) TablesQuery() string {
	return "SELECT table_name AS name FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE' ORDER BY table_name"
}

// mysqlTypes maps each Go storage class to its MySQL column type; text is a
// VARCHAR of the field's size up to 16383 characters, the most a utf8mb4 VARCHAR
// holds (65,535 bytes at 4 bytes a character), then MEDIUMTEXT up to 4194303
// characters (16 MiB of utf8mb4), and LONGTEXT beyond or without a limit.
// Bytes are a VARBINARY of the field's size up to 65532 bytes, the most a nullable
// column of a row and any column on MariaDB takes, then the BLOB that holds them, and a
// LONGBLOB without a size (BLOB holds only 64 KiB). Times are a DATETIME(6), which
// keeps microseconds where DATETIME rounds to the second.
var mysqlTypes = typeTable{sized: map[goclass.Class]sizedType{
	goclass.Text:  {name: "VARCHAR", max: 16383, larger: []sizeTier{{4194303, "MEDIUMTEXT"}}, unbounded: "LONGTEXT", dflt: 255},
	goclass.Bytes: {name: "VARBINARY", max: 65532, larger: []sizeTier{{65535, "BLOB"}, {16777215, "MEDIUMBLOB"}}, unbounded: "LONGBLOB"},
}, classes: [goclass.Count]string{
	goclass.Bool:      "TINYINT(1)",
	goclass.NarrowInt: "INT",
	goclass.WideInt:   "BIGINT",
	goclass.Float:     "DOUBLE",
	goclass.Bytes:     "LONGBLOB",
	goclass.Time:      "DATETIME(6)",
}}

// --- MSSQL ----------------------------------------------------------------

type mssqlDialect struct{}

func (mssqlDialect) Name() string { return "mssql" }
func (mssqlDialect) Features() dialect.Feature {
	return dialect.FeatOutput | dialect.FeatReturningOld | dialect.FeatMerge | dialect.FeatOffsetFetch |
		dialect.FeatIdentity | dialect.FeatIntersectExcept | dialect.FeatIntersectBindsTighter | dialect.FeatCTE |
		dialect.FeatUpdateFrom | dialect.FeatTransactionalDDL | dialect.FeatPartialIndex |
		dialect.FeatSnapshotIsolation | dialect.FeatFullJoin | dialect.FeatInsertDefaultValues |
		dialect.FeatNestedComment | dialect.FeatBracketQuote | dialect.FeatBatchSeparator |
		dialect.FeatAggregateInColumnType | dialect.FeatUniqueNullsNotDistinct | dialect.FeatCountBig |
		dialect.FeatRowLocking | dialect.FeatRowLockHint | dialect.FeatCompoundRowLock |
		dialect.FeatIdentityInsert
}

// SchemaRules says how the dialect writes schema statements.
func (mssqlDialect) SchemaRules() dialect.SchemaRules {
	return dialect.SchemaRules{
		CaseInsensitiveTableNames: true,
		DropIndexOnTable:          true,
		AlterUniqueConstraint:     true,
		ForeignKeySetDefault:      true,
	}
}
func (mssqlDialect) AppendPlaceholder(b []byte, n int) []byte {
	b = append(b, "@p"...)
	return strconv.AppendInt(b, int64(n), 10)
}
func (mssqlDialect) QuoteIdent(b []byte, ident string) []byte { return quoteWith(b, '[', ']', ident) }
func (mssqlDialect) ColumnType(f *dialect.Field) string       { return mssqlTypes.columnType(f) }

// ChooseColumnType returns the type of types for this database.
func (mssqlDialect) ChooseColumnType(types dialect.ColumnTypes) string { return types.SQLServer }

func (mssqlDialect) AutoIncrement(*dialect.Field) string { return "IDENTITY(1,1)" }
func (mssqlDialect) DefaultSchema() string               { return "dbo" }

// mssqlObject is the OBJECT_ID argument that resolves table, a one-part name in
// the default schema: QUOTENAME brackets it, so a dot, hyphen or space in the
// name is part of the name rather than a multi-part separator.
func mssqlObject(table string) string { return "QUOTENAME(N" + sqlLit(table) + ")" }

// ColumnsQuery reads the table an unqualified reference resolves to: the one in
// the login's default schema, else the one in dbo. The names are in upper case, as the
// server defines them: a database with a case-sensitive collation finds no others.
func (mssqlDialect) ColumnsQuery(table string) string {
	return `SELECT COLUMN_NAME AS name, DATA_TYPE AS type FROM INFORMATION_SCHEMA.COLUMNS
WHERE TABLE_NAME = ` + sqlLit(table) + ` AND TABLE_SCHEMA = OBJECT_SCHEMA_NAME(OBJECT_ID(` + mssqlObject(table) + `))
ORDER BY ORDINAL_POSITION`
}

// ComputedColumnsQuery lists the computed columns and one of type ROWVERSION, which the
// server writes itself too.
func (mssqlDialect) ComputedColumnsQuery(table string) string {
	return "SELECT name FROM sys.columns WHERE object_id = OBJECT_ID(" + mssqlObject(table) + ") AND (is_computed = 1 OR system_type_id = TYPE_ID('timestamp'))"
}
func (mssqlDialect) ColumnsFullQuery(table string) string {
	return mssqlColumnsFull("c.object_id = OBJECT_ID(" + mssqlObject(table) + ")")
}
func (mssqlDialect) AllColumnsFullQuery() string { return mssqlColumnsFull("") }

// mssqlColumnsFull builds the rich-column query from the sys.* catalog; with an
// empty objFilter it is the schema-wide form, otherwise scoped to one OBJECT_ID.
// PK position comes from the table's primary-key index; default from its default
// constraint. The type of a VARCHAR or CHAR column carries its length, as MySQL
// reports it: varchar(20), varchar(max).
func mssqlColumnsFull(objFilter string) string {
	sel := "c.name AS name, " + mssqlTypeName + " AS type, CASE WHEN c.is_nullable = 0 THEN 1 ELSE 0 END AS notnull, dc.definition AS dflt, COALESCE(ic.key_ordinal, 0) AS pk"
	where := "tab.is_ms_shipped = 0"
	order := "tab.name, c.column_id"
	if objFilter != "" {
		where = objFilter
		order = "c.column_id"
	} else {
		sel = "tab.name AS tbl, " + sel
	}
	return `SELECT ` + sel + `
FROM sys.columns c
JOIN sys.tables tab ON tab.object_id = c.object_id
JOIN sys.types ty ON ty.user_type_id = c.user_type_id
LEFT JOIN sys.default_constraints dc ON dc.object_id = c.default_object_id
LEFT JOIN sys.indexes i ON i.object_id = c.object_id AND i.is_primary_key = 1
LEFT JOIN sys.index_columns ic ON ic.object_id = c.object_id AND ic.index_id = i.index_id AND ic.column_id = c.column_id
WHERE ` + where + `
ORDER BY ` + order
}

// mssqlTypeName is the type of the column c, of type ty, for mssqlColumnsFull.
const mssqlTypeName = "CASE WHEN ty.name IN ('varchar', 'char') THEN ty.name + '(' + CASE c.max_length WHEN -1 THEN 'max' ELSE CAST(c.max_length AS varchar(5)) END + ')' ELSE ty.name END"

// ForeignKeysQuery leaves out a table whose name alone means one of another schema: the login's
// default schema comes first, then dbo.
func (mssqlDialect) ForeignKeysQuery() string {
	return `SELECT pt.name AS tbl, pc.name AS from_col, rt.name AS ref_table, rc.name AS ref_col,
	REPLACE(fk.delete_referential_action_desc, '_', ' ') AS on_delete, REPLACE(fk.update_referential_action_desc, '_', ' ') AS on_update, fk.name AS name
FROM sys.foreign_key_columns fkc
JOIN sys.foreign_keys fk ON fk.object_id = fkc.constraint_object_id
JOIN sys.tables pt ON pt.object_id = fkc.parent_object_id
JOIN sys.columns pc ON pc.object_id = fkc.parent_object_id AND pc.column_id = fkc.parent_column_id
JOIN sys.tables rt ON rt.object_id = fkc.referenced_object_id
JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
WHERE pt.object_id = COALESCE(OBJECT_ID(QUOTENAME(pt.name)), pt.object_id)
ORDER BY pt.name, fk.name, fkc.constraint_column_id`
}

// LockTableSQL reads one row under an exclusive table lock held to the end of
// the transaction (TABLOCKX, HOLDLOCK), whatever the mode: the exclusive lock
// covers both. TOP (1) takes the lock without scanning the table; TOP (0) would
// be answered without touching it and take no lock.
func (d mssqlDialect) LockTableSQL(table string, _ dialect.LockMode) string {
	return "SELECT TOP (1) 1 FROM " + string(d.QuoteIdent(nil, table)) + " WITH (TABLOCKX, HOLDLOCK)"
}

func (mssqlDialect) IndexesQuery(table string) string {
	return "SELECT name FROM sys.indexes WHERE object_id = OBJECT_ID(" + mssqlObject(table) + ") AND name IS NOT NULL"
}

// IndexDefinitionsQuery reads sys.indexes / sys.index_columns (key columns only,
// INCLUDE columns told in tail); a filtered index carries its filter_definition.
// The partitioning column of a rowstore index that doesn't name it is listed with
// ordinal 0 and is no key column. An index of another type than the clustered and
// nonclustered rowstore indexes CREATE INDEX builds has a NULL seq. An XML, spatial
// or columnstore index has no key columns: each of its columns has ordinal 0 (and a
// columnstore index's is flagged as included), and is listed in column order.
// STRING_AGG came with SQL Server 2017, so the INCLUDE columns are joined with FOR
// XML.
func (mssqlDialect) IndexDefinitionsQuery(table string) string {
	return `SELECT i.name AS name, CASE WHEN i.type IN (1, 2) THEN ic.key_ordinal END AS seq, c.name AS col, CAST(NULL AS NVARCHAR(1)) AS expr,
	CAST(i.is_unique AS INT) AS uniq, CAST(i.is_unique_constraint AS INT) AS cons, i.filter_definition AS pred, CAST(NULL AS INT) AS nulls,
	CAST(ic.is_descending_key AS INT) AS descending,
	CAST(NULL AS NVARCHAR(1)) AS opts, CASE WHEN i.type = 1 THEN 'CLUSTERED' END AS kind,
	CASE WHEN i.type IN (1, 2) THEN 'INCLUDE (' + STUFF((SELECT ', ' + QUOTENAME(n.name) FROM sys.index_columns x
		JOIN sys.columns n ON n.object_id = x.object_id AND n.column_id = x.column_id
		WHERE x.object_id = i.object_id AND x.index_id = i.index_id AND x.is_included_column = 1
		ORDER BY x.index_column_id FOR XML PATH(''), TYPE).value('.', 'NVARCHAR(MAX)'), 1, 2, '') + ')' END AS tail,
	NULLIF(STUFF(
		CASE WHEN i.type NOT IN (1, 2) THEN ', ' + LOWER(i.type_desc) + ' index type' ELSE '' END +
		CASE WHEN i.ignore_dup_key = 1 THEN ', IGNORE_DUP_KEY option' ELSE '' END +
		CASE WHEN i.fill_factor NOT IN (0, 100) THEN ', fill factor' ELSE '' END +
		CASE WHEN EXISTS (SELECT 1 FROM sys.partitions p WHERE p.object_id = i.object_id AND p.index_id = i.index_id AND p.data_compression > 0) THEN ', data compression' ELSE '' END +
		CASE WHEN EXISTS (SELECT 1 FROM sys.data_spaces s WHERE s.data_space_id = i.data_space_id AND s.is_default = 0) THEN ', filegroup or partition scheme' ELSE '' END,
	1, 2, ''), '') AS lost, CAST(NULL AS NVARCHAR(1)) AS rules
FROM sys.indexes i
JOIN sys.index_columns ic ON ic.object_id = i.object_id AND ic.index_id = i.index_id
	AND (ic.key_ordinal > 0 OR i.type NOT IN (1, 2))
JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
WHERE i.object_id = OBJECT_ID(` + mssqlObject(table) + `) AND i.is_primary_key = 0 AND i.name IS NOT NULL
ORDER BY i.name, ic.key_ordinal, ic.index_column_id`
}
func (mssqlDialect) ForeignKeyColumnsQuery(table string) string {
	return `SELECT c.name AS col
FROM sys.foreign_key_columns fkc
JOIN sys.columns c ON c.object_id = fkc.parent_object_id AND c.column_id = fkc.parent_column_id
WHERE fkc.parent_object_id = OBJECT_ID(` + mssqlObject(table) + `)`
}
func (mssqlDialect) TablesQuery() string {
	return "SELECT name FROM sys.tables ORDER BY name"
}

// mssqlTypes maps each Go storage class to its SQL Server column type; text is
// an NVARCHAR of the field's size up to 4000 characters, the most NVARCHAR(n)
// takes, and NVARCHAR(MAX) beyond or without a limit. Bytes are a VARBINARY of the
// field's size up to 8000 bytes, and VARBINARY(MAX) beyond, without a limit or without a
// size.
var mssqlTypes = typeTable{sized: map[goclass.Class]sizedType{
	goclass.Text:  {name: "NVARCHAR", max: 4000, unbounded: "NVARCHAR(MAX)", dflt: 255},
	goclass.Bytes: {name: "VARBINARY", max: 8000, unbounded: "VARBINARY(MAX)"},
}, classes: [goclass.Count]string{
	goclass.Bool:      "BIT",
	goclass.NarrowInt: "INT",
	goclass.WideInt:   "BIGINT",
	goclass.Float:     "FLOAT",
	goclass.Bytes:     "VARBINARY(MAX)",
	goclass.Time:      "DATETIME2",
}}

// --- Table rename (dialect.TableRenamer) ----------------------------------

// RenameTableSQL renders ALTER TABLE … RENAME TO; SQLite rewrites references to
// the table in other tables' foreign keys, triggers and views, and moves its
// sqlite_sequence row with it.
func (d sqliteDialect) RenameTableSQL(from, to string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, from)) + " RENAME TO " + string(d.QuoteIdent(nil, to))
}

// RenameTableSQL renders ALTER TABLE … RENAME TO; foreign keys and owned
// sequences are bound by object id, so they follow the rename.
func (d postgresDialect) RenameTableSQL(from, to string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, from)) + " RENAME TO " + string(d.QuoteIdent(nil, to))
}

// RenameTableSQL renders ALTER TABLE … RENAME TO; InnoDB re-points foreign keys
// in other tables that reference the renamed table and keeps its AUTO_INCREMENT
// counter.
func (d mysqlDialect) RenameTableSQL(from, to string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, from)) + " RENAME TO " + string(d.QuoteIdent(nil, to))
}

// RenameTableSQL renders sp_rename. Its first argument is an object name (so it
// is bracket-quoted inside the literal); its second is the bare new name, which
// sp_rename takes verbatim — quoting it would make the brackets part of the name.
// Foreign keys and the IDENTITY seed are bound by object id and follow the rename.
func (d mssqlDialect) RenameTableSQL(from, to string) string {
	return "EXEC sp_rename N" + sqlLit(string(d.QuoteIdent(nil, from))) + ", N" + sqlLit(to)
}

// --- Write locks for adoption ----------------------------------------------

// LockDatabaseSQL runs an incremental vacuum of at most one page: a write that
// reads and changes no table, so it fires no trigger or foreign key action, yet
// takes the database write lock at once (a deferred transaction otherwise starts
// as a reader and fails with SQLITE_BUSY when it later tries to write while
// another writer holds the lock). Without auto_vacuum=INCREMENTAL it frees nothing.
func (sqliteDialect) LockDatabaseSQL() string { return "PRAGMA main.incremental_vacuum(1)" }

// SchemaTablesQuery lists the tables of the login's default schema only;
// TablesQuery lists the tables of every schema.
func (mssqlDialect) SchemaTablesQuery() string {
	return "SELECT name FROM sys.tables WHERE schema_id = SCHEMA_ID() ORDER BY name"
}

// FillDefaultSQL returns WITH VALUES: ALTER TABLE … ADD c type DEFAULT v leaves NULL in the
// rows that exist when c can be NULL.
func (mssqlDialect) FillDefaultSQL() string { return "WITH VALUES" }

// --- Savepoints (dialect.Savepointer) ---------------------------------------

// SavepointSQL renders T-SQL's SAVE TRANSACTION, which takes the place of
// SAVEPOINT.
func (mssqlDialect) SavepointSQL(name string) string { return "SAVE TRANSACTION " + name }

// RollbackToSavepointSQL renders ROLLBACK TRANSACTION to the named savepoint.
func (mssqlDialect) RollbackToSavepointSQL(name string) string {
	return "ROLLBACK TRANSACTION " + name
}

// ReleaseSavepointSQL returns "": T-SQL has no RELEASE, and a savepoint lasts
// until its transaction ends.
func (mssqlDialect) ReleaseSavepointSQL(string) string { return "" }

// --- Column type changes (dialect.ColumnTypeAlterer) -------------------------

// AlterColumnTypeSQL renders ALTER TABLE … ALTER COLUMN … TYPE.
func (d postgresDialect) AlterColumnTypeSQL(table, column, newType string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " ALTER COLUMN " + string(d.QuoteIdent(nil, column)) + " TYPE " + newType
}

// AlterColumnTypeSQL renders ALTER TABLE … MODIFY COLUMN.
func (d mysqlDialect) AlterColumnTypeSQL(table, column, newType string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " MODIFY COLUMN " + string(d.QuoteIdent(nil, column)) + " " + newType
}

// AlterColumnTypeSQL renders ALTER TABLE … ALTER COLUMN.
func (d mssqlDialect) AlterColumnTypeSQL(table, column, newType string) string {
	return "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " ALTER COLUMN " + string(d.QuoteIdent(nil, column)) + " " + newType
}
