package gen

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
)

// liveDefault is the default of a column as the catalog has it.
type liveDefault struct {
	text  string
	value bool // text is the value of a constant, and no SQL
}

// liveDefaults returns the defaults in info, the columns of table, by column. NULL is none.
func liveDefaults(ctx context.Context, sess liteorm.Session, table string, info map[string]orm.ColumnInfo) (map[string]liveDefault, error) {
	d, values := sess.Dialect().(interface{ SQLDefaultsQuery(table string) string })
	out := map[string]liveDefault{}
	for name, c := range info {
		if c.Default != nil && (values || !isNull(*c.Default)) {
			out[name] = liveDefault{*c.Default, values}
		}
	}
	if !values || len(out) == 0 {
		return out, nil
	}
	rows, err := sess.Query(ctx, d.SQLDefaultsQuery(table))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if def, ok := out[name]; ok {
			if out[name] = (liveDefault{text: def.text}); isNull(def.text) {
				delete(out, name)
			}
		}
	}
	return out, rows.Err()
}

func isNull(sql string) bool { return strings.EqualFold(strings.Trim(sql, "() "), "null") }

var (
	wholeNumber   = regexp.MustCompile(`^(0|-?[1-9]\d{0,17})$`) // the text form of a number, which every type holds
	integerNumber = regexp.MustCompile(`^-?\d+$`)
	decimalNumber = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	floatNumber   = regexp.MustCompile(`^-?(\d+(\.\d*)?|\.\d+)([eE][-+]?\d+)?$`)
	quotedText    = regexp.MustCompile(`(?s)^(N?)'((?:[^']|'')*)'$`)
	castSuffix    = regexp.MustCompile(`::([\pL\pN_ ."\[\]]+)$`)
)

// defaultCasts are the types to which Postgres casts a constant of a default whatever the type
// of the column, by whether they hold whole numbers alone.
var defaultCasts = map[string]bool{"smallint": true, "integer": true, "bigint": true, "numeric": false, "text": false, "varchar": false}

// constant returns the value of def, the default of a column of the type sqlType on d, without
// the parentheses, the quotes and the casts around it, and whether it was in quotes. ok is
// false for what isn't a literal; an expression without quotes may be returned as it is.
func (def liveDefault) constant(d describer, sqlType string) (v string, quoted, ok bool) {
	if def.value {
		return def.text, true, true
	}
	v = strings.TrimSpace(def.text)
	own, whole := parenGroup.ReplaceAllString(sqlType, ""), false
	for {
		if inner, found := strings.CutPrefix(v, "("); found && strings.HasSuffix(inner, ")") {
			v = strings.TrimSpace(strings.TrimSuffix(inner, ")"))
			continue
		}
		m := castSuffix.FindStringSubmatch(v)
		if m == nil {
			break
		}
		to := d.SpellType(m[1])
		if to == "bpchar" && own == "char" { // as Postgres calls it in a cast
			to = own
		}
		integer, known := defaultCasts[to]
		if !known && to != own {
			return "", false, false
		}
		whole = whole || integer
		v = strings.TrimSuffix(v, m[0])
	}
	if m := quotedText.FindStringSubmatch(v); m != nil {
		v, quoted = strings.ReplaceAll(m[2], "''", "'"), true
		if m[1] == "" && nationalLiterals(d) && !ascii(v) {
			return "", false, false // the code page of the database decides what it is
		}
	}
	return v, quoted, !whole || integerNumber.MatchString(v)
}

// nationalLiterals reports whether a string literal on d is N'…', without which the server
// reads it in the code page of the database.
func nationalLiterals(d describer) bool {
	dd, ok := d.(dialect.Dialect)
	return ok && strings.HasPrefix(sqlgen.StringLiteral(dd, "é"), "N")
}

func ascii(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
}

// defaultOption returns the value of the option default: by which a new table has the default
// def too, for f's field on a column of the type sqlType on d. ok is false when it isn't a
// plain number, a boolean or a text that a tag of either kind holds.
func defaultOption(d describer, f Field, sqlType string, def liveDefault) (value string, ok bool) {
	v, quoted, ok := def.constant(d, sqlType)
	if !ok {
		return "", false
	}
	switch strings.TrimPrefix(f.GoType, "*") {
	case "int64", "uint64":
		return v, integerNumber.MatchString(v)
	case "float64":
		return v, floatNumber.MatchString(v)
	case "bool":
		switch strings.ToLower(v) {
		case "1", "b'1'":
			return "true", true
		case "0", "b'0'":
			return "false", true
		case "true", "false":
			return strings.ToLower(v), !quoted // SQLite keeps the word in quotes as a text
		}
		return "", false
	case "string":
		exact := strings.HasPrefix(sqlType, "numeric") || strings.HasPrefix(sqlType, "decimal")
		if !quoted && !wholeNumber.MatchString(v) && (!exact || !decimalNumber.MatchString(v)) {
			return "", false
		}
		return textOption(d, v)
	}
	return "", false
}

// textOption returns the value of the option default: for the text v on d: v itself, or a
// literal where v would read as SQL or lose a space.
func textOption(d describer, v string) (value string, ok bool) {
	if !utf8.ValidString(v) || strings.ContainsAny(v, `,\`) || strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", false
	}
	if v != "" && v[0] != '\'' && strings.TrimSpace(v) == v && !strings.ContainsAny(v, "()") && !strings.EqualFold(v, "null") {
		return v, true
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'", ascii(v) || !nationalLiterals(d)
}
