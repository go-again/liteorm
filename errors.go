package liteorm

import (
	"database/sql"
	"errors"
	"fmt"

	"liteorm.org/internal/invalidarg"
	"liteorm.org/internal/unsupported"
)

// Typed sentinels for normalized constraint/transaction errors. Callers test
// with errors.Is(err, liteorm.ErrUnique); each backend wraps
// the sentinel and the original driver error both, so that errors.Is and
// errors.As stay reachable.
var (
	// ErrUnique: a write broke a unique or primary-key constraint.
	ErrUnique = errors.New("liteorm: unique constraint violation")
	// ErrForeignKey: a write broke a foreign-key constraint.
	ErrForeignKey = errors.New("liteorm: foreign key constraint violation")
	// ErrNotNull: a write put NULL into a NOT NULL column.
	ErrNotNull = errors.New("liteorm: not-null constraint violation")
	// ErrCheck: a write broke a CHECK constraint.
	ErrCheck = errors.New("liteorm: check constraint violation")
	// ErrExclusion: a write broke an exclusion constraint, such as a booking that overlaps
	// another one for the same room. Only Postgres has them (23P01), and reports a primary
	// key or a unique constraint WITHOUT OVERLAPS the same way. Not retryable.
	ErrExclusion = errors.New("liteorm: exclusion constraint violation")
	// ErrDeadlock: the database broke a deadlock by aborting this transaction
	// (Postgres 40P01, MySQL 1213, SQL Server 1205). Retryable.
	ErrDeadlock = errors.New("liteorm: deadlock detected")
	// ErrSerialization: the database could not order this transaction with a
	// concurrent one (Postgres 40001, MariaDB 1020, SQL Server 3960 and 3961,
	// SQLite SQLITE_BUSY_SNAPSHOT). Retryable. On MariaDB only the statement
	// fails; the transaction stays open, so roll it back before retrying.
	ErrSerialization = errors.New("liteorm: serialization failure")
	// ErrLockTimeout: a statement gave up waiting for a lock another
	// transaction holds — the connection's lock timeout ran out, or a NOWAIT
	// lock found the row taken. Postgres 55P03 (lock_timeout, NOWAIT), MySQL
	// 1205 (innodb_lock_wait_timeout) and 3572 (NOWAIT), SQL Server 1222
	// (LOCK_TIMEOUT, NOWAIT), and SQLite SQLITE_BUSY/SQLITE_LOCKED once the busy
	// timeout has passed. Retryable: the transaction holding the lock may finish.
	// On MySQL and SQL Server only the statement fails; the transaction stays
	// open, so roll it back before retrying.
	ErrLockTimeout = errors.New("liteorm: lock wait timeout")
	// ErrReadOnly: the database refused a write because the transaction or the
	// database is read-only. Postgres 25006 (a write in a read-only transaction,
	// or on a hot standby), MySQL 1792 (a write in a read-only transaction), 1836
	// and 1874 (read-only mode), and 1290 when the server runs with --read-only or
	// --super-read-only, SQL Server 3906 (a read-only database), and SQLite
	// SQLITE_READONLY with its extended codes (a read-only transaction, a
	// query-only connection or a read-only file). Not retryable: the same write
	// fails again until the transaction or database accepts writes.
	ErrReadOnly = errors.New("liteorm: read-only transaction or database")
	// ErrPermission: the connected user is not allowed to do what a statement
	// asks, such as read a table or create one. Postgres 42501, MySQL and MariaDB
	// 1044 (a database, also one named when connecting), 1142 (a table), 1143 (a
	// column), 1227 (a privilege of the server) and 1370 (a routine), SQL Server
	// 229 (an object), 230 (a column), 262 (a statement), 297 and 300 (the server's
	// state), 916 (a database) and 15247 (an administrative action), and SQLite
	// SQLITE_AUTH (an authorizer refused the statement). Some refusals do not say
	// that they are one: SQL Server reports a DROP or ALTER without permission as
	// an object that "does not exist or you do not have permission", which is not
	// classified. Not retryable: the statement fails again until the permission is
	// granted.
	ErrPermission = errors.New("liteorm: permission denied")
	// ErrAuthentication: the server refused the login: a wrong password, an unknown user, or
	// a user who may not log in this way. It is what a backend's Open returns
	// then, and what a statement returns when the pool has to open a connection
	// after the credentials changed. Postgres 28P01 and 28000, a login that
	// PgBouncer refuses itself (08P01), MySQL and MariaDB 1045 and 1698, SQL Server
	// 18456. SQLite has no logins and never returns it.
	// Not retryable: the login fails again until the credentials are right.
	ErrAuthentication = errors.New("liteorm: authentication failed")
)

