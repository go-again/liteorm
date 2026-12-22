// Package mysql is liteorm's MySQL backend over go-sql-driver/mysql (database/sql).
// It wires the MySQL dialect (ON DUPLICATE KEY upsert, backtick quoting, LastInsertId)
// and normalizes MySQLError numbers to liteorm sentinels.
//
// License note: go-sql-driver/mysql is MPL-2.0 (file-level copyleft). It is
// imported unmodified here; do not edit the driver's files.
package mysql

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	driver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open opens a MySQL database for the given DSN and returns a liteorm.DB on the
// MySQL dialect. It works with MariaDB and MySQL servers of any version: Open
// asks the server once whether it has functional indexes (MySQL 8.0.13+), and on
// a server without them the dialect does not advertise
// dialect.FeatFunctionalIndex — so AutoMigrate builds a soft-delete model's
// unique index as a plain unique index, and index introspection doesn't read
// the missing information_schema.STATISTICS.EXPRESSION column.
//
// Open always enables the driver's clientFoundRows option, overriding a
// clientFoundRows=false in dsn: a write's rows affected is the number of rows
// it matched, including rows it rewrote with their current values, as on every
// other backend. LiteORM depends on this: an orm Update of an unchanged row
// succeeds instead of reporting liteorm.ErrNoRows.
//
// Open also always enables parseTime, overriding parseTime=false in dsn, so
// DATETIME and TIMESTAMP columns scan into time.Time. The driver's loc option
// (UTC unless dsn sets it) is the zone a time.Time is converted to when written
// and the zone a stored value is read back in; keep the UTC default so the
// stored wall clock is the instant, whatever the process's local zone.
//
// The zero time.Time is written as that instant, 0001-01-01 00:00:00, and reads
// back as the zero time.Time, as on the other backends; the driver alone would
// write 0000-00-00, which strict SQL mode refuses. That holds for DATETIME and
// DATE columns; a TIMESTAMP column starts at 1970 and cannot hold it.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	cfg, err := parseDSN(dsn)
	if err != nil {
		return nil, err
	}
	conn, err := driver.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(conn)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	d, probeErr := probeDialect(db.QueryRowContext(ctx, serverProbeQuery).Scan)
	out := liteorm.New(sqladapter.NewPool(db, sqladapter.Config{Dialect: d, Normalize: normalizeError, Args: bindZeroTime(cfg.Loc)}), d, opts...)
	if probeErr != nil {
		// Warn, not debug: on a server that does have functional indexes this
		// makes AutoMigrate build stricter soft-delete unique indexes.
		out.Logger().WarnContext(ctx, "mysql: server capability probe failed; assuming no functional indexes, so soft-delete unique indexes cover all rows", "err", probeErr)
	}
	return out, nil
}

// bindZeroTime returns a sqladapter.Config.Args function that binds the zero
// time.Time as the text of its wall clock in loc, the zone the driver writes and
// reads times in. The driver binds every other time itself.
func bindZeroTime(loc *time.Location) func([]any) []any {
	text := time.Time{}.In(loc).Format(time.DateTime)
	return func(args []any) []any {
		return sqladapter.RewriteTimes(args, func(t time.Time) (any, bool) { return text, t.IsZero() })
	}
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
	if _, ok := db.Driver().(*driver.MySQLDriver); !ok {
		return nil, false
	}
	return db, true
}

// parseDSN parses dsn into a driver config with clientFoundRows and parseTime
// forced on.
func parseDSN(dsn string) (*driver.Config, error) {
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ClientFoundRows = true
	cfg.ParseTime = true
	return cfg, nil
}

