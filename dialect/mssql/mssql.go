// Package mssql is liteorm's SQL Server backend over microsoft/go-mssqldb
// (database/sql). It wires the MSSQL dialect (@pN placeholders, [bracket] quoting,
// MERGE upsert, OUTPUT instead of RETURNING, OFFSET/FETCH pagination, SAVE
// TRANSACTION savepoints) and normalizes mssql.Error numbers to liteorm sentinels.
package mssql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open opens a SQL Server database for the given DSN (sqlserver://… or ADO form)
// and returns a liteorm.DB on the MSSQL dialect.
//
// Every time.Time argument is bound in UTC — a time.Time, a non-nil *time.Time,
// a sql.NamedArg holding one, or a driver.Valuer whose value is one (such as
// sql.NullTime) — so a DATETIME2 column, which has no zone, stores the instant's
// UTC wall clock and reads back as that instant in UTC, as on the other
// backends. A DATETIMEOFFSET column stores the same instant with offset +00:00.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	cfg := sqladapter.Config{Dialect: sqlgen.MSSQL, Normalize: normalizeError, Args: utcTimes}
	return liteorm.New(sqladapter.NewPool(db, cfg), sqlgen.MSSQL, opts...), nil
}

// SQLDB returns the *sql.DB behind a liteorm.Session opened by this package, for
// what LiteORM does not wrap: database/sql's own API, or the driver through
// sql.Conn.Raw. The second result is false for a session of any other backend,
// a transaction and a pinned connection. The *sql.DB belongs to the
// liteorm.DB: closing either closes both.
func SQLDB(sess liteorm.Session) (*sql.DB, bool) {
	qp, ok := sess.(interface{ Querier() liteorm.Querier })
	if !ok {
		return nil, false
	}
	db, ok := sqladapter.RawDB(qp.Querier())
	if !ok {
		return nil, false
	}
	if _, ok := db.Driver().(*mssqldriver.Driver); !ok {
		return nil, false
	}
	return db, true
}

// utcTimes returns args with every time.Time it binds converted to UTC (see
// Open), copying the slice only when it changes one.
func utcTimes(args []any) []any {
	var out []any
	for i, a := range args {
		u, ok := utcTime(a)
		if !ok {
			continue
		}
		if out == nil {
			out = slices.Clone(args)
		}
		out[i] = u
	}
	if out == nil {
		return args
	}
	return out
}

// utcTime returns a's time in UTC and true when a binds a time.Time that is
// not already in UTC, else a and false.
func utcTime(a any) (any, bool) {
	switch v := a.(type) {
	case time.Time:
		return v.UTC(), v.Location() != time.UTC
	case *time.Time:
		if v == nil {
			return a, false
		}
		return utcTime(*v)
	case sql.NamedArg:
		u, ok := utcTime(v.Value)
		if !ok {
			return a, false
		}
		v.Value = u
		return v, true
	case driver.Valuer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return a, false
		}
		dv, err := v.Value()
		if err != nil {
			return a, false
		}
		if t, ok := dv.(time.Time); ok && t.Location() != time.UTC {
			return t.UTC(), true
		}
	}
	return a, false
}

// SQL Server error numbers liteorm classifies.
const (
	errUniqueConstraint   = 2627 // PRIMARY KEY or UNIQUE constraint
	errUniqueIndex        = 2601
	errNotNull            = 515 // cannot insert NULL
	errDeadlockVictim     = 1205
	errSnapshotUpdate     = 3960 // snapshot transaction aborted: a concurrent update of the same row
	errSnapshotDDL        = 3961 // snapshot transaction aborted: concurrent DDL on a table it reads
	errLockTimeout        = 1222 // LOCK_TIMEOUT or a NOWAIT hint
	errReadOnlyDatabase   = 3906
	errConstraintConflict = 547 // a FOREIGN KEY or CHECK constraint (see constraintSentinel)
)

// sentinelByNumber maps a server error number to its liteorm sentinel.
var sentinelByNumber = map[int32]error{
	errUniqueConstraint: liteorm.ErrUnique,
	errUniqueIndex:      liteorm.ErrUnique,
	errNotNull:          liteorm.ErrNotNull,
	errDeadlockVictim:   liteorm.ErrDeadlock,
	errSnapshotUpdate:   liteorm.ErrSerialization,
	errSnapshotDDL:      liteorm.ErrSerialization,
	errLockTimeout:      liteorm.ErrLockTimeout,
	errReadOnlyDatabase: liteorm.ErrReadOnly,
}

// constraintSentinel tells apart the constraints that share error 547, which
// carries nothing but its message to tell them by. The message names the
// constraint kind with an untranslated T-SQL keyword in every server language
// (FOREIGN KEY or REFERENCE for a foreign key, CHECK for a check), next to
// quoted object names that may contain those words, so the keyword is looked
// for only outside quotes. A message with neither keyword is a foreign-key
// conflict.
func constraintSentinel(me mssqldriver.Error) error {
	msg := unquoted(me.Message)
	switch {
	case strings.Contains(msg, "FOREIGN KEY"), strings.Contains(msg, "REFERENCE"):
		return liteorm.ErrForeignKey
	case strings.Contains(msg, "CHECK"):
		return liteorm.ErrCheck
	}
	return liteorm.ErrForeignKey
}

// unquoted returns msg without its "…" and '…' quoted names.
func unquoted(msg string) string {
	var b strings.Builder
	var quote rune
	for _, r := range msg {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// normalizeError maps mssql.Error numbers to liteorm sentinels, dual-wrapping so
// both errors.Is (sentinel) and errors.As (driver error) stay reachable.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	var me mssqldriver.Error
	if !errors.As(err, &me) {
		return err
	}
	if me.Number == errConstraintConflict {
		return sqlerr.Wrap(constraintSentinel(me), err)
	}
	return sqlerr.Classify(sentinelByNumber, me.Number, err)
}