// ErrTransactionLost is matched by the error of every statement in a transaction, and of
// its Commit, after the database has ended it without being told to, and by the error of
// the nested transaction that found out. That happens on SQLite when the context of a
// write ends while it runs, on MySQL with a deadlock, wherever a statement such as a
// CREATE TABLE on MySQL commits by itself, and when the connection is closed, as the
// drivers for Postgres and MySQL do when the context of a statement ends while it runs. The
// error wraps the one that led to it, so IsRetryable is true after a deadlock. No statement
// is sent anymore, since it would run on its own and be stored whatever becomes of the
// rest: return the error and begin the work again. It matches sql.ErrTxDone too.
//
// It is found when a nested transaction begins or ends. On a remote SQLite session it is
// also found without one, by the first use of the transaction after a statement that got no
// answer: one whose context ended while it ran, a read included, or one the connection
// failed under. That use sends a statement of its own to ask whether the transaction is
// still there.
var ErrTransactionLost = fmt.Errorf("liteorm: the database has ended the transaction itself: %w", sql.ErrTxDone)

// ErrUnknownResult is matched by the error of a Commit, and of Transaction and its siblings,
// when the COMMIT was sent and the connection failed before the database answered it. The work
// of the transaction is stored or it isn't, all of it or nothing, and only the database can
// tell. The error wraps the driver's. IsRetryable is false for it, since a second attempt may
// do the work twice, and TransactionRetry doesn't make one: store a row with an id of your own
// in the transaction and look for it, or make the work safe to repeat.
//
// Any other error that a COMMIT ends with is the database's answer, and nothing is stored. A
// statement outside a transaction that gets no answer returns the driver's error alone.
var ErrUnknownResult = errors.New("liteorm: the database didn't answer the COMMIT, so the transaction may be stored or not")

// ErrInvalidArgument is wrapped by the error for a bind argument the databases
// disagree on: an unsigned integer above math.MaxInt64, or a floating-point NaN
// or infinity. Every backend refuses one before it sends the statement, so nothing
// runs; without the check one database would store it, another store NULL and a
// third fail. The one exception is such an integer that a builder or a repository
// binds for a field that declares its MySQL or MariaDB column as BIGINT UNSIGNED
// (type:bigint unsigned), which holds it. The value may be a pointer, a
// named type or a driver.Valuer; the elements of a slice bound as one argument
// are not checked. A time in a year that SQL Server or SQLite can't store is refused there
// too, where the driver would change it, and so is a string that is not valid UTF-8 on a
// remote SQLite session: bind those bytes as a []byte. Bind a larger integer as a string to
// a column that holds it.
var ErrInvalidArgument = invalidarg.Err

// ErrUnsupported is matched by every error that reports an operation the
// backend or the dialect cannot perform: ErrNoTransactions, ErrNoConnPinning,
// and the errors for a dialect feature such as RETURNING, a set operation, an
// isolation level or schema introspection that the dialect lacks. Those errors
// keep their own message, naming the dialect and the feature, and match
// ErrUnsupported under errors.Is, so portable code can branch on "not
// available here" without matching text. It also matches the standard
// library's errors.ErrUnsupported.
var ErrUnsupported = unsupported.Err

