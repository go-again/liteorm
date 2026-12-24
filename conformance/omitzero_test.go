package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type ozItem struct {
	ID     int64
	Slug   string         `gorm:"size:40;uniqueIndex:ux_oz_slug"`
	Active bool           `gorm:"default:'1'"`
	Flag   *bool          `gorm:"default:'1'"`
	Level  int32          `gorm:"default:3"`
	Rate   float64        `gorm:"default:1.5"`
	Name   string         `gorm:"size:40;default:it's"`
	Nick   *string        `gorm:"size:40;default:'nick'"`
	Opt    sql.NullString `gorm:"size:40;default:opt"`
	Note   *string        `gorm:"size:40;default:null"`
	Sum    int64          `gorm:"default:(1+2)"`
	Code   string         `gorm:"size:40;default:UPPER('ab')"`
	At     time.Time      `gorm:"default:(CURRENT_TIMESTAMP)"`
}

func (ozItem) TableName() string { return "oz_items" }

// ozDefaults is what an insert of a zero ozItem stores, but its key, slug and time.
func ozDefaults() ozItem {
	return ozItem{
		Active: true, Flag: new(true), Level: 3, Rate: 1.5, Name: "it's", Nick: new("nick"),
		Opt: sql.NullString{String: "opt", Valid: true}, Sum: 3, Code: "AB",
	}
}

// ozSame compares the items without their time, which is only checked to be set.
func ozSame(got, want ozItem) error {
	if got.At.IsZero() {
		return fmt.Errorf("At of %q is zero", got.Slug)
	}
	got.At, want.At = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("item %q is %+v, want %+v", got.Slug, got, want)
	}
	return nil
}

// TestZeroValueTakesDefault: a zero value of a gorm-tagged field with a default stores
// the default and the model gets it, a constant and an expression alike, in a single
// insert, a batch and an upsert; a value that is set is stored as it is.
func TestZeroValueTakesDefault(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		migrate := func(t *testing.T) *orm.Repo[ozItem] {
			t.Helper()
			dropTables(t, db, "oz_items")
			t.Cleanup(func() { dropTables(t, db, "oz_items") })
			if err := orm.AutoMigrate[ozItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			return orm.NewRepo[ozItem](db)
		}
		returns := db.Dialect().Features().Has(dialect.FeatReturning) || db.Dialect().Features().Has(dialect.FeatOutput)

		t.Run(string(b.id)+"/Create", func(t *testing.T) {
			items := migrate(t)
			v, want := ozItem{Slug: "zero"}, ozDefaults()
			if err := items.Create(ctx, &v); err != nil {
				t.Fatal(err)
			}
			want.ID, want.Slug = v.ID, "zero"
			if err := ozSame(v, want); err != nil {
				t.Errorf("after Create: %v", err)
			}
			got, err := items.Get(ctx, v.ID)
			if err != nil || !got.At.Equal(v.At) {
				t.Errorf("stored %v, %v; Create read %v", got.At, err, v.At)
			}
			if err := ozSame(got, want); err != nil {
				t.Errorf("stored: %v", err)
			}

			set := ozItem{
				Slug: "set", Active: true, Flag: new(false), Level: -1, Rate: 0.5, Name: "n", Nick: new(""),
				Opt: sql.NullString{Valid: true}, Note: new("note"), Sum: 9, Code: "c", At: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC),
			}
			if err := items.Create(ctx, &set); err != nil {
				t.Fatal(err)
			}
			if got, err := items.Get(ctx, set.ID); err != nil || !got.At.Equal(set.At) || ozSame(got, set) != nil {
				t.Errorf("stored %+v, %v; want %+v", got, err, set)
			}
		})

		t.Run(string(b.id)+"/CreateInBatches", func(t *testing.T) {
			items := migrate(t)
			var vs []*ozItem
			var want []ozItem
			for i := range 7 {
				v, w := &ozItem{Slug: fmt.Sprint(i)}, ozDefaults()
				if i%3 == 1 {
					v.Sum, v.Level = int64(100+i), 8
					w.Sum, w.Level = v.Sum, 8
				}
				w.Slug = v.Slug
				vs, want = append(vs, v), append(want, w)
			}
			if err := items.CreateInBatches(ctx, vs, 5); err != nil {
				t.Fatal(err)
			}
			got, err := items.OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
			if err != nil || len(got) != len(want) {
				t.Fatalf("%d rows, %v", len(got), err)
			}
			for i, w := range want {
				w.ID = got[i].ID
				if err := ozSame(got[i], w); err != nil {
					t.Errorf("stored: %v", err)
				}
				if returns {
					if err := ozSame(*vs[i], w); err != nil {
						t.Errorf("after the batch: %v", err)
					}
				} else if vs[i].Level != w.Level {
					t.Errorf("after the batch: level %d, want %d", vs[i].Level, w.Level)
				}
			}
		})

		t.Run(string(b.id)+"/Upsert", func(t *testing.T) {
			items := migrate(t)
			first := ozItem{Slug: "a", Level: 7, Sum: 10, Code: "code"}
			if err := items.Create(ctx, &first); err != nil {
				t.Fatal(err)
			}
			again := ozItem{Slug: "a"}
			if err := items.Upsert(ctx, &again, query.OnConflict("slug")); err != nil {
				t.Fatal(err)
			}
			want := ozDefaults()
			want.ID, want.Slug, want.Sum, want.Code = first.ID, "a", 10, "code"
			if got, err := items.Get(ctx, first.ID); err != nil || ozSame(got, want) != nil {
				t.Errorf("stored %+v, %v; want %+v", got, err, want)
			}
			if again.ID != first.ID || ozSame(again, want) != nil {
				t.Errorf("after Upsert %+v, want %+v", again, want)
			}
			if err := items.Upsert(ctx, &ozItem{Slug: "a"}, query.OnConflict("slug").DoUpdate("sum")); err != nil {
				t.Fatal(err)
			}
			if got, err := items.Get(ctx, first.ID); err != nil || got.Sum != 3 || got.Code != "code" {
				t.Errorf("after naming sum: %+v, %v", got, err)
			}
		})
	}
}

