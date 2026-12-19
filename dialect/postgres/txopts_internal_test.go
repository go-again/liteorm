package postgres

import (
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
		{liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable}, pgx.TxOptions{IsoLevel: pgx.Serializable}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelRepeatableRead}, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelReadCommitted}, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}},
		{liteorm.TxOptions{IsoLevel: liteorm.LevelReadUncommitted}, pgx.TxOptions{IsoLevel: pgx.ReadUncommitted}},
		{liteorm.TxOptions{ReadOnly: true}, pgx.TxOptions{AccessMode: pgx.ReadOnly}},
		{
			liteorm.TxOptions{IsoLevel: liteorm.LevelSerializable, ReadOnly: true, Deferrable: true},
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
	for _, lvl := range []liteorm.IsoLevel{"bogus", "SERIALIZABLE", "snapshot"} {
		if _, err := pgTxOpts(liteorm.TxOptions{IsoLevel: lvl}); err == nil {
			t.Errorf("%q: want an error", lvl)
		}
	}
}
