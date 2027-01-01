package sqlgen

import (
	"database/sql"
	"regexp"
	"strings"
)

// Changing the type of a live column: the statement has to repeat whatever else of
// the column's definition it would otherwise reset. Each dialect with such a statement
// has two methods for that. RetypeQuery returns a query for one row of text, what its
// catalog says about the column, and RetypeSQL takes that row and returns the statement
// that changes the column's type alone, without a semicolon at its end, and the one that
// changes it back, "" when the row doesn't hold the whole type. ok is false when the row
// doesn't describe the column.

// RetypeQuery asks for the column's collation, when it isn't the default of its type, and,
// unless the column is generated, for the category of its type and its default.
func (postgresDialect) RetypeQuery(table, column string) string {
	return `SELECT CASE WHEN a.attcollation <> t.typcollation THEN quote_ident(n.nspname) || '.' || quote_ident(c.collname) END,
	CASE a.attgenerated WHEN '' THEN t.typcategory::text END, CASE a.attgenerated WHEN '' THEN pg_get_expr(ad.adbin, ad.adrelid) END
FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid
LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
LEFT JOIN pg_collation c ON c.oid = a.attcollation LEFT JOIN pg_namespace n ON n.oid = c.collnamespace
WHERE a.attrelid = to_regclass(quote_ident(` + pgLit(table) + `)) AND lower(a.attname) = lower(` + pgLit(column) + `)
ORDER BY a.attname <> ` + pgLit(column) + ` LIMIT 1`
}

// RetypeSQL renders ALTER COLUMN … TYPE, which resets the collation alone. A serial
// type, which only CREATE TABLE and ADD COLUMN know, is the integer type it stands for:
// the column keeps its sequence. Where the server doesn't convert the old type to the new one
// by itself, a USING does, and the default is converted with it.
func (d postgresDialect) RetypeSQL(table, column, newType string, live []sql.NullString) (stmt, undo string, ok bool) {
	if len(live) != 3 {
		return "", "", false
	}
	switch strings.ToUpper(newType) {
	case "BIGSERIAL":
		newType = "BIGINT"
	case "SERIAL":
		newType = "INTEGER"
	case "SMALLSERIAL":
		newType = "SMALLINT"
	}
	stmt = d.AlterColumnTypeSQL(table, column, newType+keptCollation(newType, live[0].String))
	convert := postgresConversion(live[1].String, newType)
	if convert == nil {
		return stmt, "", true
	}
	name := string(d.QuoteIdent(nil, column))
	stmt += " USING " + convert(name)
	if live[2].Valid {
		alter := "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " "
		of := "ALTER COLUMN " + name
		stmt = alter + of + " DROP DEFAULT, " + strings.TrimPrefix(stmt, alter) + ", " + of + " SET DEFAULT " + convert("("+live[2].String+")")
	}
	return stmt, "", true
}

// postgresConversion returns what makes a value of newType of an expression whose type has the
// category given (pg_type.typcategory), or nil where the server converts it by itself: text to
// another type than text, a number to a boolean, and a boolean to a number.
func postgresConversion(category, newType string) func(expr string) string {
	to := baseType(newType)
	boolean := to == "boolean" || to == "bool"
	switch {
	case category == "S" && !textTypes[to] && to != "citext":
		return func(expr string) string { return expr + "::" + newType }
	case category == "N" && boolean:
		return func(expr string) string { return expr + " <> 0" }
	case category == "B" && !boolean && !textTypes[to] && to != "citext":
		return func(expr string) string { return expr + "::integer" }
	}
	return nil
}

// RetypeQuery asks for whether the column is NULL and SPARSE, its collation, when it
// isn't the database's, and the name and the expression of its default constraint.
func (mssqlDialect) RetypeQuery(table, column string) string {
	return `SELECT CASE WHEN c.is_sparse = 1 THEN ' SPARSE' ELSE '' END + CASE WHEN c.is_nullable = 1 THEN ' NULL' ELSE ' NOT NULL' END,
	CASE WHEN c.collation_name <> CONVERT(sysname, DATABASEPROPERTYEX(DB_NAME(), 'Collation')) THEN c.collation_name END, dc.name, dc.definition
FROM sys.columns c LEFT JOIN sys.default_constraints dc ON dc.object_id = c.default_object_id
WHERE c.object_id = OBJECT_ID(` + mssqlObject(table) + `) AND c.name = ` + mssqlDialect{}.QuoteStringLiteral(column)
}

