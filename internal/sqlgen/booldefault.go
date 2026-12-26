package sqlgen

import "strings"

// --- Defaults of boolean fields ----------------------------------------------

// truthValue is a spelling of true or false in the default of a boolean field.
type truthValue struct {
	yes    bool
	digit  bool // 1 or 0
	letter bool // t or f
	quoted bool
}

// readTruth reads v as true, t, 1, false, f or 0, in any case and with or without quotes.
func readTruth(v string) (t truthValue, ok bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if n := len(v); n > 2 && v[0] == '\'' && v[n-1] == '\'' {
		v, t.quoted = v[1:n-1], true
	}
	switch v {
	case "true", "t", "1":
		t.yes = true
	case "false", "f", "0":
	default:
		return t, false
	}
	t.digit, t.letter = v == "1" || v == "0", v == "t" || v == "f"
	return t, true
}

// digitSQL returns the value as 1 or 0.
func (t truthValue) digitSQL() string {
	if t.yes {
		return "1"
	}
	return "0"
}

// numberTypes are the first words of the types that hold a truth value as a number.
var numberTypes = map[string]bool{
	"bit": true, "bool": true, "boolean": true, "tinyint": true, "smallint": true, "mediumint": true,
	"int": true, "integer": true, "bigint": true, "int2": true, "int4": true, "int8": true,
	"numeric": true, "decimal": true, "real": true, "float": true, "double": true,
}

// firstWord returns the first word of columnType in lower case, without a size.
func firstWord(columnType string) string {
	name, _, _ := strings.Cut(typeName(columnType), " ")
	return name
}

// The methods BoolDefaultSQL return the SQL of v, the default of a boolean field whose
// column is a columnType. It is v itself where the server takes it and stores the value it
// says, or where v spells no truth value.

// BoolDefaultSQL: SQLite takes any word, and stores t, 'true' and the like as text also in a
// column of numbers.
func (sqliteDialect) BoolDefaultSQL(columnType, v string) string {
	t, ok := readTruth(v)
	if !ok || !numberTypes[firstWord(columnType)] || t.digit || !t.quoted && !t.letter {
		return v
	}
	return t.digitSQL()
}

// BoolDefaultSQL: a BOOLEAN takes the words, and every spelling in quotes, but no number.
func (postgresDialect) BoolDefaultSQL(columnType, v string) string {
	t, ok := readTruth(v)
	name := firstWord(columnType)
	switch {
	case !ok:
		return v
	case name != "bool" && name != "boolean" && numberTypes[name]:
		if t.digit {
			return v
		}
		return t.digitSQL()
	case t.quoted, !t.letter && (!t.digit || !numberTypes[name]):
		return v
	case t.yes:
		return "true"
	}
	return "false"
}

// BoolDefaultSQL: TRUE and FALSE are numbers, and a number takes no word in quotes. A BIT
// takes nothing in quotes.
func (mysqlDialect) BoolDefaultSQL(columnType, v string) string {
	t, ok := readTruth(v)
	name := firstWord(columnType)
	switch {
	case !ok, t.quoted && !numberTypes[name], t.digit && (!t.quoted || name != "bit"), !t.quoted && !t.letter:
		return v
	}
	return t.digitSQL()
}

// BoolDefaultSQL: a word without quotes is the name of a column. A BIT converts 'true' and
// 'false', but 't' only fails when a row is inserted, as every word does in a number.
func (mssqlDialect) BoolDefaultSQL(columnType, v string) string {
	t, ok := readTruth(v)
	name := firstWord(columnType)
	if !ok || t.digit || t.quoted && (!numberTypes[name] || name == "bit" && !t.letter) {
		return v
	}
	return t.digitSQL()
}
