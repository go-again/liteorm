package conformance_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// The models of rfk_parent add a column, an index, the unique index the foreign key
// lacks, or that index and a column.
type (
	rfkColumn struct {
		ID    int64
		Code  string `gorm:"type:varchar(20);not null;index:rfk_code"`
		Added *int64
	}
	rfkIndex struct {
		ID   int64  `gorm:"index:rfk_pair"`
		Code string `gorm:"type:varchar(20);not null;index:rfk_code;index:rfk_pair"`
	}
	rfkUnique struct {
		ID   int64
		Code string `gorm:"type:varchar(20);not null;index:rfk_code;uniqueIndex:rfk_unique"`
	}
	rfkUniqueAndColumn struct {
		ID    int64
		Code  string `gorm:"type:varchar(20);not null;uniqueIndex:rfk_unique"`
		Added *int64
	}
	rfkRenamed struct {
		ID   int64
		Code string `gorm:"type:varchar(20);not null"`
	}
	rfkChild struct {
		ID    int64
		Code  *string `gorm:"type:varchar(20)"`
		Added *int64
	}
)

func (rfkColumn) TableName() string          { return "rfk_parent" }
func (rfkIndex) TableName() string           { return "rfk_parent" }
func (rfkUnique) TableName() string          { return "rfk_parent" }
func (rfkUniqueAndColumn) TableName() string { return "rfk_parent" }
func (rfkRenamed) TableName() string         { return "rfk_renamed" }
func (rfkChild) TableName() string           { return "rfk_child" }

// withPlainForeignKeys runs fn on a connection that takes a foreign key to columns
// without a unique index, and reports whether the server restricts them otherwise.
func withPlainForeignKeys(t *testing.T, db *liteorm.DB, fn func(*liteorm.DB)) (restricts bool) {
	t.Helper()
	ctx := context.Background()
	if err := db.RunPinned(ctx, func(p *liteorm.DB) error {
		var name, value string
		if p.QueryRowContext(ctx, "SHOW VARIABLES LIKE 'restrict_fk_on_non_standard_key'").Scan(&name, &value) == nil {
			restricts = value == "ON"
			execAll(t, p, "SET SESSION restrict_fk_on_non_standard_key = OFF")
			defer execAll(t, p, "SET SESSION restrict_fk_on_non_standard_key = "+value)
		}
		fn(p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return restricts
}

// TestChangeTableOfRestrictedForeignKey: a server that restricts foreign keys to
// unique indexes refuses to change a table that one references without. AutoMigrate
// says so before it changes anything, naming the foreign key, unless the change is
// the missing index. With the restriction off, on a server without one, and on the
// table that has the foreign key, every change goes ahead.
func TestChangeTableOfRestrictedForeignKey(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "rfk.db"), log.options()...) {
		db := b.db
		if !db.Dialect().Features().Has(dialect.FeatAlterTableIndexes) {
			continue // the server takes no such foreign key
		}
		drop := func() { dropTables(t, db, "rfk_child", "rfk_parent", "rfk_renamed") }
		t.Cleanup(drop)
		setup := func(t *testing.T) (restricts bool) {
			drop()
			return withPlainForeignKeys(t, db, func(p *liteorm.DB) {
				execAll(t, p, "CREATE TABLE rfk_parent (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20) NOT NULL, KEY rfk_code (code))",
					"CREATE TABLE rfk_child (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20), CONSTRAINT rfk_fk FOREIGN KEY (code) REFERENCES rfk_parent (code))")
			})
		}
		for _, c := range []struct {
			name    string
			blocked bool // on a server that restricts such foreign keys
			migrate func(context.Context, liteorm.Session, ...orm.MigrateOption) error
			opts    []orm.MigrateOption
		}{
			{"Column", true, orm.AutoMigrate[rfkColumn], nil},
			{"Index", true, orm.AutoMigrate[rfkIndex], nil},
			{"MissingUniqueIndex", false, orm.AutoMigrate[rfkUnique], nil},
			{"MissingUniqueIndexAndColumn", true, orm.AutoMigrate[rfkUniqueAndColumn], nil},
			{"Rename", true, orm.AutoMigrate[rfkRenamed], []orm.MigrateOption{orm.WithPreviousTableNames("rfk_parent")}},
			{"ReferencingTable", false, orm.AutoMigrate[rfkChild], nil},
		} {
			t.Run(string(b.id)+"/"+c.name, func(t *testing.T) {
				restricts := setup(t)
				log.execs = nil
				err := c.migrate(ctx, db, c.opts...)
				if !restricts || !c.blocked {
					if err != nil {
						t.Errorf("AutoMigrate = %v, want no error", err)
					}
					return
				}
				for _, part := range []string{"rfk_parent", "foreign key rfk_fk of table rfk_child references (code)", "create that unique index or drop the foreign key first"} {
					if !strings.Contains(errText(err), part) {
						t.Errorf("AutoMigrate = %v, want an error saying %q", err, part)
					}
				}
				for _, stmt := range log.execs {
					if strings.Contains(stmt, "rfk_") {
						t.Errorf("a refused call ran %s", stmt)
					}
				}
				withPlainForeignKeys(t, db, func(p *liteorm.DB) {
					if err := c.migrate(ctx, p, c.opts...); err != nil {
						t.Errorf("with the restriction off, AutoMigrate = %v", err)
					}
				})
			})
		}
		t.Run(string(b.id)+"/Settled", func(t *testing.T) { // a table that needs no change is not refused
			setup(t)
			execAll(t, db, "DROP TABLE rfk_child", "DROP TABLE rfk_parent")
			if err := orm.AutoMigrate[rfkIndex](ctx, db); err != nil {
				t.Fatal(err)
			}
			withPlainForeignKeys(t, db, func(p *liteorm.DB) {
				execAll(t, p, "CREATE TABLE rfk_child (id BIGINT NOT NULL PRIMARY KEY, code VARCHAR(20), CONSTRAINT rfk_fk FOREIGN KEY (code) REFERENCES rfk_parent (code))")
			})
			wantSettled[rfkIndex](t, db, &log)
		})
	}
}
