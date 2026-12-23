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
	calls  int
	limits PoolLimits
}

func (c *sizerConn) SizePool(limits PoolLimits) {
	c.calls++
	c.limits = limits
}

// TestWithPool: New hands WithPool's limits to a PoolSizer backend, a negative
// one as zero (the driver default), and does not size the pool without the
// option. The last WithPool wins, whole.
func TestWithPool(t *testing.T) {
	c := &sizerConn{}
	want := PoolLimits{MaxOpen: 8, MaxIdle: 3, MaxIdleTime: time.Minute}
	New(c, sqlgen.MySQL, WithPool(PoolLimits{MaxOpen: 1, MaxIdle: 1, MaxLifetime: time.Second}), WithPool(want))
	if c.calls != 1 || c.limits != want {
		t.Fatalf("SizePool calls = %d with %+v, want one call with %+v", c.calls, c.limits, want)
	}

	c = &sizerConn{}
	New(c, sqlgen.MySQL, WithPool(PoolLimits{MaxOpen: -1, MaxIdle: -2, MaxLifetime: -time.Second, MaxIdleTime: -1}))
	if c.calls != 1 || c.limits != (PoolLimits{}) {
		t.Fatalf("negative values: SizePool got %+v, want zeros", c.limits)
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
	New(noTxConn{}, sqlgen.MySQL, WithLogger(log), WithPool(PoolLimits{MaxOpen: 4}))
	if !strings.Contains(buf.String(), "level=WARN") || !strings.Contains(buf.String(), "WithPool") {
		t.Fatalf("log = %q, want a warning naming WithPool", buf.String())
	}
	buf.Reset()
	New(noTxConn{}, sqlgen.MySQL, WithLogger(log))
	if buf.Len() != 0 {
		t.Fatalf("log = %q, want nothing without WithPool", buf.String())
	}
}