type ozKeyed struct {
	Key  string `gorm:"primaryKey;column:k;size:64;default:(new_key())"`
	Name string
}

func (ozKeyed) TableName() string { return "oz_keyed" }

// TestServerGeneratedKey: a zero key whose default the server computes is left to it
// and read back, on the backends whose INSERT returns rows.
func TestServerGeneratedKey(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db, feat := b.db, b.db.Dialect().Features()
		if !feat.Has(dialect.FeatReturning) && !feat.Has(dialect.FeatOutput) {
			continue
		}
		var err error
		dropTables(t, db, "oz_keyed")
		for _, expr := range []string{"CAST(gen_random_uuid() AS VARCHAR(64))", "(lower(hex(randomblob(16))))", "CAST(NEWID() AS VARCHAR(64))"} {
			if _, err = db.ExecContext(ctx, "CREATE TABLE oz_keyed (k VARCHAR(64) NOT NULL DEFAULT "+expr+" PRIMARY KEY, name VARCHAR(40) NOT NULL)"); err == nil {
				break
			}
		}
		if err != nil {
			t.Fatalf("%s: %v", b.id, err)
		}
		t.Run(string(b.id), func(t *testing.T) {
			t.Cleanup(func() { dropTables(t, db, "oz_keyed") })
			repo := orm.NewRepo[ozKeyed](db)
			one, two := ozKeyed{Name: "one"}, ozKeyed{Name: "two"}
			own, five := ozKeyed{Key: "own", Name: "three"}, ozKeyed{Name: "five"}
			if err := repo.Create(ctx, &one); err != nil {
				t.Fatal(err)
			}
			if err := repo.Save(ctx, &two); err != nil {
				t.Fatal(err)
			}
			if err := repo.CreateInBatches(ctx, []*ozKeyed{{Name: "four"}, &own, &five}, 0); err != nil {
				t.Fatal(err)
			}
			six := ozKeyed{Name: "six"}
			if err := repo.Upsert(ctx, &six, query.OnConflict("k")); err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, v := range []ozKeyed{one, two, own, five, six} {
				got, err := repo.Get(ctx, v.Key)
				if err != nil || got != v || v.Key == "" || seen[v.Key] {
					t.Errorf("row of %+v: %+v, %v", v, got, err)
				}
				seen[v.Key] = true
			}
			if n, err := repo.Count(ctx); err != nil || n != 6 {
				t.Errorf("%d rows, %v; want 6", n, err)
			}

			failed := ozKeyed{Name: "seven"}
			err := repo.CreateInBatches(ctx, []*ozKeyed{&failed, {Key: "own"}}, 1)
			if !errors.Is(err, liteorm.ErrUnique) || failed.Key != "" {
				t.Errorf("a batch rolled back: %v, its key is %q", err, failed.Key)
			}
		})
	}
}

type ozNative struct {
	ID    int64
	Plain int64 `orm:"plain,default:5"`
	Zero  int64 `orm:"zero_,default:5,omitzero"`
	Kept  int64 `gorm:"default:5;omitzero:false"`
}

func (ozNative) TableName() string { return "oz_native" }

// TestOmitZeroOption: an orm tag asks for the default with omitzero, and a gorm tag
// turns it off with omitzero:false.
func TestOmitZeroOption(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "oz_native")
			t.Cleanup(func() { dropTables(t, db, "oz_native") })
			if err := orm.AutoMigrate[ozNative](ctx, db); err != nil {
				t.Fatal(err)
			}
			var v ozNative
			if err := orm.NewRepo[ozNative](db).Create(ctx, &v); err != nil {
				t.Fatal(err)
			}
			want := ozNative{ID: v.ID, Zero: 5}
			if got, err := orm.NewRepo[ozNative](db).Get(ctx, v.ID); err != nil || got != want || v != want {
				t.Errorf("stored %+v, %v; the model is %+v; want %+v", got, err, v, want)
			}
		})
	}
}
