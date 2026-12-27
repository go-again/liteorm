package query

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// optionalLockSession is a fakeSession with the WithOptionalRowLocks setting.
type optionalLockSession struct {
	*fakeSession
	optional bool
}

func (s optionalLockSession) OptionalRowLocks() bool { return s.optional }

// TestOptionalRowLocks: a session that says row locks are optional leaves them out where
// the dialect has none, in every place a lock may stand, and nowhere else.
func TestOptionalRowLocks(t *testing.T) {
	ctx := context.Background()
	on := func(d dialect.Dialect, optional bool) (*SelectBuilder[tuser], *fakeSession) {
		fs := &fakeSession{d: d, result: func(string, []any) *fakeRows { return keyRows("id", 1) }}
		return Select[tuser](optionalLockSession{fs, optional}).Filter(Col[int64]("id").Eq(1)), fs
	}
	locks := map[string]func(*SelectBuilder[tuser]) *SelectBuilder[tuser]{
		"ForUpdate":      (*SelectBuilder[tuser]).ForUpdate,
		"ForNoKeyUpdate": (*SelectBuilder[tuser]).ForNoKeyUpdate,
		"ForKeyShare":    (*SelectBuilder[tuser]).ForKeyShare,
		"ForShare":       (*SelectBuilder[tuser]).ForShare,
		"SkipLocked":     (*SelectBuilder[tuser]).SkipLocked,
		"NoWait":         (*SelectBuilder[tuser]).NoWait,
		"ForUpdate of a union": func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] {
			o, _ := on(sqlgen.SQLite, true)
			return b.Union(o).ForUpdate()
		},
		"ForUpdate in a derived": func(b *SelectBuilder[tuser]) *SelectBuilder[tuser] {
			return FromSubquery[tuser](b.core.sess, "u", b.ForUpdate())
		},
	}
	for name, lock := range locks {
		b, _ := on(sqlgen.SQLite, true)
		sql, _, err := lock(b).buildSQL()
		if err != nil || strings.Contains(sql, "FOR ") || strings.Contains(sql, "LOCK") {
			t.Errorf("%s with the setting: %s, %v", name, sql, err)
		}
		b, _ = on(sqlgen.SQLite, false)
		if _, _, err := lock(b).buildSQL(); !errors.Is(err, liteorm.ErrUnsupported) {
			t.Errorf("%s without the setting: %v, want ErrUnsupported", name, err)
		}
	}
	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		b, _ := on(d, true)
		if sql, _, err := b.ForUpdate().buildSQL(); err != nil || !strings.Contains(sql, "UPD") {
			t.Errorf("%s has row locks, and the setting left one out: %s, %v", d.Name(), sql, err)
		}
	}

	// Exists runs; what refuses a lock on a server refuses it here, in the same words.
	b, fs := on(sqlgen.SQLite, true)
	if found, err := b.ForUpdate().Exists(ctx); err != nil || !found || !strings.HasPrefix(fs.queries[0], "SELECT 1 FROM") {
		t.Errorf("Exists: %v, %v, %v", found, err, fs.queries)
	}
	for name, run := range map[string]func(*SelectBuilder[tuser]) error{
		"Count": func(b *SelectBuilder[tuser]) error { _, err := b.ForUpdate().Count(ctx); return err },
		"Sum":   func(b *SelectBuilder[tuser]) error { _, err := Sum(ctx, b.NoWait(), Col[int]("age")); return err },
		"CountCol": func(b *SelectBuilder[tuser]) error {
			_, err := CountCol(ctx, b.ForShare(), Col[int]("age"))
			return err
		},
		"arm": func(b *SelectBuilder[tuser]) error {
			_, _, err := Select[tuser](b.core.sess).Union(b.ForUpdate()).buildSQL()
			return err
		},
	} {
		lite, fs := on(sqlgen.SQLite, true)
		server, _ := on(sqlgen.Postgres, true)
		err, want := run(lite), run(server)
		if err == nil || want == nil || err.Error() != want.Error() || len(fs.queries) != 0 {
			t.Errorf("%s: %v on SQLite after %d statements, %v on Postgres", name, err, len(fs.queries), want)
		}
	}
}
