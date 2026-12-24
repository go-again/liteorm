package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
)

// ixnWide has generated index names past every server's limit, which differ
// only near their end.
type ixnWide struct {
	ID     int64
	Alpha1 string `orm:"alpha_column_name_very_long_1,unique"`
	Alpha2 string `orm:"alpha_column_name_very_long_2,unique"`
	Beta1  string `orm:"beta_column_name_very_long_1,index"`
	Beta2  string `orm:"beta_column_name_very_long_2,index"`
}

const ixnWideTable = "ixn_a_table_with_a_rather_long_name_for_truncation"

func (ixnWide) TableName() string { return ixnWideTable }

// ixnLong has one generated name of 71 bytes, which a server that cuts or
// accepts long names may already hold in full.
type ixnLong struct {
	ID    int64
	Code  string `orm:"a_column_with_a_name_that_is_really_quite_long_xxxxxxx,index"`
	Other string
}

func (ixnLong) TableName() string { return "ixn_long_item" }

type ixnLongBare struct {
	ID    int64
	Code  string `orm:"a_column_with_a_name_that_is_really_quite_long_xxxxxxx"`
	Other string
}

func (ixnLongBare) TableName() string { return "ixn_long_item" }

type ixnBoth struct {
	ID   int64
	Code string `orm:"code,unique,index"`
}

func (ixnBoth) TableName() string { return "ixn_both" }

