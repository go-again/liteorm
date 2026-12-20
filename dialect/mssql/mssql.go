// Package mssql is liteorm's SQL Server backend over microsoft/go-mssqldb
// (database/sql). It wires the MSSQL dialect (@pN placeholders, [bracket] quoting,
// MERGE upsert, OUTPUT instead of RETURNING, OFFSET/FETCH pagination, SAVE
// TRANSACTION savepoints) and normalizes mssql.Error numbers to liteorm sentinels.
package mssql

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open opens a SQL Server database for the given DSN (sqlserver://… or ADO form)
// and returns a liteorm.DB on the MSSQL dialect.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return sqladapter.Open(db, sqlgen.MSSQL, normalizeError, opts...), nil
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
	errUniqueConstraint: liteorm.ErrUniqueViolation,
	errUniqueIndex:      liteorm.ErrUniqueViolation,
	errNotNull:          liteorm.ErrNotNull,
	errDeadlockVictim:   liteorm.ErrDeadlock,
	errSnapshotUpdate:   liteorm.ErrSerialization,
	errSnapshotDDL:      liteorm.ErrSerialization,
	errLockTimeout:      liteorm.ErrLockTimeout,
	errReadOnlyDatabase: liteorm.ErrReadOnly,
}

// constraintSentinel tells apart the two constraints that share error 547 by
// the message, which names the CHECK constraint or the FOREIGN KEY one.
func constraintSentinel(me mssqldriver.Error) error {
	if strings.Contains(me.Message, "CHECK") {
		return liteorm.ErrCheck
	}
	return liteorm.ErrForeignKey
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
