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
	sqldriver "database/sql/driver"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	driver "github.com/go-sql-driver/mysql"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
)

// Open opens a MySQL database for the given DSN and returns a liteorm.DB on the
// MySQL dialect. It supports MySQL 8.0 and MariaDB 10.11 and later, the versions its
// driver supports. Open doesn't check the version; it asks the server what it
// has, and the dialect follows. On a server without functional indexes (MariaDB,
// MySQL before 8.0.13) the dialect does not advertise dialect.FeatFunctionalIndex, so AutoMigrate builds a soft-delete
// model's unique index as a plain unique index, and index introspection doesn't
// read the missing information_schema.STATISTICS.EXPRESSION column. On one
// without FOR SHARE (MariaDB, MySQL before 8.0) a shared row lock is spelled LOCK
// IN SHARE MODE, on one without SKIP LOCKED (MariaDB before 10.6, MySQL before
// 8.0) a locking read that asks for it is a build error, and on one where JSON is
// an alias of LONGTEXT (MariaDB) a json column and the longtext the catalog
// reports for it compare as one type. On one that runs /*M! … */ comments
// (MariaDB) a migration runs them too, and a column default the catalog reports
// as SQL (MariaDB) is introspected as MySQL reports it. On one that ignores DESC in
// an index (MariaDB before 10.8, MySQL before 8.0) the dialect does not advertise
// dialect.FeatDescendingIndex, and AutoMigrate refuses a model that declares a
// descending index column. On one without the MD5 function (MySQL 9.6 and later, where
// it is in a component that is not installed by default) the names of the locks of
// AutoMigrate and the migrations are made with SHA2.
//
// Open also reads the session's sql_mode. Unless it has NO_BACKSLASH_ESCAPES, a
// backslash escapes the next character in a string literal, and the dialect
// advertises dialect.FeatBackslashEscapes: the ? markers of a fragment or of
// query.RawWithMarkers, and the statements of a migration, are found with
// 'it\'s' read as one literal. The mode is read from one connection when Open
// runs, and holds for every connection of the pool, so set it where each
// connection gets it, in the server's configuration or with the DSN parameter
// sql_mode, not with a later SET SESSION.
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
	cfg, err := driver.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	return OpenConfig(ctx, cfg, opts...)
}

// OpenConfig is Open for a driver configuration, for what a DSN cannot carry: a
// *tls.Config with an embedded CA, a dial function, a hook that fetches a
// password for each connection (mysql.BeforeConnect), or a password with
// characters a DSN would need escaped. Start from the driver's mysql.NewConfig,
// which sets its defaults.
//
// Everything Open does holds, the options it forces included: ClientFoundRows and
// ParseTime are on whatever cfg says, and a nil Loc is UTC. OpenConfig works on a
// copy, so cfg is never changed and can be used again.
func OpenConfig(ctx context.Context, cfg *driver.Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	if cfg == nil {
		return nil, errors.New("mysql: OpenConfig needs a configuration, got nil")
	}
	cfg = requiredConfig(cfg)
	conn, err := driver.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(conn)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, normalizeError(err)
	}
	d, probeErr := probeDialect(serverProbes(ctx, db))
	out := liteorm.New(sqladapter.NewPool(db, sqladapter.Config{Dialect: d, Normalize: normalizer(d), Args: bindZeroTime(cfg.Loc), Native: sqladapter.KeepMarks, Ended: txEnded, OneResult: true}), d, opts...)
	if probeErr != nil {
		// Warn, not debug: on a server that does have functional indexes this
		// makes AutoMigrate build stricter soft-delete unique indexes.
		out.Logger().WarnContext(ctx, "mysql: server capability probe failed; assuming what it didn't report is missing (without functional indexes, soft-delete unique indexes cover all rows)", "err", probeErr)
	}
	return out, nil
}

// txEnded reports whether tx has no transaction any more: the server rolls one back
// itself when it picks it to break a deadlock, and commits it before a statement such as
// CREATE TABLE. A savepoint then lasts no longer than the statement that sets it. The
// driver closes the connection when a context ends while a statement runs, and the server
// rolls the transaction back then too.
func txEnded(ctx context.Context, tx *sql.Tx) bool {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT liteorm_probe"); err != nil {
		return errors.Is(err, sqldriver.ErrBadConn)
	}
	_, err := tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT liteorm_probe")
	noSavepoint, ok := errors.AsType[*driver.MySQLError](err)
	return ok && noSavepoint.Number == erDoesNotExist
}

