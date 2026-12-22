package sqladapter

import (
	"database/sql"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestTxOpts(t *testing.T) {
	for _, tc := range []struct {
		in   liteorm.TxOptions
		want sql.TxOptions
	}{
		{liteorm.TxOptions{}, sql.TxOptions{Isolation: sql.LevelDefault}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelDefault}, sql.TxOptions{Isolation: sql.LevelDefault}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable}, sql.TxOptions{Isolation: sql.LevelSerializable}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelRepeatableRead}, sql.TxOptions{Isolation: sql.LevelRepeatableRead}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelReadCommitted}, sql.TxOptions{Isolation: sql.LevelReadCommitted}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelReadUncommitted}, sql.TxOptions{Isolation: sql.LevelReadUncommitted}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable, ReadOnly: true}, sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: true}},
	} {
		got, err := txOpts(sqlgen.MySQL, tc.in)
		if err != nil {
			t.Errorf("%+v: %v", tc.in, err)
			continue
		}
		if *got != tc.want {
			t.Errorf("%+v: got %+v, want %+v", tc.in, *got, tc.want)
		}
	}
}

func TestTxOpts_Rejects(t *testing.T) {
	for _, in := range []liteorm.TxOptions{
		{IsoLevel: "bogus"},
		{IsoLevel: "SERIALIZABLE"},
		{IsoLevel: "SNAPSHOT"},
		{Deferrable: true},
		{IsoLevel: liteorm.LevelSerializable, ReadOnly: true, Deferrable: true},
	} {
		if got, err := txOpts(sqlgen.SQLite, in); err == nil {
			t.Errorf("%+v: got %+v, want an error", in, *got)
		}
	}
}

// TestTxOpts_Snapshot: LevelSnapshot maps to database/sql's snapshot level on
// a dialect with FeatSnapshotIsolation (SQL Server) and is a "not supported"
// error from BeginTx on the others.
func TestTxOpts_Snapshot(t *testing.T) {
	got, err := txOpts(sqlgen.MSSQL, liteorm.TxOptions{IsoLevel: liteorm.LevelSnapshot})
	if err != nil {
		t.Fatalf("mssql: %v", err)
	}
	if want := (sql.TxOptions{Isolation: sql.LevelSnapshot}); *got != want {
		t.Errorf("mssql: got %+v, want %+v", *got, want)
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL, sqlgen.MySQLWithoutFunctionalIndexes} {
		got, err := txOpts(d, liteorm.TxOptions{IsoLevel: liteorm.LevelSnapshot})
		if err == nil {
			t.Errorf("%s: got %+v, want an error", d.Name(), *got)
			continue
		}
		if !strings.Contains(err.Error(), "not supported on "+d.Name()) {
			t.Errorf("%s: err = %v, want it to say snapshot isolation is not supported", d.Name(), err)
		}
	}
}
