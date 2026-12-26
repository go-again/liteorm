package capture

import (
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// conflictSetFunc resolves the assignments of an upsert into table, a
// []query.Assignment, against the fields of its model, of which updates may write
// the columns updatable, for a statement on sess.
type conflictSetFunc func(assignments any, table string, fields scan.Fields, updatable []string, sess liteorm.Session) ([]sqlgen.SetClause, error)

// conflictSet is the resolver the query front-end installs: assignments are its
// type, while both front-ends' upserts carry them.
var conflictSet conflictSetFunc

// SetConflictSet installs the resolver ConflictSet calls. The query package calls it
// once, when it is initialized.
func SetConflictSet(f conflictSetFunc) { conflictSet = f }

// ConflictSet returns the clauses of assignments, the []query.Assignment that an
// upsert of the model t into table makes on a conflict, on sess.
func ConflictSet(assignments any, t reflect.Type, table string, sess liteorm.Session) ([]sqlgen.SetClause, error) {
	return conflictSet(assignments, table, scan.FieldsOfType(t), scan.UpdateColumnsOf(t), sess)
}
