package mssql

import (
	"errors"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"
	liteorm "liteorm.org"
)

func TestNormalizeError(t *testing.T) {
	check := func(num int32, msg string, want error) {
		t.Helper()
		drv := mssqldriver.Error{Number: num, Message: msg}
		got := normalizeError(drv)
		if !errors.Is(got, want) {
			t.Errorf("number %d (%q) → %v, want errors.Is %v", num, msg, got, want)
		}
		if w := want.Error() + ": " + drv.Error(); got.Error() != w {
			t.Errorf("number %d: message %q, want %q", num, got.Error(), w)
		}
	}
	check(2627, "", liteorm.ErrUnique)
	check(2601, "", liteorm.ErrUnique)
	check(1505, "", liteorm.ErrUnique)
	check(515, "", liteorm.ErrNotNull)
	check(1205, "", liteorm.ErrDeadlock)
	check(1222, "Lock request time out period exceeded.", liteorm.ErrLockTimeout)
	if errors.Is(normalizeError(mssqldriver.Error{Number: 1222}), liteorm.ErrDeadlock) {
		t.Error("1222 (lock request timeout) must not map to ErrDeadlock")
	}
	check(3960, "Snapshot isolation transaction aborted due to update conflict.", liteorm.ErrSerialization)
	check(3961, "Snapshot isolation transaction failed in database because the object accessed by the statement has been modified by a DDL statement in another concurrent transaction since the start of this transaction.", liteorm.ErrSerialization)
	if errors.Is(normalizeError(mssqldriver.Error{Number: 3966}), liteorm.ErrSerialization) {
		t.Error("3966 (version store shrunk) is a resource failure, not a serialization conflict")
	}
	check(3906, "Failed to update database \"app\" because the database is read-only.", liteorm.ErrReadOnly)
	var back mssqldriver.Error
	if !errors.As(normalizeError(mssqldriver.Error{Number: 3906}), &back) || back.Number != 3906 {
		t.Error("3906: driver error not reachable via errors.As")
	}
	for _, n := range []int32{229, 230, 262, 297, 300, 916, 15247} {
		check(n, "permission denied", liteorm.ErrPermission)
	}
	check(18456, "Login failed for user 'app'.", liteorm.ErrAuthentication)
	// The message says that the object is missing or the permission is.
	if err := normalizeError(mssqldriver.Error{Number: 3701}); errors.Is(err, liteorm.ErrPermission) {
		t.Error("3701 (cannot drop: missing or no permission) must not map to ErrPermission")
	}
	check(547, "The INSERT statement conflicted with the CHECK constraint", liteorm.ErrCheck)
	check(547, "The INSERT statement conflicted with the FOREIGN KEY constraint", liteorm.ErrForeignKey)
	check(547, `The INSERT statement conflicted with the FOREIGN KEY constraint "FK_CHECK_x". The conflict occurred in database "db", table "dbo.p", column 'id'.`, liteorm.ErrForeignKey)
	check(547, `The DELETE statement conflicted with the REFERENCE constraint "ck_CHECK". The conflict occurred in database "CHECK", table "dbo.c", column 'pid'.`, liteorm.ErrForeignKey)
	check(547, `The INSERT statement conflicted with the CHECK constraint "ck_FOREIGN KEY". The conflict occurred in database "REFERENCE", table "dbo.c", column 'n'.`, liteorm.ErrCheck)
	check(547, `Die INSERT-Anweisung steht in Konflikt mit der CHECK-Einschränkung "FK_x". Der Konflikt trat in der db-Datenbank, Tabelle "dbo.c", column 'n' auf.`, liteorm.ErrCheck)
	check(547, `INSERT 语句与 FOREIGN KEY 约束"CK_x"冲突。该冲突发生于数据库"db"，表"dbo.p", column 'id'。`, liteorm.ErrForeignKey)

	// 1750 says to look at the error before it, which may follow others.
	refused := mssqldriver.Error{Number: 1750, Message: "Could not create constraint or index. See previous errors."}
	duplicate := mssqldriver.Error{Number: 1505, Message: "The CREATE UNIQUE INDEX statement terminated because a duplicate key was found for the object name 'dbo.t' and the index name 'ux'. The duplicate key value is (1)."}
	refused.All = []mssqldriver.Error{{Number: 547}, duplicate, refused}
	err := normalizeError(refused)
	if v, _ := liteorm.ViolationOf(err); !errors.Is(err, liteorm.ErrUnique) || v.Table != "t" || v.Constraint != "ux" {
		t.Errorf("1750 after 1505 → %v, %+v; want ErrUnique for ux", err, v)
	}
	if !errors.As(err, &back) || back.Number != 1750 || err.Error() != liteorm.ErrUnique.Error()+": "+refused.Error() {
		t.Errorf("1750 after 1505: the driver's error is out of reach in %v", err)
	}
	refused.All = []mssqldriver.Error{duplicate, {Number: 1778}, refused}
	if _, ok := liteorm.ViolationOf(normalizeError(refused)); ok {
		t.Error("1750 after 1778 (columns of two types) must not map to a constraint")
	}
	refused.All = nil
	if err := normalizeError(refused); err.Error() != refused.Error() {
		t.Errorf("1750 alone → %v", err)
	}

	if normalizeError(nil) != nil {
		t.Error("nil must stay nil")
	}
	other := errors.New("boom")
	if !errors.Is(normalizeError(other), other) {
		t.Error("a non-driver error must pass through unchanged")
	}
}
