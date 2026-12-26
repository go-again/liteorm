package mssql

import (
	"strings"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlerr"
)

// violationOf reads what the message of an error with number says about the constraint.
// Only the English messages are read: in some other languages the names come in another
// order, and nothing in the message says so. The names aren't escaped, but come before the
// value that broke the constraint.
func violationOf(number int32, msg string) liteorm.Violation {
	switch number {
	case errUniqueConstraint:
		m := message{rest: msg}
		m.text("Violation of ")
		m.until(" constraint '")
		name := m.until("'. Cannot insert duplicate key in object '")
		return m.violation(m.until("'. The duplicate key value is ("), 2, name)
	case errUniqueIndex:
		m := message{rest: msg}
		m.text("Cannot insert duplicate key row in object '")
		table := m.until("' with unique index '")
		return m.violation(table, 2, m.until("'. The duplicate key value is ("))
	case errUniqueBuild:
		m := message{rest: msg}
		m.text("The CREATE UNIQUE INDEX statement terminated because a duplicate key was found for the object name '")
		table := m.until("' and the index name '")
		return m.violation(table, 2, m.until("'. The duplicate key value is ("))
	case errNotNull:
		m := message{rest: msg}
		m.text("Cannot insert the value NULL into column '")
		column := m.until("', table '")
		return m.violation(m.until("'; column does not allow nulls. "), 3, "", column)
	case errConstraintConflict:
		return conflictViolation(msg)
	}
	return liteorm.Violation{}
}

// conflictViolation reads the message for a foreign key or a CHECK. For a row that refers to
// none it names the other table and its column, which is not where the constraint is.
func conflictViolation(msg string) liteorm.Violation {
	m := message{rest: msg}
	m.text("The ")
	m.until(" statement conflicted with the ")
	kind := m.until(` constraint "`)
	name := m.until(`". The conflict occurred in database "`)
	m.until(`", table "`)
	table, ends := strings.CutSuffix(m.rest, `".`)
	var columns []string
	if !ends {
		table = m.until(`", column '`)
		var column string
		column, ends = strings.CutSuffix(m.rest, "'.")
		columns = []string{column}
	}
	m.failed = m.failed || !ends
	switch kind {
	case "CHECK", "REFERENCE", "SAME TABLE REFERENCE":
		return m.violation(table, 2, name, columns...)
	case "FOREIGN KEY SAME TABLE":
		return m.violation(table, 2, name)
	case "FOREIGN KEY":
		return m.violation("", 2, name)
	}
	return liteorm.Violation{}
}

// message reads a message with names between fixed texts. failed is set when it is another
// one.
type message struct {
	rest   string
	failed bool
}

// text reads s.
func (m *message) text(s string) {
	rest, ok := strings.CutPrefix(m.rest, s)
	m.rest, m.failed = rest, m.failed || !ok
}

// until reads up to s and returns what comes before it.
func (m *message) until(s string) string {
	name, rest, ok := strings.Cut(m.rest, s)
	m.rest, m.failed = rest, m.failed || !ok
	return name
}

// violation returns the names read. table is a qualified name of so many parts; it is left
// out when a dot in it makes them unclear, and for a temporary table or a table variable.
func (m *message) violation(table string, parts int, constraint string, columns ...string) liteorm.Violation {
	if m.failed {
		return liteorm.Violation{}
	}
	_, table = sqlerr.Qualified(table, parts)
	if strings.HasPrefix(table, "#") || strings.HasPrefix(table, "@") {
		table = ""
	}
	return liteorm.Violation{Table: table, Constraint: constraint, Columns: columns}
}
