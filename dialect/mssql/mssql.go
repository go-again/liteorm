// Package mssql is liteorm's SQL Server backend over microsoft/go-mssqldb
// (database/sql). It wires the SQL Server dialect (@pN placeholders, [bracket] quoting,
// MERGE upsert, OUTPUT instead of RETURNING, OFFSET/FETCH pagination, SAVE
// TRANSACTION savepoints) and normalizes mssql.Error numbers to liteorm sentinels.
//
// Open takes a DSN, OpenConfig a Config and OpenConnector a driver connector. SQL
// Server's datetime2, datetime, smalldatetime, date and time columns have no zone.
// LiteORM stores a time.Time in them as UTC and reads them as UTC; for a database
// that keeps local time in them, open it with WithLocation, the counterpart of the
// loc parameter of a MySQL DSN.
package mssql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"

	mssqldriver "github.com/microsoft/go-mssqldb"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqladapter"
	"liteorm.org/internal/sqlerr"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/unsupported"
)

// Open opens a SQL Server database for the given DSN (sqlserver://… or ADO form)
// and returns a liteorm.DB on the SQL Server dialect. OpenConfig takes a Config
// instead, and OpenConnector a driver connector.
//
// Every time.Time argument is bound in UTC — a time.Time, a non-nil *time.Time,
// a sql.NamedArg holding one, or a driver.Valuer whose value is one (such as
// sql.NullTime) — so a DATETIME2 column, which has no zone, stores the instant's
// UTC wall clock and reads back as that instant in UTC, as on the other
// backends. A DATETIMEOFFSET column stores the same instant with offset +00:00.
// WithLocation is for a database whose zone-less columns hold local time.
//
// A string and a sql.Scanner read a UNIQUEIDENTIFIER as its text, in lower case, and a
// []byte and an any as the driver's bytes, in which the first three groups are reversed.
// When the DSN sets guid conversion they aren't, and the ids that the driver's own
// UniqueIdentifier stores and reads are others than the server shows; use a uuid.UUID or a
// string then.
//
// The value of a field that declares its column's type (orm:"at,type:datetime")
// is sent as that type where the default would be a wider one: a time as
// DATETIME for datetime and smalldatetime, as DATE for date and as TIME for time,
// and an ASCII string as VARCHAR for varchar, char and text. So a time read from a
// DATETIME column, which keeps 1/300 s, equals it in a filter, and a TIME column,
// which SQL Server compares with no other type, can be filtered at all. A raw
// fragment doesn't know its column: pass the driver's DateTime1 or VarChar, or a
// Date or Time of github.com/golang-sql/civil, there.
//
// A connection is back at READ COMMITTED, SQL Server's default isolation level,
// when a transaction begun with another TxOptions.IsoLevel ends.
func Open(ctx context.Context, dsn string, opts ...liteorm.Option) (*liteorm.DB, error) {
	c, err := mssqldriver.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return OpenConnector(ctx, c, opts...)
}

// OpenConnector is Open for a driver connector, for what neither a DSN nor a Config
// can carry: a login by access token (mssql.NewConnectorWithAccessTokenProvider),
// Connector.SessionInitSQL, or a *tls.Config of your own (mssql.NewConnectorConfig
// with a msdsn.Config). c may be a wrapper around the driver's connector, such as
// one that traces its calls. Everything Open does holds.
//
// SQL Server resets a session when its connection is reused, and runs
// SessionInitSQL after that, so it is the place for session settings such as SET
// LOCK_TIMEOUT. It cannot set the isolation level: that is READ COMMITTED again
// after a transaction with another one.
func OpenConnector(ctx context.Context, c driver.Connector, opts ...liteorm.Option) (*liteorm.DB, error) {
	if c == nil {
		return nil, errors.New("mssql: OpenConnector needs a connector, got nil")
	}
	db := sql.OpenDB(c)
	ids, err := readGUIDs(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, normalizeError(err)
	}
	return liteorm.New(newPool(db, ids), sqlgen.MSSQL, opts...), nil
}

// pool is the adapter of a database this package opened, which SQLDB and
// WithLocation know it by.
type pool struct {
	*sqladapter.Pool
	zone *zone
}

func newPool(db *sql.DB, ids guids) *pool {
	z := &zone{}
	return &pool{zone: z, Pool: sqladapter.NewPool(db, sqladapter.Config{
		Dialect:        sqlgen.MSSQL,
		Normalize:      normalizeError,
		Check:          checkTx,
		ArgsFor:        z.bind,
		HoldsTime:      z.holds,
		ReadTime:       z.readTime,
		ReadText:       ids.readText,
		KeepBytes:      ids.keepBytes,
		Native:         nativeValuer,
		ResetIsolation: resetIsolation,
		Ended:          txEnded,
		Answered:       answered,
		OneResult:      true,
	})}
}

// txEnded reports whether tx has no transaction anymore: the server rolls one back itself
// when it picks it to break a deadlock, and for most errors under XACT_ABORT. The driver
// refuses the statements of such a transaction with an error of its own, numbered 0. A
// closed connection has none either.
func txEnded(ctx context.Context, tx *sql.Tx) bool {
	var open int
	err := tx.QueryRowContext(ctx, "SELECT @@TRANCOUNT").Scan(&open)
	if refused, ok := errors.AsType[mssqldriver.Error](err); ok {
		return refused.Number == 0
	}
	return err == nil && open == 0 || errors.Is(err, driver.ErrBadConn)
}

