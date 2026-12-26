package sqlite

import (
	"errors"
	"testing"

	liteorm "liteorm.org"
)

// codeErr is a driver error carrying an extended SQLite result code.
type codeErr int

func (e codeErr) Error() string     { return "sqlite error" }
func (e codeErr) Code() int         { return int(e) & 0xff }
func (e codeErr) ExtendedCode() int { return int(e) }

// TestNormalizeError_Codes pins the extended-code mapping, including the codes
// whose primary code alone would pick the wrong sentinel: SQLITE_BUSY_SNAPSHOT is
// a snapshot conflict (serialization), not a lock wait. BUSY and LOCKED are lock
// waits that outlasted the busy timeout.
func TestNormalizeError_Codes(t *testing.T) {
	cases := []struct {
		name string
		code int
		want error
	}{
		{"CONSTRAINT_UNIQUE", 2067, liteorm.ErrUnique},
		{"CONSTRAINT_PRIMARYKEY", 1555, liteorm.ErrUnique},
		{"CONSTRAINT_ROWID", 2579, liteorm.ErrUnique},
		{"CONSTRAINT_FOREIGNKEY", 787, liteorm.ErrForeignKey},
		{"CONSTRAINT_NOTNULL", 1299, liteorm.ErrNotNull},
		{"CONSTRAINT_CHECK", 275, liteorm.ErrCheck},
		{"BUSY", 5, liteorm.ErrLockTimeout},
		{"BUSY_RECOVERY", 261, liteorm.ErrLockTimeout},
		{"LOCKED", 6, liteorm.ErrLockTimeout},
		{"LOCKED_SHAREDCACHE", 262, liteorm.ErrLockTimeout},
		{"BUSY_TIMEOUT", 773, liteorm.ErrLockTimeout},
		{"BUSY_SNAPSHOT", 517, liteorm.ErrSerialization},
		{"READONLY", 8, liteorm.ErrReadOnly},
		{"READONLY_RECOVERY", 264, liteorm.ErrReadOnly},
		{"READONLY_CANTLOCK", 520, liteorm.ErrReadOnly},
		{"READONLY_ROLLBACK", 776, liteorm.ErrReadOnly},
		{"READONLY_DBMOVED", 1032, liteorm.ErrReadOnly},
		{"READONLY_CANTINIT", 1288, liteorm.ErrReadOnly},
		{"READONLY_DIRECTORY", 1544, liteorm.ErrReadOnly},
		{"AUTH", 23, liteorm.ErrPermission},
		{"AUTH_USER", 279, liteorm.ErrPermission},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := normalizeError(codeErr(c.code))
			if !errors.Is(err, c.want) {
				t.Fatalf("code %d: err = %v, want %v", c.code, err, c.want)
			}
			if want := c.want.Error() + ": " + codeErr(c.code).Error(); err.Error() != want {
				t.Fatalf("code %d: message %q, want %q", c.code, err.Error(), want)
			}
			if _, ok := errors.AsType[codeErr](err); !ok {
				t.Fatalf("code %d: driver error not reachable via errors.As", c.code)
			}
		})
	}
	if err := normalizeError(codeErr(517)); errors.Is(err, liteorm.ErrDeadlock) || errors.Is(err, liteorm.ErrLockTimeout) {
		t.Fatal("BUSY_SNAPSHOT must map to ErrSerialization only")
	}
}

// TestLostCode: a number at the end of a message is a result code only behind the text that
// SQLite gives that code, and only where the error has no more than the primary one.
func TestLostCode(t *testing.T) {
	for _, c := range []struct {
		ext  int
		msg  string
		want int
	}{
		{5, "database is locked (517)", 517},
		{5, "database is locked (517) (SQLITE_BUSY)", 517},
		{5, "database is locked (5) (SQLITE_BUSY)", 5},
		{19, "constraint failed: UNIQUE constraint failed: t.rowid (2579)", 2579},
		{19, "constraint failed: FOREIGN KEY constraint failed (1811)", 1811},
		{19, "constraint failed: UNIQUE constraint failed: t.rowid (2579) (1811)", 1811},
		{19, "constraint failed: taken (2579)", 19},
		{19, "constraint failed: taken (787)", 19}, // the server has a name for 787
		{19, "taken (1811)", 19},
		{19, "constraint failed: taken (517)", 19},
		{1, "database is locked (517)", 1},
		{2067, "constraint failed: UNIQUE constraint failed: t.a (1811)", 2067},
	} {
		if got := lostCode(c.ext, c.msg); got != c.want {
			t.Errorf("lostCode(%d, %q) = %d, want %d", c.ext, c.msg, got, c.want)
		}
	}
}
