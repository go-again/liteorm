package sqlite

import (
	"fmt"
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlerr"
)

// violationOf reads what the message of an error with the extended result code code says
// about the constraint. SQLite writes names without quotes, so one that has a dot, or a
// comma beside other columns, is left out. The message for a foreign key has no names.
func violationOf(code int, msg string) liteorm.Violation {
	msg = strings.TrimSuffix(msg, fmt.Sprintf(" (%d)", code)) // the driver's
	names := func(kind string) string {
		_, names, _ := strings.Cut(msg, kind+" constraint failed: ")
		return names
	}
	switch code {
	case sqliteConstraintUnique, sqliteConstraintPrimaryKey, sqliteConstraintRowid:
		return uniqueViolation(names("UNIQUE"))
	case sqliteConstraintNotNull:
		if table, column := sqlerr.Qualified(names("NOT NULL"), 2); table != "" {
			return liteorm.Violation{Table: table, Columns: []string{column}}
		}
	case sqliteConstraintCheck:
		// The message has the expression of a constraint without a name.
		if name := names("CHECK"); isWord(name) {
			return liteorm.Violation{Constraint: name}
		}
	}
	return liteorm.Violation{}
}

// uniqueViolation reads the list of columns that the message for a UNIQUE constraint or a
// primary key has, or the name of an index on an expression.
func uniqueViolation(names string) liteorm.Violation {
	if index, ok := sqlerr.Between(names, "index '", "'"); ok {
		name := strings.ReplaceAll(index, "''", "'")
		if strings.Count(index, "'") != 2*strings.Count(name, "'") {
			return liteorm.Violation{}
		}
		return liteorm.Violation{Constraint: name}
	}
	var v liteorm.Violation
	for part := range strings.SplitSeq(names, ", ") {
		table, column := sqlerr.Qualified(part, 2)
		if table == "" || v.Table != "" && table != v.Table {
			return liteorm.Violation{}
		}
		v.Table = table
		v.Columns = append(v.Columns, column)
	}
	return v
}

// isWord reports whether s is a name that needs no quotes, and so no expression.
func isWord(s string) bool {
	for i, r := range s {
		letter := r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= 0x80
		if !letter && (i == 0 || r != '$' && (r < '0' || r > '9')) {
			return false
		}
	}
	return s != ""
}
