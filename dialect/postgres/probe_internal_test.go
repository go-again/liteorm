package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"liteorm.org/dialect"
)

// versionServer answers the version probe with version, or with err.
type versionServer struct {
	version int
	err     error
}

func (s versionServer) QueryRow(context.Context, string, ...any) pgx.Row { return s }

func (s versionServer) Scan(dest ...any) error {
	if s.err == nil {
		*dest[0].(*int) = s.version
	}
	return s.err
}

// TestProbeDialect: only a server that can return the old rows of an UPDATE gets
// the flag for it; the other features don't depend on the answer, and a failed
// probe reports its error and leaves the flag out.
func TestProbeDialect(t *testing.T) {
	failed := errors.New("no answer")
	for _, c := range []struct {
		server versionServer
		want   bool
	}{
		{versionServer{version: 140012}, false},
		{versionServer{version: 170006}, false},
		{versionServer{version: 180000}, true},
		{versionServer{version: 190001}, true},
		{versionServer{version: 180000, err: failed}, false},
	} {
		d, err := probeDialect(t.Context(), c.server)
		if !errors.Is(err, c.server.err) {
			t.Errorf("%+v: err = %v", c.server, err)
		}
		f := d.Features()
		if got := f.Has(dialect.FeatReturningOld); got != c.want {
			t.Errorf("%+v: FeatReturningOld = %v, want %v", c.server, got, c.want)
		}
		if !f.Has(dialect.FeatReturning | dialect.FeatSkipLocked) {
			t.Errorf("%+v: lost a feature every version has: %b", c.server, f)
		}
	}
}
