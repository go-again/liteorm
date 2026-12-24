package capture

import (
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// conflictSetFunc resolves the assignments of an upsert into table, a
// []query.Assignment, against the fields of its model, of which updates may write
// the columns updatable.
type conflictSetFunc func(assignments any, table string, fields scan.Fields, updatable []string, d dialect.Dialect) ([]sqlgen.SetClause, error)

// conflictSet is the resolver the query front-end installs: assignments are its
// type, while both front-ends' upserts carry them.
var conflictSet conflictSetFunc

// SetConflictSet installs the resolver ConflictSet calls. The query package calls it
// once, when it is initialized.
func SetConflictSet(f conflictSetFunc) { conflictSet = f }

// ConflictSet returns the clauses of assignments, the []query.Assignment that an
// upsert of a T into table makes on a conflict.
func ConflictSet[T any](assignments any, table string, d dialect.Dialect) ([]sqlgen.SetClause, error) {
	return conflictSet(assignments, table, scan.FieldsOf[T](), scan.UpdateColumns[T](), d)
}