// ErrNoRows is returned by single-row reads that find nothing. It IS
// database/sql.ErrNoRows so errors.Is works uniformly across backends (pgx
// returns the same sentinel).
var ErrNoRows = sql.ErrNoRows

// Violation is what the database reports about the constraint a write broke. Each field is
// empty where the database doesn't report it; the guide on errors has a table of what each
// one does.
type Violation struct {
	// Table is the table the constraint belongs to, without its schema: for a row that
	// can't be deleted because others refer to it, the table of those. In Postgres it is the
	// partition for a partitioned table.
	Table string
	// Constraint is the name of the constraint, or of the unique index. MySQL and MariaDB
	// name every primary key PRIMARY.
	Constraint string
	// Columns are the columns of the constraint, in its order; for a CHECK, the only column
	// it reads.
	Columns []string
}

// ViolationOf returns what the database reports about the constraint a write broke, and
// whether err is a violation at all: it is true for every error that matches ErrUnique,
// ErrForeignKey, ErrNotNull, ErrCheck or ErrExclusion, however it is wrapped, also when
// the database says no more than that and the Violation is empty.
//
//	if v, ok := liteorm.ViolationOf(err); ok && v.Constraint == "users_email_key" {
//		return errEmailTaken
//	}
//
// Postgres reports the names on their own. The other databases only have a message, which
// is read strictly: a name that could be read in two ways, such as one with a dot in a
// message that writes table.column, is left out, and so is everything in a message in
// another language than English. SQLite says nothing about a foreign key.
//
// A backend outside this module reports them with an error in the chain that has a method
// Violation() liteorm.Violation.
func ViolationOf(err error) (Violation, bool) {
	var reported interface{ Violation() Violation }
	if errors.As(err, &reported) {
		return reported.Violation(), true
	}
	for _, broken := range []error{ErrUnique, ErrForeignKey, ErrNotNull, ErrCheck, ErrExclusion} {
		if errors.Is(err, broken) {
			return Violation{}, true
		}
	}
	return Violation{}, false
}

// Classification helpers over the sentinels above — small conveniences so callers
// can write `if liteorm.IsUniqueViolation(err)` instead of spelling out
// errors.Is(err, liteorm.ErrUnique). Each matches anywhere in the error
// chain (the normalized error dual-wraps both sentinel and driver error).

// IsUniqueViolation reports whether err is a unique/primary-key constraint violation.
func IsUniqueViolation(err error) bool { return errors.Is(err, ErrUnique) }

// IsForeignKeyViolation reports whether err is a foreign-key constraint violation.
func IsForeignKeyViolation(err error) bool { return errors.Is(err, ErrForeignKey) }

// IsNotNullViolation reports whether err is a NOT NULL constraint violation.
func IsNotNullViolation(err error) bool { return errors.Is(err, ErrNotNull) }

// IsCheckViolation reports whether err is a CHECK constraint violation.
func IsCheckViolation(err error) bool { return errors.Is(err, ErrCheck) }

// IsExclusionViolation reports whether err is an exclusion constraint violation, which only
// Postgres has.
func IsExclusionViolation(err error) bool { return errors.Is(err, ErrExclusion) }

// IsNoRows reports whether err is the no-rows sentinel (a single-row read that
// matched nothing).
func IsNoRows(err error) bool { return errors.Is(err, ErrNoRows) }

// IsRetryable reports whether err is a transient transaction failure — a
// deadlock, a serialization failure or a lock wait timeout — that is safe to
// retry after rolling back. It is false for an error that matches ErrUnknownResult.
func IsRetryable(err error) bool {
	if errors.Is(err, ErrUnknownResult) {
		return false
	}
	return errors.Is(err, ErrDeadlock) || errors.Is(err, ErrSerialization) || errors.Is(err, ErrLockTimeout)
}
