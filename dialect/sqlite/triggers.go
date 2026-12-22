package sqlite

import (
	"context"
	"fmt"
	"strings"

	liteorm "liteorm.org"
)

// DropTriggers issues DROP TRIGGER IF EXISTS for each name, in order. A trigger
// that does not exist is skipped, so the call is idempotent and suits a startup
// or migration path that removes triggers by name, such as the sync triggers of
// a search index whose rows are about to be bulk-loaded (see search.Rebuild).
// Each name is quoted as an identifier by the dialect; an empty name stops
// the call with an error, after the names before it were dropped.
//
// Trigger DDL differs between backends, so this is a SQLite schema utility. It
// records nothing: for reviewable, versioned up/down changes use
// liteorm.org/migrate.
func DropTriggers(ctx context.Context, sess liteorm.Session, names ...string) error {
	d := sess.Dialect()
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("sqlite: DropTriggers: empty trigger name")
		}
		q := "DROP TRIGGER IF EXISTS " + string(d.QuoteIdent(nil, name))
		if _, err := sess.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("sqlite: DropTriggers: drop %s: %w", name, err)
		}
	}
	return nil
}
