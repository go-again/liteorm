package postgres

import (
	"github.com/jackc/pgx/v5/pgconn"

	liteorm "liteorm.org"
)

// violationOf returns what the server reports about the constraint pg is about. It has a
// field for each name, whatever language the message is in. The column is only reported
// for a NOT NULL constraint.
func violationOf(pg *pgconn.PgError) liteorm.Violation {
	v := liteorm.Violation{Table: pg.TableName, Constraint: pg.ConstraintName}
	if pg.ColumnName != "" {
		v.Columns = []string{pg.ColumnName}
	}
	return v
}
