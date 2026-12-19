package postgres_test

import (
	"context"
	"net"
	"testing"
	"time"

	"liteorm.org/dialect/postgres"
)

// TestOpen_Unreachable: Open connects before returning, so a server that cannot
// be reached is an error from Open rather than from the first statement.
func TestOpen_Unreachable(t *testing.T) {
	// Reserve a local port and close it, so nothing listens there.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := postgres.Open(ctx, "postgres://postgres:pw@"+addr+"/x?sslmode=disable&connect_timeout=5")
	if err == nil {
		_ = db.Close()
		t.Fatal("Open succeeded against an unreachable server")
	}
}

// TestOpen_BadDSN: a DSN that does not parse is an error from Open.
func TestOpen_BadDSN(t *testing.T) {
	if _, err := postgres.Open(context.Background(), "postgres://%zz"); err == nil {
		t.Fatal("Open accepted a malformed DSN")
	}
}
