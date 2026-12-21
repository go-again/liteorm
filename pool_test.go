package liteorm

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// sizerConn is a Querier whose pool records the sizing New asks for.
type sizerConn struct {
	noTxConn
	calls            int
	maxOpen, maxIdle int
	maxLifetime      time.Duration
}

func (c *sizerConn) SizePool(maxOpen, maxIdle int, maxLifetime time.Duration) {
	c.calls++
	c.maxOpen, c.maxIdle, c.maxLifetime = maxOpen, maxIdle, maxLifetime
}

// TestWithPool: New hands WithPool's values to a PoolSizer backend, a negative
// value as zero (the driver default), and does not size the pool without the
// option. The last WithPool wins.
func TestWithPool(t *testing.T) {
	c := &sizerConn{}
	New(c, sqlgen.MySQL, WithPool(1, 1, time.Second), WithPool(8, 3, time.Minute))
	if c.calls != 1 || c.maxOpen != 8 || c.maxIdle != 3 || c.maxLifetime != time.Minute {
		t.Fatalf("SizePool calls = %d with (%d, %d, %v), want one call with (8, 3, 1m)", c.calls, c.maxOpen, c.maxIdle, c.maxLifetime)
	}

	c = &sizerConn{}
	New(c, sqlgen.MySQL, WithPool(-1, -2, -time.Second))
	if c.calls != 1 || c.maxOpen != 0 || c.maxIdle != 0 || c.maxLifetime != 0 {
		t.Fatalf("negative values: SizePool got (%d, %d, %v), want zeros", c.maxOpen, c.maxIdle, c.maxLifetime)
	}

	c = &sizerConn{}
	New(c, sqlgen.MySQL)
	if c.calls != 0 {
		t.Fatalf("SizePool called %d times without WithPool", c.calls)
	}
}

// TestWithPool_UnsupportedBackendWarns: a backend that cannot size its pool
// logs a warning that WithPool has no effect, at a level a default logger shows.
func TestWithPool_UnsupportedBackendWarns(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	New(noTxConn{}, sqlgen.MySQL, WithLogger(log), WithPool(4, 0, 0))
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "WithPool") {
		t.Fatalf("log = %q, want a warning naming WithPool", buf.String())
	}
	buf.Reset()
	New(noTxConn{}, sqlgen.MySQL, WithLogger(log))
	if buf.Len() != 0 {
		t.Fatalf("log = %q, want nothing without WithPool", buf.String())
	}
}
