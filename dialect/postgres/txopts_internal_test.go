package postgres

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	liteorm "liteorm.org"
)

func TestPgTxOpts(t *testing.T) {
	for _, tc := range []struct {
		in   liteorm.TxOptions
		want pgx.TxOptions
	}{
		{liteorm.TxOptions{}, pgx.TxOptions{}},
		{liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable}, pgx.TxOptions{IsoLevel: pgx.Serializable}},
		{liteorm.TxOptions{IsoLevel: liteorm.IsoRepeatableRead}, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}},
		{liteorm.TxOptions{IsoLevel: liteorm.IsoReadCommitted}, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}},
		{liteorm.TxOptions{IsoLevel: liteorm.IsoReadUncommitted}, pgx.TxOptions{IsoLevel: pgx.ReadUncommitted}},
		{liteorm.TxOptions{ReadOnly: true}, pgx.TxOptions{AccessMode: pgx.ReadOnly}},
		{
			liteorm.TxOptions{IsoLevel: liteorm.IsoSerializable, ReadOnly: true, Deferrable: true},
			pgx.TxOptions{IsoLevel: pgx.Serializable, AccessMode: pgx.ReadOnly, DeferrableMode: pgx.Deferrable},
		},
	} {
		got, err := pgTxOpts(tc.in)
		if err != nil {
			t.Errorf("%+v: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%+v: got %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestPgTxOpts_UnknownLevel(t *testing.T) {
	for _, lvl := range []liteorm.IsoLevel{"bogus", "SERIALIZABLE", "SNAPSHOT"} {
		if _, err := pgTxOpts(liteorm.TxOptions{IsoLevel: lvl}); err == nil {
			t.Errorf("%q: want an error", lvl)
		}
	}
}

// TestPgTxOpts_Snapshot: Postgres has no SNAPSHOT level apart from the
// standard ones, so IsoSnapshot is a "not supported" error.
func TestPgTxOpts_Snapshot(t *testing.T) {
	_, err := pgTxOpts(liteorm.TxOptions{IsoLevel: liteorm.IsoSnapshot})
	if err == nil || !strings.Contains(err.Error(), "postgres: snapshot isolation is not supported") {
		t.Fatalf("err = %v, want postgres: snapshot isolation is not supported", err)
	}
	if !errors.Is(err, liteorm.ErrUnsupported) {
		t.Errorf("err = %v, want it to match liteorm.ErrUnsupported", err)
	}
}