// RetypeSQL renders ALTER COLUMN with the column's nullability and collation, which the
// statement resets. The server refuses it for a column with a default, a constraint of its
// own, so that is dropped before and added again after.
func (d mssqlDialect) RetypeSQL(table, column, newType string, live []sql.NullString) (stmt, undo string, ok bool) {
	if len(live) != 4 {
		return "", "", false
	}
	null, collation, constraint, dflt := live[0].String, live[1].String, live[2], live[3].String
	stmt = d.AlterColumnTypeSQL(table, column, newType+keptCollation(newType, collation)+null)
	if !constraint.Valid {
		return stmt, "", true
	}
	alter, name := "ALTER TABLE "+string(d.QuoteIdent(nil, table)), string(d.QuoteIdent(nil, constraint.String))
	return alter + " DROP CONSTRAINT " + name + "; " + stmt + "; " +
		alter + " ADD CONSTRAINT " + name + " DEFAULT " + dflt + " FOR " + string(d.QuoteIdent(nil, column)), "", true
}

// ConstrainedColumnsQuery lists the columns of table that have a default or a CHECK of their
// own.
func (d mssqlDialect) ConstrainedColumnsQuery(table string) string {
	return "SELECT COL_NAME(parent_object_id, parent_column_id) FROM sys.default_constraints WHERE parent_object_id = OBJECT_ID(" + mssqlObject(table) +
		") UNION SELECT COL_NAME(parent_object_id, parent_column_id) FROM sys.check_constraints WHERE parent_column_id > 0 AND parent_object_id = OBJECT_ID(" + mssqlObject(table) + ")"
}

// DropColumnConstraintsSQL returns the statement that drops the default and the CHECKs of
// column, constraints without which the server refuses to drop the column. The names the
// server gave them are others in every database, so the statement looks them up.
func (d mssqlDialect) DropColumnConstraintsSQL(table, column string) string {
	drop := "ALTER TABLE " + string(d.QuoteIdent(nil, table)) + " DROP CONSTRAINT "
	from := func(view string) string {
		return "SELECT name FROM sys." + view + " WHERE parent_object_id = OBJECT_ID(" + mssqlObject(table) +
			") AND COL_NAME(parent_object_id, parent_column_id) = " + d.QuoteStringLiteral(column)
	}
	return "EXEC (" + d.QuoteStringLiteral("DECLARE @drop NVARCHAR(MAX) = N''; SELECT @drop += "+d.QuoteStringLiteral(drop)+
		" + QUOTENAME(name) + N'; ' FROM ("+from("default_constraints")+" UNION ALL "+from("check_constraints")+") c; EXEC (@drop)") + ")"
}

// keptCollation returns the COLLATE clause that keeps collation for a column whose type
// becomes newType: none for a type without a collation or one that names its own.
func keptCollation(newType, collation string) string {
	if collation == "" || !textTypes[baseType(newType)] || hasWord(newType, "COLLATE") {
		return ""
	}
	return " COLLATE " + collation
}

// baseType is typeName without a character set and a collation, which a declared type may
// have behind its name.
func baseType(t string) string {
	n := typeName(t)
	for _, clause := range []string{" character set ", " charset ", " collate "} {
		n, _, _ = strings.Cut(n, clause)
	}
	return strings.TrimSpace(n)
}

// textTypes are the types with a collation on Postgres, MySQL and SQL Server, by name.
var textTypes = map[string]bool{
	"char": true, "character": true, "varchar": true, "character varying": true, "char varying": true, "text": true,
	"nchar": true, "nvarchar": true, "ntext": true, "tinytext": true, "mediumtext": true, "longtext": true, "enum": true, "set": true,
}

// hasWord reports whether the column type t, as a tag declares it, has the word w.
func hasWord(t, w string) bool {
	for f := range strings.FieldsSeq(t) {
		if strings.EqualFold(f, w) {
			return true
		}
	}
	return false
}

// RetypeQuery asks for the statement that created the table, the one place where the
// server gives a column's whole definition as it reads it.
func (d mysqlDialect) RetypeQuery(table, _ string) string {
	return "SHOW CREATE TABLE " + string(d.QuoteIdent(nil, table))
}

// RetypeSQL renders MODIFY COLUMN, which replaces the column's definition, with the live
// one and newType in the place of its type. The live character set and collation stay when
// both types have one, a CURRENT_TIMESTAMP gets the precision of the new type, and the
// default of a type that takes none but an expression becomes one.
func (d mysqlDialect) RetypeSQL(table, column, newType string, live []sql.NullString) (stmt, undo string, ok bool) {
	if len(live) < 2 {
		return "", "", false
	}
	def, ok := columnDefinition(live[1].String, column)
	if !ok {
		return "", "", false
	}
	return d.AlterColumnTypeSQL(table, column, newType+retypedAttributes(def, newType)), d.AlterColumnTypeSQL(table, column, def), true
}

