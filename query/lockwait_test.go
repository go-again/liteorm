package query

import (
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestLockWaitLastCallWins: a locking read has one wait policy, so when both
// SkipLocked and NoWait are called the later call decides the SQL, in either
// order, and the lock strength is kept.
func TestLockWaitLastCallWins(t *testing.T) {
	cases := []struct {
		name string
		b    func(*SelectBuilder[tuser]) *SelectBuilder[tuser]
		want string
	}{
		{"ForUpdate", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.ForUpdate() }, " FOR UPDATE"},
		{"SkipLocked", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.SkipLocked() }, " FOR UPDATE SKIP LOCKED"},
		{"NoWait", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.NoWait() }, " FOR UPDATE NOWAIT"},
		{"SkipLocked then NoWait", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.SkipLocked().NoWait() }, " FOR UPDATE NOWAIT"},
		{"NoWait then SkipLocked", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.NoWait().SkipLocked() }, " FOR UPDATE SKIP LOCKED"},
		{"ForShare NoWait then SkipLocked", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.ForShare().NoWait().SkipLocked() }, " FOR SHARE SKIP LOCKED"},
		{"ForNoKeyUpdate", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.ForNoKeyUpdate() }, " FOR NO KEY UPDATE"},
		{"SkipLocked then ForNoKeyUpdate", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.SkipLocked().ForNoKeyUpdate() }, " FOR NO KEY UPDATE SKIP LOCKED"},
		{"ForKeyShare", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.ForKeyShare() }, " FOR KEY SHARE"},
		{"SkipLocked then ForShare", func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] { return b.SkipLocked().ForShare() }, " FOR SHARE SKIP LOCKED"},
	}
	for _, c := range cases {
		q, _, err := c.b(Select[tuser](mockSession{d: sqlgen.Postgres})).buildSQL()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !strings.HasSuffix(q, c.want) {
			t.Errorf("%s: %q, want suffix %q", c.name, q, c.want)
		}
	}
}