type ixnBothSoft struct {
	ID        int64
	Code      string       `orm:"code,unique,index"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ixnBothSoft) TableName() string { return "ixn_both_soft" }

// statementLog records what a handle does: the statements it executes, the last
// query it runs, and its warnings.
type statementLog struct {
	execs  []string
	query  liteorm.QueryEvent
	logged bytes.Buffer // from Info up
}

func (l *statementLog) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if ev.Op == liteorm.OpExec {
		l.execs = append(l.execs, ev.SQL)
	} else {
		l.query = *ev
	}
	return ctx
}

func (l *statementLog) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// options makes a handle record into l.
func (l *statementLog) options() []liteorm.Option {
	h := slog.NewTextHandler(&l.logged, &slog.HandlerOptions{Level: slog.LevelInfo})
	return []liteorm.Option{liteorm.WithObserver(l), liteorm.WithLogger(slog.New(h))}
}

// wantSettled runs AutoMigrate for T again and checks that it has nothing to do:
// no statement executed, no changed index and an empty Diff.
func wantSettled[T any](t *testing.T, db *liteorm.DB, log *statementLog) {
	t.Helper()
	ctx := context.Background()
	log.execs = nil
	log.logged.Reset()
	report := orm.WithChangedIndexReport(func(c orm.IndexChange) { t.Errorf("changed index reported: %+v", c) })
	if err := orm.AutoMigrate[T](ctx, db, report); err != nil {
		t.Fatalf("second AutoMigrate: %v", err)
	}
	if len(log.execs) > 0 || log.logged.Len() > 0 {
		t.Errorf("second AutoMigrate ran %q and logged:\n%s", log.execs, log.logged.String())
	}
	ch, err := orm.Diff[T](ctx, db)
	if err != nil || !ch.Empty() {
		t.Errorf("Diff = %+v, %v; want none", ch, err)
	}
}

// TestLongIndexNames: a generated index name fits every server's identifier
// limit and stays distinct, and an index an earlier program built under the full
// name still satisfies the model.
func TestLongIndexNames(t *testing.T) {
	ctx := context.Background()
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ixn.db"), log.options()...) {
		db := b.db
		t.Cleanup(func() { dropTables(t, db, ixnWideTable, "ixn_long_item") })
		t.Run(string(b.id)+"/Create", func(t *testing.T) {
			dropTables(t, db, ixnWideTable)
			if err := orm.AutoMigrate[ixnWide](ctx, db); err != nil {
				t.Fatal(err)
			}
			s, err := orm.SchemaOf[ixnWide]()
			if err != nil {
				t.Fatal(err)
			}
			live := indexNames(t, db, ixnWideTable)
			for _, ix := range s.Indexes {
				if _, ok := live[ix.Name]; !ok || len(ix.Name) > 63 {
					t.Errorf("no live index is named %q (%d bytes): %v", ix.Name, len(ix.Name), live)
				}
			}
			if len(live) != 4 {
				t.Errorf("%d live indexes, want 4: %v", len(live), live)
			}
			wantSettled[ixnWide](t, db, &log)
		})
		t.Run(string(b.id)+"/Existing", func(t *testing.T) {
			dropTables(t, db, "ixn_long_item")
			if err := orm.AutoMigrate[ixnLongBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			q := func(s string) string { return string(db.Dialect().QuoteIdent(nil, s)) }
			col := "a_column_with_a_name_that_is_really_quite_long_xxxxxxx"
			full := "ix_ixn_long_item_" + col
			if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
				full = full[:64] // the longest name the server takes
			}
			execAll(t, db, "CREATE INDEX "+q(full)+" ON "+q("ixn_long_item")+" ("+q(col)+")")
			wantSettled[ixnLong](t, db, &log)
		})
	}
}

// TestUniqueAndIndexOnOneColumn: a column tagged both unique and index gets the
// unique index alone when that covers every row, and both when it doesn't,
// under every naming strategy.
func TestUniqueAndIndexOnOneColumn(t *testing.T) {
	ctx := context.Background()
	for name, naming := range map[string]orm.NamingStrategy{"native": orm.NativeNaming, "plural": orm.NativePluralNaming, "gorm": orm.GormNaming} {
		t.Run(name, func(t *testing.T) {
			orm.UseNamingStrategy(naming)
			t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
			var log statementLog
			for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ixn.db"), log.options()...) {
				t.Run(string(b.id), func(t *testing.T) {
					dropTables(t, b.db, "ixn_both", "ixn_both_soft")
					t.Cleanup(func() { dropTables(t, b.db, "ixn_both", "ixn_both_soft") })
					if err := orm.AutoMigrateAll(ctx, b.db, []any{ixnBoth{}, ixnBothSoft{}}); err != nil {
						t.Fatal(err)
					}
					unique, plain := 0, 0
					for _, ix := range indexNames(t, b.db, "ixn_both") {
						if ix.Unique {
							unique++
						} else {
							plain++
						}
					}
					if unique != 1 || plain != 0 {
						t.Errorf("ixn_both has %d unique and %d plain indexes, want the unique one alone", unique, plain)
					}
					unique, plain = 0, 0
					for _, ix := range indexNames(t, b.db, "ixn_both_soft") {
						switch {
						case !strings.EqualFold(ix.Columns[0], "code"):
						case ix.Unique:
							unique++
						default:
							plain++
						}
					}
					if unique != 1 || plain != 1 {
						t.Errorf("ixn_both_soft has %d unique and %d plain indexes on code, want one of each", unique, plain)
					}
					wantSettled[ixnBoth](t, b.db, &log)
					wantSettled[ixnBothSoft](t, b.db, &log)
				})
			}
		})
	}
}

// ixnGorm has four unnamed indexes whose GORM names have 64 characters. Each pair
// differs in the last character alone.
type ixnGorm struct {
	ID                     int64
	ColumnWithARatherLongA int64 `gorm:"index"`
	ColumnWithARatherLongB int64 `gorm:"index"`
	ColumnWithARatherLongC int64 `gorm:"uniqueIndex"`
	ColumnWithARatherLongD int64 `gorm:"uniqueIndex"`
}

const ixnGormTable = "a_table_with_quite_a_long_name_x"

func (ixnGorm) TableName() string { return ixnGormTable }

// ixnGormBare is its table without indexes.
type ixnGormBare struct {
	ID                     int64
	ColumnWithARatherLongA int64
	ColumnWithARatherLongB int64
	ColumnWithARatherLongC int64
	ColumnWithARatherLongD int64
}

func (ixnGormBare) TableName() string { return ixnGormTable }

// TestLongGormIndexNames: under GormNaming an index has GORM's own name where the
// server keeps all of it, and one that stays apart from the others where it doesn't.
// An index GORM made, under the name as the server cut it, still satisfies the model.
func TestLongGormIndexNames(t *testing.T) {
	ctx := context.Background()
	orm.UseNamingStrategy(orm.GormNaming)
	t.Cleanup(func() { orm.UseNamingStrategy(orm.NativeNaming) })
	var log statementLog
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ixn.db"), log.options()...) {
		db := b.db
		_, limited := db.Dialect().(dialect.IdentifierLimiter)
		t.Cleanup(func() { dropTables(t, db, ixnGormTable) })
		gormName := func(column string) string { return "idx_" + ixnGormTable + "_column_with_a_rather_long_" + column }
		t.Run(string(b.id)+"/Create", func(t *testing.T) {
			dropTables(t, db, ixnGormTable)
			ch, err := orm.Diff[ixnGorm](ctx, db)
			if err != nil || len(ch.AddedIndexes) != 4 {
				t.Fatalf("Diff = %+v, %v; want four indexes to add", ch, err)
			}
			if err := orm.AutoMigrate[ixnGorm](ctx, db); err != nil {
				t.Fatal(err)
			}
			live := indexNames(t, db, ixnGormTable)
			if len(live) != 4 {
				t.Errorf("%d live indexes, want 4: %v", len(live), live)
			}
			for _, ix := range ch.AddedIndexes {
				if _, ok := live[ix.Name]; !ok {
					t.Errorf("Diff names %q, which is no live index: %v", ix.Name, live)
				}
			}
			for _, column := range []string{"a", "b", "c", "d"} {
				if _, ok := live[gormName(column)]; ok == limited {
					t.Errorf("an index has GORM's name %q = %v, want %v", gormName(column), ok, !limited)
				}
			}
			wantSettled[ixnGorm](t, db, &log)
		})
		t.Run(string(b.id)+"/Existing", func(t *testing.T) {
			dropTables(t, db, ixnGormTable)
			if err := orm.AutoMigrate[ixnGormBare](ctx, db); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "CREATE INDEX "+gormName("a")+" ON "+ixnGormTable+" (column_with_a_rather_long_a)")
			if err := orm.AutoMigrate[ixnGorm](ctx, db); err != nil {
				t.Fatal(err)
			}
			if live := indexNames(t, db, ixnGormTable); len(live) != 4 {
				t.Errorf("%d live indexes, want GORM's and three more: %v", len(live), live)
			}
			wantSettled[ixnGorm](t, db, &log)
		})
	}
}
