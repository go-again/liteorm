package postgres

import (
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	liteorm "liteorm.org"
)

func TestViolationOf(t *testing.T) {
	for _, c := range []struct {
		pg   pgconn.PgError
		want liteorm.Violation
		ok   bool
	}{
		{pgconn.PgError{Code: "23505", TableName: "users", ConstraintName: "users_email_key"}, liteorm.Violation{Table: "users", Constraint: "users_email_key"}, true},
		{pgconn.PgError{Code: "23502", TableName: "users", ColumnName: "email"}, liteorm.Violation{Table: "users", Columns: []string{"email"}}, true},
		{pgconn.PgError{Code: "23001", TableName: "posts", ConstraintName: "fk_author"}, liteorm.Violation{Table: "posts", Constraint: "fk_author"}, true},
		{pgconn.PgError{Code: "23514"}, liteorm.Violation{}, true},
		// A trigger can put the names into an error of any kind.
		{pgconn.PgError{Code: "P0001", TableName: "users", ConstraintName: "c"}, liteorm.Violation{}, false},
	} {
		err := normalizeError(&c.pg)
		if got, ok := liteorm.ViolationOf(err); ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, %v; want %+v, %v", c.pg.Code, got, ok, c.want, c.ok)
		}
		if back, ok := errors.AsType[*pgconn.PgError](err); !ok || back != &c.pg {
			t.Errorf("%s: the driver's error is out of reach", c.pg.Code)
		}
	}
}
