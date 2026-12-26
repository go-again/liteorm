package capture

import (
	"reflect"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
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

// conflictWhere is the resolver the query front-end installs for ConflictWhere.
var conflictWhere func(oc any, t reflect.Type, table string, d dialect.Dialect) ([]sqlgen.Expr, error)

// SetConflictWhere installs the resolver ConflictWhere calls. The query package calls it
// once, when it is initialized.
func SetConflictWhere(f func(oc any, t reflect.Type, table string, d dialect.Dialect) ([]sqlgen.Expr, error)) {
	conflictWhere = f
}

// ConflictWhere returns the conditions under which oc, a query.OnConflictSpec, updates the
// existing row in an upsert of the model t into table on d.
func ConflictWhere(oc any, t reflect.Type, table string, d dialect.Dialect) ([]sqlgen.Expr, error) {
	return conflictWhere(oc, t, table, d)
}

// ConflictSet returns the clauses of assignments, the []query.Assignment that an
// upsert of the model t into table makes on a conflict, on sess.
func ConflictSet(assignments any, t reflect.Type, table string, sess liteorm.Session) ([]sqlgen.SetClause, error) {
	return conflictSet(assignments, table, scan.FieldsOfType(t), scan.UpdateColumnsOf(t), sess)
}
