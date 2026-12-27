package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ilxBare is the ilx_item table without indexes.
type ilxBare struct {
	ID        int64
	Owner     int64
	Subject   *string `orm:"subject,type:text"`
	Sort      string  `gorm:"type:bytes"`
	Code      string  `gorm:"type:varchar(20)"`
	DeletedAt sql.NullTime
}

func (ilxBare) TableName() string { return "ilx_item" }

// ilxItem indexes a prefix of a text column alone, of a binary column in a composite
// index, and of a column whose type is no longer than the prefix.
type ilxItem struct {
	ID        int64
	Owner     int64   `gorm:"uniqueIndex:ilx_owner_sort,priority:1"`
	Subject   *string `gorm:"type:text;uniqueIndex:ilx_subject,length:12"`
	Sort      string  `gorm:"type:bytes;uniqueIndex:ilx_owner_sort,priority:2,length:8"`
	Code      string  `gorm:"type:varchar(20);index:ilx_code,length:20"`
	DeletedAt sql.NullTime
}

func (ilxItem) TableName() string { return "ilx_item" }

// ilxNative is ilxItem with orm tags.
type ilxNative struct {
	ID        int64
	Owner     int64   `orm:"owner,uniqueindex:ilx_owner_sort:1"`
	Subject   *string `orm:"subject,type:text,uniqueindex:ilx_subject:length=12"`
	Sort      string  `gorm:"type:bytes;uniqueIndex:ilx_owner_sort,priority:2,length:8"`
	Code      string  `orm:"code,type:varchar(20),index:ilx_code:length=20"`
	DeletedAt sql.NullTime
}

func (ilxNative) TableName() string { return "ilx_item" }

// ilxLonger asks for longer prefixes than ilxItem.
type ilxLonger struct {
	ID        int64
	Owner     int64   `gorm:"uniqueIndex:ilx_owner_sort,priority:1"`
	Subject   *string `gorm:"type:text;uniqueIndex:ilx_subject,length:16"`
	Sort      string  `gorm:"type:bytes;uniqueIndex:ilx_owner_sort,priority:2,length:10"`
	Code      string  `gorm:"type:varchar(20);index:ilx_code,length:10"`
	DeletedAt sql.NullTime
}

func (ilxLonger) TableName() string { return "ilx_item" }

