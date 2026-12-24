package conformance_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

// quotedKeyItem is a soft-delete model whose unique column and soft-delete
// column have a quote and a backslash in their names, so the live-rows index
// AutoMigrate builds for it (a functional index on MySQL, whose catalog reports
// the expression with its quotes escaped by backslashes) spells both.
type quotedKeyItem struct {
	ID        int64
	Code      string       `orm:"it's\\code,unique"`
	DeletedAt sql.NullTime `orm:"gone\\at's,soft_delete"`
}

func (quotedKeyItem) TableName() string { return "quoted_key_items" }

// TestQuotedKeyIndex: the indexes of a model whose column names hold a quote
// and a backslash match the ones AutoMigrate built, so a second AutoMigrate and
// Diff find nothing to change. On MySQL and MariaDB that holds under
// NO_BACKSLASH_ESCAPES too.
func TestQuotedKeyIndex(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	sessions := map[string]*liteorm.DB{}
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "qk.db"), log.options()...) {
		sessions[string(b.id)] = b.db
	}
	for _, s := range openBackslashSessions(t, log.options()...) {
		if s.plain {
			sessions[s.name] = s.db
		}
	}
	for name, db := range sessions {
		t.Run(name, func(t *testing.T) {
			dropTables(t, db, "quoted_key_items")
			t.Cleanup(func() { dropTables(t, db, "quoted_key_items") })
			if err := orm.AutoMigrate[quotedKeyItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			wantSettled[quotedKeyItem](t, db, &log)
		})
	}
}
