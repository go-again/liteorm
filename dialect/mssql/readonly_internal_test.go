package mssql

import (
	"errors"
	"testing"

	liteorm "liteorm.org"
)

// TestCheckTxRefusesReadOnly: SQL Server has no read-only transactions, so a
// ReadOnly BeginTx is refused before the driver is asked, with an error that
// matches liteorm.ErrUnsupported.
func TestCheckTxRefusesReadOnly(t *testing.T) {
	err := checkTx(liteorm.TxOptions{ReadOnly: true})
	if !errors.Is(err, liteorm.ErrUnsupported) {
		t.Fatalf("checkTx(ReadOnly) = %v, want ErrUnsupported", err)
	}
	if err := checkTx(liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}); err != nil {
		t.Fatalf("checkTx(serializable) = %v, want nil", err)
	}
}
