package conformance_test

import (
	"context"
	"path/filepath"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
)

type escItem struct {
	ID   int64
	Path string `gorm:"index:esc_backslash,where:path <> E'a\\\\b'"`
	Name string `gorm:"index:esc_quote,where:name <> E'it\\'s' AND name NOT LIKE E'x\\\\_%'"`
	Note string `gorm:"index:esc_chars,where:note IN (E'tab\\tline\\n'\\, E'\\u00e9\\x41\\102'\\, 'plain')"`
}

func (escItem) TableName() string { return "esc_item" }

// TestEscapeStringPredicate: an index predicate written with E'…' matches the
// index it builds, although the catalog reports the strings as plain literals.
func TestEscapeStringPredicate(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "esc.db"), log.options()...) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatEscapeString) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "esc_item")
			t.Cleanup(func() { dropTables(t, db, "esc_item") })
			if err := orm.AutoMigrate[escItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			if live := indexNames(t, db, "esc_item"); len(live) != 3 {
				t.Fatalf("indexes %+v, want three", live)
			}
			wantSettled[escItem](t, db, &log)
		})
	}
}