// answered reports whether err is the server's answer to a statement. An error with which it
// closes the connection doesn't tell what became of the statement.
func answered(err error) bool {
	if _, fatal := errors.AsType[mssqldriver.ServerError](err); fatal {
		return false
	}
	_, ok := errors.AsType[mssqldriver.Error](err)
	return ok
}

// nativeValuer reports whether the driver declares a parameter of v's own SQL
// type, which its Value alone does not tell: an integer narrower than BIGINT,
// or a UNIQUEIDENTIFIER, whose Value is bytes.
func nativeValuer(v driver.Valuer) bool {
	switch v.(type) {
	case sql.NullByte, sql.NullInt16, sql.NullInt32, mssqldriver.UniqueIdentifier, mssqldriver.NullUniqueIdentifier:
		return true
	}
	return false
}

// resetIsolation returns a session to READ COMMITTED, the level every SQL
// Server session starts at. A transaction's level belongs to the session, so it
// outlives the transaction, and the connection reset the driver requests when a
// connection is reused does not change it.
const resetIsolation = "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"

// errReadOnlyTx refuses a read-only transaction: SQL Server has none. It
// matches liteorm.ErrUnsupported.
var errReadOnlyTx = unsupported.Mark(errors.New("mssql: read-only transactions are not supported"))

// checkTx refuses transaction options SQL Server cannot honor, before the
// driver is asked.
func checkTx(o liteorm.TxOptions) error {
	if o.ReadOnly {
		return errReadOnlyTx
	}
	return nil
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
	p, ok := qp.Querier().(*pool)
	if !ok {
		return nil, false
	}
	return sqladapter.RawDB(p.Pool)
}

// SQL Server error numbers liteorm classifies.
const (
	errUniqueConstraint   = 2627 // PRIMARY KEY or UNIQUE constraint
	errUniqueIndex        = 2601
	errUniqueBuild        = 1505 // CREATE UNIQUE INDEX over rows that share a value
	errNotNull            = 515  // cannot insert NULL
	errDeadlockVictim     = 1205
	errSnapshotUpdate     = 3960 // snapshot transaction aborted: a concurrent update of the same row
	errSnapshotDDL        = 3961 // snapshot transaction aborted: concurrent DDL on a table it reads
	errLockTimeout        = 1222 // LOCK_TIMEOUT or a NOWAIT hint
	errReadOnlyDatabase   = 3906
	errNoConstraint       = 1750 // "Could not create constraint or index. See previous errors."
	errConstraintConflict = 547  // a FOREIGN KEY or CHECK constraint (see constraintSentinel)
	errObjectPermission   = 229
	errColumnPermission   = 230
	errStatementDenied    = 262 // CREATE TABLE, CREATE DATABASE, …
	errActionDenied       = 297 // follows errStatePermission, which the driver then reports only in Error.All
	errStatePermission    = 300 // VIEW SERVER STATE and the like
	errDatabaseDenied     = 916 // the login has no user in the database
	errAdminActionDenied  = 15247
	errLoginFailed        = 18456
)

// sentinelByNumber maps a server error number to its liteorm sentinel.
var sentinelByNumber = map[int32]error{
	errUniqueConstraint: liteorm.ErrUnique,
	errUniqueIndex:      liteorm.ErrUnique,
	errUniqueBuild:      liteorm.ErrUnique,
	errNotNull:          liteorm.ErrNotNull,
	errDeadlockVictim:   liteorm.ErrDeadlock,
	errSnapshotUpdate:   liteorm.ErrSerialization,
	errSnapshotDDL:      liteorm.ErrSerialization,
	errLockTimeout:      liteorm.ErrLockTimeout,
	errReadOnlyDatabase: liteorm.ErrReadOnly,

	errObjectPermission:  liteorm.ErrPermission,
	errColumnPermission:  liteorm.ErrPermission,
	errStatementDenied:   liteorm.ErrPermission,
	errActionDenied:      liteorm.ErrPermission,
	errStatePermission:   liteorm.ErrPermission,
	errDatabaseDenied:    liteorm.ErrPermission,
	errAdminActionDenied: liteorm.ErrPermission,
	errLoginFailed:       liteorm.ErrAuthentication,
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

// cause returns the error that made the server send me. After an ALTER TABLE that can't add
// a constraint it sends one more, which only says to look at the one before.
func cause(me mssqldriver.Error) mssqldriver.Error {
	if n := len(me.All); me.Number == errNoConstraint && n > 1 {
		return me.All[n-2]
	}
	return me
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
	me = cause(me)
	if me.Number == errConstraintConflict {
		err = sqlerr.Wrap(constraintSentinel(me), err)
	} else {
		err = sqlerr.Classify(sentinelByNumber, me.Number, err)
	}
	return sqlerr.WithViolation(err, violationOf(me.Number, me.Message))
}
