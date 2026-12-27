package mysql

import (
	"errors"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"
	liteorm "liteorm.org"
)

func TestNormalizeError(t *testing.T) {
	cases := []struct {
		num  uint16
		want error
	}{
		{1062, liteorm.ErrUnique},
		{1452, liteorm.ErrForeignKey},
		{1451, liteorm.ErrForeignKey},
		{1048, liteorm.ErrNotNull},
		{1364, liteorm.ErrNotNull},
		{3819, liteorm.ErrCheck},
		{4025, liteorm.ErrCheck},
		{1213, liteorm.ErrDeadlock},
		{1020, liteorm.ErrSerialization},
		{1205, liteorm.ErrLockTimeout},
		{3572, liteorm.ErrLockTimeout},
		{1792, liteorm.ErrReadOnly},
		{1836, liteorm.ErrReadOnly},
		{1874, liteorm.ErrReadOnly},
		{1044, liteorm.ErrPermission},
		{1142, liteorm.ErrPermission},
		{1143, liteorm.ErrPermission},
		{1227, liteorm.ErrPermission},
		{1370, liteorm.ErrPermission},
		{1045, liteorm.ErrAuthentication},
		{1698, liteorm.ErrAuthentication},
	}
	// A lock wait timeout is not a deadlock: only the deadlock code maps to ErrDeadlock.
	if got := normalizeError(&mysqldriver.MySQLError{Number: 1205}); errors.Is(got, liteorm.ErrDeadlock) {
		t.Error("1205 (lock wait timeout) must not map to ErrDeadlock")
	}
	for _, c := range cases {
		drv := &mysqldriver.MySQLError{Number: c.num, Message: "x"}
		got := normalizeError(drv)
		if !errors.Is(got, c.want) {
			t.Errorf("number %d → %v, want errors.Is %v", c.num, got, c.want)
		}
		if want := c.want.Error() + ": " + drv.Error(); got.Error() != want {
			t.Errorf("number %d: message %q, want %q", c.num, got.Error(), want)
		}
	}
	// 1290 names the server option that refused the statement; only the
	// read-only options mean a read-only server.
	for _, msg := range []string{
		"The MySQL server is running with the --read-only option so it cannot execute this statement",
		"The MySQL server is running with the --super-read-only option so it cannot execute this statement",
		"The MariaDB server is running with the --read-only option so it cannot execute this statement",
	} {
		if got := normalizeError(&mysqldriver.MySQLError{Number: 1290, Message: msg}); !errors.Is(got, liteorm.ErrReadOnly) {
			t.Errorf("1290 %q → %v, want ErrReadOnly", msg, got)
		}
	}
	if got := normalizeError(&mysqldriver.MySQLError{Number: 1290, Message: "The MySQL server is running with the --secure-file-priv option so it cannot execute this statement"}); errors.Is(got, liteorm.ErrReadOnly) {
		t.Error("1290 for --secure-file-priv must not map to ErrReadOnly")
	}
	// Only 1290 names an option; another error may quote the same words.
	if got := normalizeError(&mysqldriver.MySQLError{Number: 1064, Message: "You have an error in your SQL syntax near 'the --read-only option'"}); errors.Is(got, liteorm.ErrReadOnly) {
		t.Error("1064 must not map to ErrReadOnly, whatever its message says")
	}
	var back *mysqldriver.MySQLError
	if !errors.As(normalizeError(&mysqldriver.MySQLError{Number: 1792}), &back) || back.Number != 1792 {
		t.Error("1792: driver error not reachable via errors.As")
	}
	if normalizeError(nil) != nil {
		t.Error("nil must stay nil")
	}
	other := errors.New("boom")
	if !errors.Is(normalizeError(other), other) {
		t.Error("a non-driver error must pass through unchanged")
	}
	// an unmapped MySQL number passes through as-is.
	if got := normalizeError(&mysqldriver.MySQLError{Number: 9999}); errors.Is(got, liteorm.ErrUnique) {
		t.Error("unmapped number must not map to a sentinel")
	}
}
