package mysql

import (
	"errors"
	"strings"

	driver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlerr"
)

// normalizer returns normalizeError for the server d is the dialect of, with what the
// message says about a broken constraint. MySQL writes the table before the name of a key;
// MariaDB, and MySQL before it had functional indexes, don't.
func normalizer(d dialect.Dialect) func(error) error {
	tableAndKey := d.Features().Has(dialect.FeatFunctionalIndex)
	return func(err error) error {
		var my *driver.MySQLError
		if !errors.As(err, &my) {
			return normalizeError(err)
		}
		return sqlerr.WithViolation(normalizeError(err), violationOf(my.Number, my.Message, tableAndKey))
	}
}

// violationOf reads what the message of an error with number says about the constraint.
// Only the English messages are read. tableAndKey says how the server names a key.
func violationOf(number uint16, msg string, tableAndKey bool) liteorm.Violation {
	switch number {
	case erDupEntry:
		return duplicateEntry(msg, tableAndKey)
	case erNoReferencedRow, erRowIsReferenced:
		return foreignKeyViolation(msg)
	case erBadNull:
		return ofColumn(sqlerr.Between(msg, "Column '", "' cannot be null"))
	case erNoDefaultForField:
		return ofColumn(sqlerr.Between(msg, "Field '", "' doesn't have a default value"))
	case erCheckViolated:
		if name, ok := sqlerr.Between(msg, "Check constraint '", "' is violated."); ok {
			return liteorm.Violation{Constraint: name}
		}
	case erMariaDBCheckViolated:
		return mariaDBCheckViolation(msg)
	}
	return liteorm.Violation{}
}

func ofColumn(name string, ok bool) liteorm.Violation {
	if !ok {
		return liteorm.Violation{}
	}
	return liteorm.Violation{Columns: []string{name}}
}

// duplicateEntry reads "Duplicate entry 'a-b' for key 'users.email'", which has 'email'
// alone when not tableAndKey. The value isn't escaped, so the key is what comes last. A
// key with more dots than the one after the table is left out.
func duplicateEntry(msg string, tableAndKey bool) liteorm.Violation {
	const forKey = "' for key '"
	msg, ok := sqlerr.Between(msg, "Duplicate entry '", "'")
	i := strings.LastIndex(msg, forKey)
	if !ok || i < 0 {
		return liteorm.Violation{}
	}
	key := msg[i+len(forKey):]
	switch {
	case key == "*UNKNOWN*":
		return liteorm.Violation{}
	case !strings.Contains(key, "."):
		return liteorm.Violation{Constraint: key}
	case !tableAndKey:
		return liteorm.Violation{}
	}
	table, name := sqlerr.Qualified(key, 2)
	return liteorm.Violation{Table: lasting(table), Constraint: name}
}

// foreignKeyViolation reads "… a foreign key constraint fails (`db`.`posts`, CONSTRAINT
// `fk_author` FOREIGN KEY (`author_id`) REFERENCES …". The server leaves the parentheses
// out for a user without rights on the other table.
func foreignKeyViolation(msg string) liteorm.Violation {
	_, rest, _ := strings.Cut(msg, " a foreign key constraint fails (")
	r := reader{rest: rest}
	r.name()
	r.text(".")
	v := liteorm.Violation{Table: lasting(r.name())}
	r.text(", CONSTRAINT ")
	v.Constraint = r.name()
	r.text(" FOREIGN KEY (")
	v.Columns = append(v.Columns, r.name())
	for strings.HasPrefix(r.rest, ", ") {
		r.text(", ")
		v.Columns = append(v.Columns, r.name())
	}
	r.text(") REFERENCES ")
	if r.failed {
		return liteorm.Violation{}
	}
	return v
}

// mariaDBCheckViolation reads "CONSTRAINT `positive` failed for `db`.`items`". The check of
// a single column, which has no name of its own, is written `items.quantity`.
func mariaDBCheckViolation(msg string) liteorm.Violation {
	r := reader{rest: msg}
	r.text("CONSTRAINT ")
	name := r.name()
	r.text(" failed for ")
	r.name()
	r.text(".")
	table := r.name()
	if r.failed || r.rest != "" {
		return liteorm.Violation{}
	}
	if column, ok := strings.CutPrefix(name, table+"."); ok {
		return liteorm.Violation{Table: lasting(table), Columns: []string{column}}
	}
	return liteorm.Violation{Table: lasting(table), Constraint: name}
}

// lasting returns table, or "" for the copy that an ALTER TABLE writes to.
func lasting(table string) string {
	if strings.HasPrefix(table, "#sql") {
		return ""
	}
	return table
}

// reader reads a message that quotes its names in backticks. failed is set when the
// message is another one.
type reader struct {
	rest   string
	failed bool
}

// text reads s.
func (r *reader) text(s string) {
	rest, ok := strings.CutPrefix(r.rest, s)
	r.rest, r.failed = rest, r.failed || !ok
}

// name reads a quoted name.
func (r *reader) name() string {
	r.text("`")
	var name strings.Builder
	for !r.failed {
		part, rest, closed := strings.Cut(r.rest, "`")
		name.WriteString(part)
		r.rest = rest
		if !closed {
			r.failed = true
		} else if !strings.HasPrefix(rest, "`") {
			break
		} else {
			name.WriteByte('`')
			r.rest = rest[1:]
		}
	}
	return name.String()
}