// ilxSoft scopes a unique prefix index to the live rows.
type ilxSoft struct {
	ID        int64
	Owner     int64
	Subject   *string      `gorm:"type:text;uniqueIndex:ilx_subject,length:12"`
	Sort      string       `gorm:"type:bytes"`
	Code      string       `gorm:"type:varchar(20)"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ilxSoft) TableName() string { return "ilx_item" }

func ilxCreate[T any](t *testing.T, db *liteorm.DB) {
	t.Helper()
	dropTables(t, db, "ilx_item")
	if err := orm.AutoMigrate[T](context.Background(), db); err != nil {
		t.Fatal(err)
	}
}

// TestIndexPrefixLength: an index's length option builds a prefix index where the
// server has those and an ordinary index elsewhere. AutoMigrate settles on either,
// adopts an equal live index and reports one of another length.
func TestIndexPrefixLength(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ilx.db"), log.options()...) {
		db, prefixes := b.db, sqlgen.SchemaRules(b.db.Dialect()).IndexPrefixLength
		if db.Dialect().Features().Has(dialect.FeatOutput) {
			continue // TEXT can't be an index key column there, whatever the option says
		}
		t.Cleanup(func() { dropTables(t, db, "ilx_item") })
		run := func(name string, f func(t *testing.T)) { t.Run(string(b.id)+"/"+name, f) }

		run("Create", func(t *testing.T) {
			ilxCreate[ilxItem](t, db)
			wantSettled[ilxItem](t, db, &log)
			wantSettled[ilxNative](t, db, &log)
			a, c := strings.Repeat("s", 12)+"a", strings.Repeat("s", 12)+"b"
			repo := orm.NewRepo[ilxItem](db)
			if err := repo.Create(ctx, &ilxItem{Owner: 1, Subject: &a, Sort: "a"}); err != nil {
				t.Fatal(err)
			}
			err := repo.Create(ctx, &ilxItem{Owner: 1, Subject: &c, Sort: "b"})
			if prefixes != errors.Is(err, liteorm.ErrUnique) || !prefixes && err != nil {
				t.Errorf("a value that differs after the prefix: err = %v", err)
			}
		})
		run("AddToTable", func(t *testing.T) {
			ilxCreate[ilxBare](t, db)
			if err := orm.AutoMigrate[ilxItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			wantSettled[ilxItem](t, db, &log)
		})
		run("SoftDelete", func(t *testing.T) {
			ilxCreate[ilxSoft](t, db)
			wantSettled[ilxSoft](t, db, &log)
			s := "same subject in both rows"
			repo := orm.NewRepo[ilxSoft](db)
			first := ilxSoft{Subject: &s}
			if err := repo.Create(ctx, &first); err != nil {
				t.Fatal(err)
			}
			if err := repo.Create(ctx, &ilxSoft{Subject: &s}); !errors.Is(err, liteorm.ErrUnique) {
				t.Errorf("a second live row: err = %v, want ErrUnique", err)
			}
		})
		if !prefixes {
			continue
		}
		run("AdoptOtherName", func(t *testing.T) {
			ilxCreate[ilxBare](t, db)
			execAll(t, db, "CREATE UNIQUE INDEX old_a ON ilx_item (subject(12))", "CREATE UNIQUE INDEX old_b ON ilx_item (owner, sort(8))", "CREATE INDEX old_c ON ilx_item (code)")
			wantSettled[ilxItem](t, db, &log)
		})
		run("OtherLength", func(t *testing.T) {
			ilxCreate[ilxItem](t, db)
			ch, err := orm.Diff[ilxLonger](ctx, db)
			if err != nil || len(ch.ChangedIndexes) != 3 || len(ch.AddedIndexes)+len(ch.RemovedIndexes) > 0 {
				t.Fatalf("Diff = %+v, %v; want three changed indexes", ch, err)
			}
			for _, c := range ch.ChangedIndexes {
				if c.Kept != "" || !strings.Contains(c.Difference, "prefix length") {
					t.Errorf("%s: Difference = %q, Kept = %q", c.Model.Name, c.Difference, c.Kept)
				}
			}
			up, down, err := orm.GenerateMigration[ilxLonger](ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[ilxLonger](ctx, db); err != nil { // leaves them
				t.Fatal(err)
			}
			wantSettled[ilxItem](t, db, &log)
			if err := orm.AutoMigrate[ilxLonger](ctx, db, orm.WithReplaceChangedIndexes()); err != nil {
				t.Fatal(err)
			}
			wantSettled[ilxLonger](t, db, &log)
			execAll(t, db, strings.Split(strings.TrimSuffix(down, ";"), ";\n")...)
			wantSettled[ilxItem](t, db, &log)
			execAll(t, db, strings.Split(strings.TrimSuffix(up, ";"), ";\n")...)
			wantSettled[ilxLonger](t, db, &log)
		})
	}
}

// ilxParent has a unique index that a foreign key references.
type ilxParent struct {
	ID   int64
	Code string `gorm:"type:varchar(20);uniqueIndex:ilx_parent_code"`
}

func (ilxParent) TableName() string { return "ilx_parent" }

type ilxParentPrefix struct {
	ID   int64
	Code string `gorm:"type:varchar(20);uniqueIndex:ilx_parent_code,length:5"`
}

func (ilxParentPrefix) TableName() string { return "ilx_parent" }

// TestIndexPrefixLengthForeignKey: an index a foreign key references is not replaced
// by one that holds a prefix of its column, which could not serve it.
func TestIndexPrefixLengthForeignKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		if !sqlgen.SchemaRules(db.Dialect()).IndexPrefixLength {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { dropTables(t, db, "ilx_child", "ilx_parent") }
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrate[ilxParent](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "CREATE TABLE ilx_child (id INT PRIMARY KEY, code VARCHAR(20), CONSTRAINT ilx_child_code FOREIGN KEY (code) REFERENCES ilx_parent (code))")
			err := orm.AutoMigrate[ilxParentPrefix](ctx, db, orm.WithReplaceChangedIndexes())
			if err == nil || !strings.Contains(err.Error(), "referenced by foreign key ilx_child_code") {
				t.Errorf("err = %v, want one naming the foreign key", err)
			}
			if n, err := query.Raw[int64](ctx, db, "SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'ilx_parent' AND index_name = 'ilx_parent_code' AND sub_part IS NULL"); err != nil || n[0] != 1 {
				t.Errorf("the index changed: %v, %v", n, err)
			}
		})
	}
}
