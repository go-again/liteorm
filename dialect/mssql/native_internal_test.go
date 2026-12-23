package mssql

import (
	"database/sql"
	"database/sql/driver"
	"testing"

	mssqldriver "github.com/microsoft/go-mssqldb"

	"liteorm.org/internal/typedarg"
)

// TestNativeValuer: only the types whose SQL type the Value does not tell reach
// the driver as themselves.
func TestNativeValuer(t *testing.T) {
	for _, c := range []struct {
		v    driver.Valuer
		want bool
	}{
		{sql.NullByte{}, true},
		{sql.NullInt16{}, true},
		{sql.NullInt32{}, true},
		{mssqldriver.UniqueIdentifier{}, true},
		{mssqldriver.NullUniqueIdentifier{}, true},
		{typedarg.Arg{Kind: typedarg.VarChar, V: "x"}, true},
		{sql.NullInt64{}, false},
		{sql.NullString{}, false},
		{sql.Null[int32]{}, false},
	} {
		if got := nativeValuer(c.v); got != c.want {
			t.Errorf("nativeValuer(%T) = %v, want %v", c.v, got, c.want)
		}
	}
}