// probeDialect picks the dialect variant from the result of serverProbeQuery,
// read through scan. A failed probe never fails Open: it returns the variant
// without functional indexes (valid on every server, but stricter for
// soft-delete unique indexes) along with the error, which Open logs at warn
// level.
func probeDialect(scan func(dest ...any) error) (dialect.Dialect, error) {
	var hasExpression int
	var version string
	if err := scan(&hasExpression, &version); err != nil {
		return sqlgen.MySQLWithoutFunctionalIndexes, err
	}
	return dialectFor(hasExpression > 0, version), nil
}

// serverProbeQuery yields whether information_schema.STATISTICS has the
// EXPRESSION column (added in MySQL 8.0.13 with functional key parts) and the
// server version string.
const serverProbeQuery = `SELECT (SELECT COUNT(*) FROM information_schema.columns
	WHERE table_schema = 'information_schema' AND table_name = 'STATISTICS' AND column_name = 'EXPRESSION'), VERSION()`

// dialectFor picks the MySQL dialect variant for a server: the full one when it
// reports STATISTICS.EXPRESSION and is not MariaDB (which has no functional
// indexes), else the variant without functional indexes.
func dialectFor(hasExpression bool, version string) dialect.Dialect {
	if hasExpression && !strings.Contains(strings.ToLower(version), "mariadb") {
		return sqlgen.MySQL
	}
	return sqlgen.MySQLWithoutFunctionalIndexes
}

// MySQL and MariaDB server error numbers liteorm classifies.
const (
	erDupEntry             = 1062
	erNoReferencedRow      = 1452 // child row with no parent
	erRowIsReferenced      = 1451 // parent row still referenced
	erBadNull              = 1048
	erNoDefaultForField    = 1364 // an INSERT omits a NOT NULL column that has no default (strict mode)
	erCheckViolated        = 3819 // MySQL 8
	erMariaDBCheckViolated = 4025
	erLockDeadlock         = 1213 // InnoDB rolled the transaction back
	erLockWaitTimeout      = 1205 // only the statement failed
	erLockNowait           = 3572 // NOWAIT lock not acquired; only the statement failed
	erReadOnlyTransaction  = 1792 // a write in a read-only transaction
	erReadOnlyMode         = 1836 // the server is in read-only mode
	erInnoDBReadOnly       = 1874
	erOptionPreventsStmt   = 1290 // a server option refused the statement (see isReadOnlyOption)
)

// sentinelByNumber maps a server error number to its liteorm sentinel.
var sentinelByNumber = map[uint16]error{
	erDupEntry:             liteorm.ErrUnique,
	erNoReferencedRow:      liteorm.ErrForeignKey,
	erRowIsReferenced:      liteorm.ErrForeignKey,
	erBadNull:              liteorm.ErrNotNull,
	erNoDefaultForField:    liteorm.ErrNotNull,
	erCheckViolated:        liteorm.ErrCheck,
	erMariaDBCheckViolated: liteorm.ErrCheck,
	erLockDeadlock:         liteorm.ErrDeadlock,
	erLockWaitTimeout:      liteorm.ErrLockTimeout,
	erLockNowait:           liteorm.ErrLockTimeout,
	erReadOnlyTransaction:  liteorm.ErrReadOnly,
	erReadOnlyMode:         liteorm.ErrReadOnly,
	erInnoDBReadOnly:       liteorm.ErrReadOnly,
}

// isReadOnlyOption reports whether a 1290 error names --read-only or
// --super-read-only, the only server options that make it a read-only refusal.
func isReadOnlyOption(my *driver.MySQLError) bool {
	return my.Number == erOptionPreventsStmt && strings.Contains(my.Message, "read-only option")
}

// normalizeError maps MySQLError numbers to liteorm sentinels, dual-wrapping so
// both errors.Is (sentinel) and errors.As (driver error) stay reachable.
func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	var my *driver.MySQLError
	if !errors.As(err, &my) {
		return err
	}
	if isReadOnlyOption(my) {
		return sqlerr.Wrap(liteorm.ErrReadOnly, err)
	}
	return sqlerr.Classify(sentinelByNumber, my.Number, err)
}
