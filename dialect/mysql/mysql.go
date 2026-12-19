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
	"fmt"
	"strings"

	driver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqladapter"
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
	out := sqladapter.Open(db, d, normalizeError, opts...)
	if probeErr != nil {
		// Warn, not debug: on a server that does have functional indexes this
		// makes AutoMigrate build stricter soft-delete unique indexes.
		out.Logger().WarnContext(ctx, "mysql: server capability probe failed; assuming no functional indexes, so soft-delete unique indexes cover all rows", "err", probeErr)
	}
	return out, nil
}

// parseDSN parses dsn into a driver config with clientFoundRows forced on.
func parseDSN(dsn string) (*driver.Config, error) {
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ClientFoundRows = true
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

func normalizeError(err error) error {
	if err == nil {
		return nil
	}
	var my *driver.MySQLError
	if errors.As(err, &my) {
		switch my.Number {
		case 1062:
			return fmt.Errorf("%w: %w", liteorm.ErrUniqueViolation, err)
		case 1452, 1451: // child row with no parent / parent row still referenced
			return fmt.Errorf("%w: %w", liteorm.ErrForeignKey, err)
		case 1048:
			return fmt.Errorf("%w: %w", liteorm.ErrNotNull, err)
		case 3819, 4025: // MySQL 8 / MariaDB CHECK
			return fmt.Errorf("%w: %w", liteorm.ErrCheck, err)
		case 1213: // deadlock; InnoDB rolled the transaction back
			return fmt.Errorf("%w: %w", liteorm.ErrDeadlock, err)
		case 1205, 3572: // lock wait timeout / NOWAIT lock not acquired; only the statement failed
			return fmt.Errorf("%w: %w", liteorm.ErrLockTimeout, err)
		case 1792, 1836, 1874: // write in a read-only transaction / server in read-only mode / InnoDB read-only
			return fmt.Errorf("%w: %w", liteorm.ErrReadOnly, err)
		case 1290: // a server option refused the statement; only --read-only and --super-read-only mean read-only
			if strings.Contains(my.Message, "read-only option") {
				return fmt.Errorf("%w: %w", liteorm.ErrReadOnly, err)
			}
		}
	}
	return err
}