// columnDefinition returns the definition of column in the CREATE TABLE statement create,
// as SHOW CREATE TABLE writes it: what follows the column's name.
func columnDefinition(create, column string) (def string, ok bool) {
	toks := definitionTokens(create)
	// The columns begin after the first parenthesis, which the table's name can't hold as
	// a token of its own.
	for i, t := range toks {
		if strings.HasPrefix(t, "(") {
			toks = definitionTokens(t[1 : len(t)-1])
			break
		}
		if i == len(toks)-1 {
			return "", false
		}
	}
	start := 0
	for i := 0; i <= len(toks); i++ {
		if i < len(toks) && toks[i] != "," {
			continue
		}
		item := toks[start:i]
		start = i + 1
		if len(item) > 1 && strings.EqualFold(unquoteName(item[0]), column) && (item[0][0] == '`' || item[0][0] == '"') {
			return strings.Join(item[1:], " "), true
		}
	}
	return "", false
}

// unquoteName returns the name a quoted identifier stands for.
func unquoteName(q string) string {
	if len(q) < 2 || q[0] != '`' && q[0] != '"' {
		return q
	}
	quote := q[:1]
	return strings.ReplaceAll(q[1:len(q)-1], quote+quote, quote)
}

// definitionTokens splits s, a part of a statement SHOW CREATE TABLE returned, at its
// spaces and commas. A quoted text, a comment and a parenthesis with all it holds belong to
// the token they are in, a parenthesis to the word before it when nothing is between them,
// and a comma is a token.
func definitionTokens(s string) []string {
	var toks []string
	start := -1
	end := func(i int) {
		if start >= 0 {
			toks = append(toks, s[start:i])
			start = -1
		}
	}
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ', '\n', '\r', '\t':
			end(i)
			i++
			continue
		case ',':
			end(i)
			toks = append(toks, ",")
			i++
			continue
		}
		if start < 0 {
			start = i
		}
		i = skipGroup(s, i)
	}
	end(len(s))
	return toks
}

// skipGroup returns the index after the quoted text, the comment, the parenthesis or the
// single character at s[i], or len(s) when it doesn't end.
func skipGroup(s string, i int) int {
	switch c := s[i]; {
	case c == '\'' || c == '"' || c == '`':
		for i++; i < len(s); i++ {
			switch {
			case s[i] == '\\' && c != '`':
				i++
			case s[i] == c && i+1 < len(s) && s[i+1] == c:
				i++
			case s[i] == c:
				return i + 1
			}
		}
	case strings.HasPrefix(s[i:], "/*"):
		if n := strings.Index(s[i:], "*/"); n >= 0 {
			return i + n + 2
		}
	case c == '(':
		for i++; i < len(s); {
			if s[i] == ')' {
				return i + 1
			}
			i = skipGroup(s, i)
		}
	default:
		return i + 1
	}
	return len(s)
}

var (
	// currentTimestamp is a CURRENT_TIMESTAMP, as a default or after ON UPDATE.
	currentTimestamp = regexp.MustCompile(`(?i)^current_timestamp(\(\d*\))?$`)
	// expressionDefault are the types whose default has to be an expression.
	expressionDefault = map[string]bool{
		"tinytext": true, "text": true, "mediumtext": true, "longtext": true,
		"tinyblob": true, "blob": true, "mediumblob": true, "longblob": true, "json": true,
	}
)

// retypedAttributes returns what follows the type in def, a column's definition, for the
// column with the type newType: a space and the attributes, or "".
func retypedAttributes(def, newType string) string {
	toks := definitionTokens(def)
	next := func(i int, word string) bool { return i < len(toks) && strings.EqualFold(toks[i], word) }
	name := baseType(newType)
	keepsText := textTypes[name] && !hasWord(newType, "SET") && !hasWord(newType, "CHARSET") && !hasWord(newType, "COLLATE")
	var out []string
	for i := 1; i < len(toks); i++ { // the first is the type
		t := toks[i]
		switch {
		case next(i, "unsigned"), next(i, "zerofill"):
			continue
		case next(i, "CHARACTER") && next(i+1, "SET") && i+2 < len(toks):
			if keepsText {
				out = append(out, toks[i:i+3]...)
			}
			i += 2
			continue
		case next(i, "COLLATE") && i+1 < len(toks):
			if keepsText {
				out = append(out, toks[i:i+2]...)
			}
			i++
			continue
		case next(i, "COMMENT") && i+1 < len(toks):
			out = append(out, toks[i:i+2]...)
			i++
			continue
		case currentTimestamp.MatchString(t) && (name == "datetime" || name == "timestamp"):
			t = "CURRENT_TIMESTAMP" + fractionOf(newType)
		case next(i-1, "DEFAULT") && expressionDefault[name] && !strings.HasPrefix(t, "(") && !strings.EqualFold(t, "NULL"):
			t = "(" + t + ")"
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return ""
	}
	return " " + strings.Join(out, " ")
}

// fractionOf returns the precision of the temporal type t in parentheses, or "" for none
// or 0.
func fractionOf(t string) string {
	i, j := strings.IndexByte(t, '('), strings.IndexByte(t, ')')
	if i < 0 || j < i || strings.TrimSpace(t[i+1:j]) == "0" {
		return ""
	}
	return "(" + strings.TrimSpace(t[i+1:j]) + ")"
}