// bindZeroTime returns a sqladapter.Config.Args function that binds the zero
// time.Time as the text of its wall clock in loc, the zone the driver writes and
// reads times in, and a wall clock (a value of a field with a tz option) as its
// text. The driver binds every other time itself.
func bindZeroTime(loc *time.Location) func([]any) []any {
	text := time.Time{}.In(loc).Format(time.DateTime)
	return func(args []any) []any {
		return sqladapter.RewriteTimes(sqladapter.WallClockText(args), func(t time.Time) (any, bool) { return text, t.IsZero() })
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

// requiredConfig returns a copy of cfg with the settings LiteORM depends on:
// clientFoundRows and parseTime forced on, and a zone for times.
func requiredConfig(cfg *driver.Config) *driver.Config {
	cfg = cfg.Clone()
	cfg.ClientFoundRows = true
	cfg.ParseTime = true
	if cfg.Loc == nil {
		cfg.Loc = time.UTC
	}
	return cfg
}

// probes are the questions probeDialect asks a server.
type probes struct {
	// functionalIndexes: the server has functional key parts.
	functionalIndexes func() (bool, error)
	// noBackslashEscapes: the session's sql_mode has NO_BACKSLASH_ESCAPES, so a
	// backslash in a string literal is an ordinary character.
	noBackslashEscapes func() (bool, error)
	// forShare: a locking read may be spelled FOR SHARE.
	forShare func() (bool, error)
	// jsonType: JSON is a type of its own, not an alias of LONGTEXT.
	jsonType func() (bool, error)
	// mariaDBComments: the server runs the SQL of a /*M! … */ comment.
	mariaDBComments func() (bool, error)
	// sqlDefaults: the catalog reports a column's default as SQL, not its value.
	sqlDefaults func() (bool, error)
	// skipLocked: a locking read can skip locked rows.
	skipLocked func() (bool, error)
	// descendingIndexes: a MariaDB server keeps a DESC index column descending.
	descendingIndexes func() (bool, error)
	// fullBinaryDefaults: a MariaDB server's catalog reports a binary string
	// default in full, as x'…'.
	fullBinaryDefaults func() (bool, error)
	// md5: the server has the MD5 function.
	md5 func() (bool, error)
}

// serverProbes asks the server behind db. The first query, which every server
// is asked, answers two probes: functional indexes and the session's sql_mode.
func serverProbes(ctx context.Context, db *sql.DB) probes {
	first := sync.OnceValues(func() (firstAnswer, error) {
		var a firstAnswer
		err := db.QueryRowContext(ctx, functionalIndexQuery).Scan(&a.columns, &a.sqlMode)
		return a, err
	})
	return probes{
		functionalIndexes: func() (bool, error) {
			a, err := first()
			return a.columns > 0, err
		},
		noBackslashEscapes: func() (bool, error) {
			a, err := first()
			return hasSQLMode(a.sqlMode, "NO_BACKSLASH_ESCAPES"), err
		},
		forShare: func() (bool, error) {
			if err := db.QueryRowContext(ctx, "SELECT 1 FROM DUAL FOR SHARE").Scan(new(int)); err != nil {
				return lacks(err, erParseError)
			}
			return true, nil
		},
		jsonType: func() (bool, error) {
			rows, err := db.QueryContext(ctx, "SELECT JSON_ARRAY()")
			if err != nil {
				return lacks(err, erDoesNotExist)
			}
			defer func() { _ = rows.Close() }()
			types, err := rows.ColumnTypes()
			if err != nil {
				return false, err
			}
			return types[0].DatabaseTypeName() == "JSON", rows.Close()
		},
		mariaDBComments: func() (bool, error) { return probeCount(ctx, db, mariaDBCommentQuery) },
		sqlDefaults:     func() (bool, error) { return probeCount(ctx, db, sqlDefaultsQuery) },
		skipLocked: func() (bool, error) {
			if err := db.QueryRowContext(ctx, "SELECT 1 FROM DUAL FOR UPDATE SKIP LOCKED").Scan(new(int)); err != nil {
				return lacks(err, erParseError)
			}
			return true, nil
		},
		descendingIndexes: func() (bool, error) {
			has, err := probeCount(ctx, db, descendingIndexQuery)
			if err != nil {
				return lacks(err, erUnknownTable)
			}
			return has, nil
		},
		fullBinaryDefaults: func() (bool, error) {
			has, err := probeCount(ctx, db, fullBinaryDefaultsQuery)
			if err != nil {
				return lacks(err, erUnknownTable)
			}
			return has, nil
		},
		md5: func() (bool, error) {
			var hash sql.NullString
			if err := db.QueryRowContext(ctx, "SELECT MD5('')").Scan(&hash); err != nil {
				return lacks(err, erDoesNotExist, erNoDatabase, erProcAccessDenied)
			}
			return hash.Valid, nil
		},
	}
}

// firstAnswer is what functionalIndexQuery reads: the number of
// information_schema.STATISTICS.EXPRESSION columns and the session's sql_mode.
type firstAnswer struct {
	columns int
	sqlMode string
}

// hasSQLMode reports whether mode, a sql_mode value (a comma-separated list of
// mode names), has the mode name.
func hasSQLMode(mode, name string) bool {
	for m := range strings.SplitSeq(mode, ",") {
		if strings.EqualFold(strings.TrimSpace(m), name) {
			return true
		}
	}
	return false
}

// probeCount is the answer of a probe whose query counts what it asks about.
func probeCount(ctx context.Context, db *sql.DB, query string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, query).Scan(&n)
	return n > 0, err
}

// lacks is a probe's answer when its statement failed with err: a server error
// with a number in missing says the server doesn't have what was asked about, and
// any other error leaves that unknown.
func lacks(err error, missing ...uint16) (bool, error) {
	var my *driver.MySQLError
	if errors.As(err, &my) && slices.Contains(missing, my.Number) {
		return false, nil
	}
	return false, err
}

// probeDialect picks the dialect for the server p asks. Every server is asked
// for its functional indexes, the session's sql_mode and the MD5 function; one with
// functional indexes (MySQL 8.0.13+) has the rest too, so it is asked nothing more. A
// failed probe never fails Open: the dialect then lacks what the probe asked
// about, which is valid on every server but stricter for soft-delete unique
// indexes, and the error is returned with it, for Open to log at warn level. A
// sql_mode that could not be read is taken to lack NO_BACKSLASH_ESCAPES, as the
// server's default mode does.
func probeDialect(p probes) (dialect.Dialect, error) {
	functional, err := p.functionalIndexes()
	noBackslash, modeErr := p.noBackslashEscapes()
	if errors.Is(modeErr, err) {
		modeErr = nil // one query answers both probes
	}
	md5, md5Err := p.md5()
	if functional {
		return sqlgen.MySQLFor(sqlgen.MySQLServer{NoBackslashEscapes: noBackslash, NoMD5: !md5}), errors.Join(modeErr, md5Err)
	}
	forShare, shareErr := p.forShare()
	jsonType, jsonErr := p.jsonType()
	mariaDBComments, commentErr := p.mariaDBComments()
	sqlDefaults, defaultErr := p.sqlDefaults()
	skipLocked, skipErr := p.skipLocked()
	descending, descErr := hasDescendingIndexes(p, forShare)
	fullBinary, binaryErr := hasFullBinaryDefaults(p, sqlDefaults)
	return sqlgen.MySQLFor(sqlgen.MySQLServer{
		NoFunctionalIndexes: true,
		NoForShare:          !forShare,
		NoJSONType:          !jsonType,
		MariaDBComments:     mariaDBComments,
		SQLDefaults:         sqlDefaults,
		NoSkipLocked:        !skipLocked,
		NoDescendingIndexes: !descending,
		FullBinaryDefaults:  fullBinary,
		NoBackslashEscapes:  noBackslash,
		NoMD5:               !md5,
	}), errors.Join(err, modeErr, md5Err, shareErr, jsonErr, commentErr, defaultErr, skipErr, descErr, binaryErr)
}

// hasFullBinaryDefaults reports whether the catalog of the server p asks reports a
// binary string default in full. MySQL's never does, so only a server whose
// catalog reports a default as SQL, MariaDB, is asked.
func hasFullBinaryDefaults(p probes, sqlDefaults bool) (bool, error) {
	if !sqlDefaults {
		return false, nil
	}
	return p.fullBinaryDefaults()
}

// hasDescendingIndexes reports whether the server p asks keeps an index column
// declared DESC in descending order. MySQL does since the release that brought in
// FOR SHARE, which MariaDB lacks, so only a server without that is asked.
func hasDescendingIndexes(p probes, forShare bool) (bool, error) {
	if forShare {
		return true, nil
	}
	return p.descendingIndexes()
}

// functionalIndexQuery counts the EXPRESSION column of
// information_schema.STATISTICS, which came with functional key parts in MySQL
// 8.0.13 (MariaDB has neither), and reads the session's sql_mode beside it, so
// the probe of the mode adds no round trip.
const functionalIndexQuery = `SELECT COUNT(*), @@SESSION.sql_mode FROM information_schema.columns
	WHERE table_schema = 'information_schema' AND table_name = 'STATISTICS' AND column_name = 'EXPRESSION'`

// mariaDBCommentQuery counts one where /*M! … */ is a comment to run.
const mariaDBCommentQuery = "SELECT 0 /*M! + 1 */"

// sqlDefaultsQuery counts the IS_GENERATED column of
// information_schema.COLUMNS, which MariaDB 10.2 brought in with defaults that may
// be expressions; since then COLUMN_DEFAULT is SQL, so a string is in quotes.
// MySQL has no such column and reports a constant's value.
const sqlDefaultsQuery = `SELECT COUNT(*) FROM information_schema.columns
	WHERE table_schema = 'information_schema' AND table_name = 'COLUMNS' AND column_name = 'IS_GENERATED'`

// descendingIndexQuery counts the JSON_HB value of MariaDB's histogram_type
// variable, which came in the same release, 10.8, as descending index columns: an
// older server takes the word DESC in an index and ignores it, so only the
// catalog tells. MySQL has no information_schema.SYSTEM_VARIABLES.
const descendingIndexQuery = `SELECT COUNT(*) FROM information_schema.system_variables
	WHERE variable_name = 'HISTOGRAM_TYPE' AND enum_value_list LIKE '%JSON_HB%'`

// fullBinaryDefaultsQuery counts MariaDB's MHNSW system variables, of the vector
// indexes that came in the same release, 11.7, as a binary string default in
// information_schema.COLUMNS written x'…': an older server writes its bytes as
// text, so the catalog itself can't tell. MySQL has no
// information_schema.SYSTEM_VARIABLES.
const fullBinaryDefaultsQuery = `SELECT COUNT(*) FROM information_schema.system_variables
	WHERE variable_name LIKE 'MHNSW%'`

// MySQL and MariaDB server error numbers liteorm classifies.
const (
	erDupEntry             = 1062
	erNoDatabase           = 1046 // no database selected, which a function that isn't built in needs
	erParseError           = 1064
	erUnknownTable         = 1109 // no such table in information_schema
	erDoesNotExist         = 1305 // no function or savepoint of that name
	erNoReferencedRow      = 1452 // child row with no parent
	erRowIsReferenced      = 1451 // parent row still referenced
	erBadNull              = 1048
	erNoDefaultForField    = 1364 // an INSERT omits a NOT NULL column that has no default (strict mode)
	erCheckViolated        = 3819 // MySQL 8
	erMariaDBCheckViolated = 4025
	erLockDeadlock         = 1213 // InnoDB rolled the transaction back
	erCheckRead            = 1020 // MariaDB: the row changed after the transaction's snapshot; only the statement failed
	erLockWaitTimeout      = 1205 // only the statement failed
	erLockNowait           = 3572 // NOWAIT lock not acquired; only the statement failed
	erReadOnlyTransaction  = 1792 // a write in a read-only transaction
	erReadOnlyMode         = 1836 // the server is in read-only mode
	erInnoDBReadOnly       = 1874
	erOptionPreventsStmt   = 1290 // a server option refused the statement (see isReadOnlyOption)
	erDBAccessDenied       = 1044 // no privilege on the database, when connecting to it too
	erTableAccessDenied    = 1142
	erColumnAccessDenied   = 1143
	erSpecificAccessDenied = 1227 // no server privilege, such as SUPER or CREATE USER
	erProcAccessDenied     = 1370
	erAccessDenied         = 1045 // a wrong password or an unknown user
	erAccessDeniedNoPass   = 1698 // the user logs in without a password, by a method the connection does not use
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
	erCheckRead:            liteorm.ErrSerialization,
	erLockWaitTimeout:      liteorm.ErrLockTimeout,
	erLockNowait:           liteorm.ErrLockTimeout,
	erReadOnlyTransaction:  liteorm.ErrReadOnly,
	erReadOnlyMode:         liteorm.ErrReadOnly,
	erInnoDBReadOnly:       liteorm.ErrReadOnly,
	erDBAccessDenied:       liteorm.ErrPermission,
	erTableAccessDenied:    liteorm.ErrPermission,
	erColumnAccessDenied:   liteorm.ErrPermission,
	erSpecificAccessDenied: liteorm.ErrPermission,
	erProcAccessDenied:     liteorm.ErrPermission,
	erAccessDenied:         liteorm.ErrAuth,
	erAccessDeniedNoPass:   liteorm.ErrAuth,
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
