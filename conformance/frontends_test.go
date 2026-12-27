package conformance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// The models that an insert of either front-end stores in the same way.
type (
	feORM struct {
		ID     int64
		Slug   string  `orm:"slug,size:40,unique"`
		Role   string  `orm:"role,size:40,default:member,omitzero"`
		Quoted string  `orm:"quoted,size:40,default:'it''s',omitzero"`
		Active bool    `orm:"active,default:true,omitzero"`
		Level  int32   `orm:"level,default:3,omitzero"`
		Rate   float64 `orm:"rate,default:1.5,omitzero"`
		Note   string  `orm:"note,size:40,writeonly,default:null,omitzero"`
		Plain  int64   `orm:"plain,default:5"`
		Read   int64   `orm:"readable,readonly,default:6,omitzero"`
	}
	feGorm struct {
		ID     int64
		Slug   string         `gorm:"size:40;uniqueIndex:ux_fe_gorm"`
		Role   string         `gorm:"size:40;default:member"`
		Active bool           `gorm:"default:true"`
		Flag   *bool          `gorm:"default:'1'"`
		Level  uint8          `gorm:"default:3"`
		Nick   *string        `gorm:"size:40;default:nick"`
		Opt    sql.NullString `gorm:"size:40;default:opt"`
		Null   *int64         `gorm:"default:null"`
		Kept   string         `gorm:"size:40;default:member;omitzero:false"`
		Once   string         `gorm:"size:40;<-:create;default:once"`
		Later  string         `gorm:"size:40;<-:update;default:later"`
	}
	// feServer has defaults that only the server knows.
	feServer struct {
		ID   int64
		Slug string    `orm:"slug,size:40,unique"`
		Code string    `gorm:"size:40;default:UPPER('ab')"`
		Sum  int64     `orm:"sum_,default:(1+2),omitzero"`
		At   time.Time `orm:"at,omitzero,default:(CURRENT_TIMESTAMP)"`
	}
	// feKey and feBare have a key that an insert writes when it is set.
	feKey struct {
		ID   int64  `orm:"id,pk,omitzero"`
		Slug string `orm:"slug,size:40,unique"`
		N    int64
	}
	feBare struct {
		ID   uint32
		Slug string `gorm:"size:40;uniqueIndex:ux_fe_bare"`
		N    int64
	}
	fePointer struct {
		ID   *int64 `gorm:"primaryKey"`
		Slug string `gorm:"size:40;uniqueIndex:ux_fe_pointer"`
		N    int64
	}
	// feAuto and feOff have one that it never writes.
	feAuto struct {
		ID   int64  `orm:"id,pk"`
		Slug string `orm:"slug,size:40,unique"`
		N    int64
	}
	feOff struct {
		ID   int64  `gorm:"primaryKey;omitzero:false"`
		Slug string `gorm:"size:40;uniqueIndex:ux_fe_off"`
		N    int64
	}
	feOnlyKey struct {
		ID int64 `orm:"id,pk,omitzero"`
	}
	feEmbed struct {
		*FeBase
		Slug string     `orm:"slug,size:40,unique"`
		Home *FeAddress `gorm:"embedded;embeddedPrefix:home_"`
	}
	FeBase struct {
		ID   int64  `gorm:"primaryKey"`
		Role string `gorm:"size:40;default:member"`
	}
	FeAddress struct {
		City string `gorm:"size:40;default:Rome"`
	}
	// feParts has a key of two columns that the caller assigns, one with a default.
	feParts struct {
		Tenant int64  `gorm:"primaryKey;default:7"`
		Kind   string `gorm:"primaryKey;size:40;default:main"`
		Slug   string `gorm:"size:40"`
	}
	feCodec struct {
		ID   int64
		Slug string   `gorm:"size:40;uniqueIndex:ux_fe_codec"`
		Tags []string `gorm:"type:varchar(100);serializer:json;default:'[\"a\"]'"`
		Late []string `gorm:"type:varchar(100);serializer:json;default:null"`
	}
)

func (feORM) TableName() string     { return "fe_rows" }
func (feGorm) TableName() string    { return "fe_rows" }
func (feServer) TableName() string  { return "fe_rows" }
func (feKey) TableName() string     { return "fe_rows" }
func (feBare) TableName() string    { return "fe_rows" }
func (fePointer) TableName() string { return "fe_rows" }
func (feAuto) TableName() string    { return "fe_rows" }
func (feOff) TableName() string     { return "fe_rows" }
func (feOnlyKey) TableName() string { return "fe_rows" }
func (feEmbed) TableName() string   { return "fe_rows" }
func (feParts) TableName() string   { return "fe_rows" }
func (feCodec) TableName() string   { return "fe_rows" }

// feCase is a model with rows to store, all of them new, and then with rows that conflict
// with some of them in the columns on.
type feCase[T any] struct {
	rows  []T
	on    []string
	named []string // the columns that an upsert names to update
	again []T
	// server lists the columns whose value differs between two runs, such as a time, which
	// only has to be set.
	server []string
	// blank clears those fields after checking that they are set, and generated what the
	// server gave a row of a batch, which InsertMany doesn't read back.
	blank, generated func(*T)
	// check looks at the rows as they are stored, those of rows only.
	check func(stored []T, raw []map[string]any) error
}

// feWrite stores rows by one of the inserts of a front-end.
type feWrite[T any] func(liteorm.Session, []T) error

func feEach[T any](write func(liteorm.Session, *T) error) feWrite[T] {
	return func(s liteorm.Session, vs []T) error {
		for i := range vs {
			if err := write(s, &vs[i]); err != nil {
				return fmt.Errorf("row %d: %w", i, err)
			}
		}
		return nil
	}
}

func fePointers[T any](vs []T) []*T {
	out := make([]*T, len(vs))
	for i := range vs {
		out[i] = &vs[i]
	}
	return out
}

// feStored returns the rows of the table with the values the driver has for them, but for
// the columns server, sorted. model keeps the statement apart from those on a table of the
// same name with other columns, which Postgres has a plan for.
func feStored(ctx context.Context, sess liteorm.Session, model string, server []string) ([]map[string]any, error) {
	rows, err := sess.QueryContext(ctx, "SELECT * FROM fe_rows /* "+model+" */")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		row := map[string]any{}
		for i, c := range cols {
			if slices.Contains(server, c) {
				vals[i] = vals[i] != nil
			}
			row[c] = vals[i]
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return out, rows.Err()
}

func feJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// feRun stores the rows of c by each of the inserts of both front-ends, and compares the
// rows and what the structs hold afterwards.
func feRun[T any](t *testing.T, name string, b liveDB, c feCase[T]) {
	ctx, db := t.Context(), b.db
	oc := query.OnConflict(c.on...)
	if len(c.named) > 0 {
		oc = oc.DoUpdate(c.named...)
	}
	for _, op := range []struct {
		name          string
		upsert, batch bool
		writes        [2]feWrite[T] // of orm and query
	}{
		{"one", false, false, [2]feWrite[T]{
			feEach(func(s liteorm.Session, v *T) error { return orm.NewRepo[T](s).Create(ctx, v) }),
			feEach(func(s liteorm.Session, v *T) error { return query.NewRepo[T](s).Insert(ctx, v) }),
		}},
		{"many", false, true, [2]feWrite[T]{
			func(s liteorm.Session, vs []T) error {
				return orm.NewRepo[T](s).CreateInBatches(ctx, fePointers(vs), 0)
			},
			func(s liteorm.Session, vs []T) error { return query.NewRepo[T](s).InsertMany(ctx, vs) },
		}},
		{"upsert", true, false, [2]feWrite[T]{
			feEach(func(s liteorm.Session, v *T) error { return orm.NewRepo[T](s).Upsert(ctx, v, oc) }),
			feEach(func(s liteorm.Session, v *T) error { return query.NewRepo[T](s).Upsert(ctx, v, oc) }),
		}},
		{"upsert many", true, true, [2]feWrite[T]{
			func(s liteorm.Session, vs []T) error {
				return orm.NewRepo[T](s).UpsertInBatches(ctx, fePointers(vs), oc, 0)
			},
			func(s liteorm.Session, vs []T) error { return query.NewRepo[T](s).UpsertMany(ctx, vs, oc) },
		}},
		{"if absent", true, false, [2]feWrite[T]{
			feEach(func(s liteorm.Session, v *T) error {
				_, err := orm.NewRepo[T](s).CreateIfAbsent(ctx, v, c.on...)
				return err
			}),
			feEach(func(s liteorm.Session, v *T) error {
				_, err := query.NewRepo[T](s).InsertIfAbsent(ctx, v, c.on...)
				return err
			}),
		}},
	} {
		if op.upsert && len(c.on) == 0 {
			continue
		}
		for _, inTx := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/%s/tx=%v", b.id, name, op.name, inTx), func(t *testing.T) {
				t.Cleanup(func() { dropTables(t, db, "fe_rows") })
				var stored [2][]map[string]any
				var held [2][]T
				for i, write := range op.writes {
					dropTables(t, db, "fe_rows")
					if err := orm.AutoMigrate[T](ctx, db); err != nil {
						t.Fatal(err)
					}
					vs, again := slices.Clone(c.rows), slices.Clone(c.again)
					run := func(s liteorm.Session) error {
						if err := write(s, vs); err != nil || !op.upsert {
							return err
						}
						return write(s, again)
					}
					err := error(nil)
					if inTx {
						err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { return run(tx) })
					} else {
						err = run(db)
					}
					if err != nil {
						t.Fatalf("front-end %d: %v", i, err)
					}
					if stored[i], err = feStored(ctx, db, reflect.TypeFor[T]().Name(), c.server); err != nil {
						t.Fatal(err)
					}
					if !op.upsert && c.check != nil {
						rows, err := query.Select[T](db).All(ctx)
						if err == nil {
							err = c.check(rows, stored[i])
						}
						if err != nil {
							t.Errorf("front-end %d: %v", i, err)
						}
					}
					if held[i] = vs; op.upsert {
						held[i] = append(held[i], again...)
					}
					for j := range held[i] {
						if op.batch && !op.upsert && c.generated != nil {
							c.generated(&held[i][j])
						} else if c.blank != nil {
							c.blank(&held[i][j])
						}
					}
				}
				if len(stored[0]) == 0 || !reflect.DeepEqual(stored[0], stored[1]) {
					t.Errorf("stored\n orm   %v\n query %v", stored[0], stored[1])
				}
				if !reflect.DeepEqual(held[0], held[1]) {
					t.Errorf("the structs hold\n orm   %s\n query %s", feJSON(held[0]), feJSON(held[1]))
				}
			})
		}
	}
}

// feSetKey returns id when it is one that the test sets, a multiple of 10, else 0.
func feSetKey(id int64) int64 {
	if id%10 != 0 {
		return 0
	}
	return id
}

// TestFrontEndsStoreTheSame: the inserts of the query package write the defaults of zero
// values and the keys that are set as those of the orm package do.
func TestFrontEndsStoreTheSame(t *testing.T) {
	slug := []string{"slug"}
	for _, b := range liveBackends(t) {
		feRun(t, "orm tags", b, feCase[feORM]{
			on:        slug,
			rows:      []feORM{{Slug: "zero"}, {Slug: "set", Role: "admin", Quoted: "q", Active: true, Level: -1, Rate: 2, Note: "n", Plain: 1, Read: 9}, {ID: 77, Slug: "key"}},
			again:     []feORM{{Slug: "set"}, {Slug: "new"}},
			generated: func(v *feORM) { v.ID = 0 },
			check: func(stored []feORM, raw []map[string]any) error {
				i := slices.IndexFunc(stored, func(v feORM) bool { return v.Slug == "zero" })
				want := feORM{ID: stored[i].ID, Slug: "zero", Role: "member", Quoted: "it's", Active: true, Level: 3, Rate: 1.5, Read: 6}
				if stored[i] != want || slices.ContainsFunc(stored, func(v feORM) bool { return v.ID == 77 }) {
					return fmt.Errorf("stored %+v, want %+v and no key 77", stored, want)
				}
				if nulls := len(slices.DeleteFunc(slices.Clone(raw), func(r map[string]any) bool { return r["note"] != nil })); nulls != 2 {
					return fmt.Errorf("%d NULL notes in %v, want 2", nulls, raw)
				}
				return nil
			},
		})
		feRun(t, "gorm tags", b, feCase[feGorm]{
			on: slug,
			rows: []feGorm{
				{Slug: "zero"}, {ID: 40, Slug: "key"}, {Slug: "zero again"},
				{ID: 30, Slug: "set", Role: "admin", Active: true, Flag: new(false), Level: 9, Nick: new(""), Opt: sql.NullString{Valid: true}, Null: new(int64(0)), Kept: "k", Once: "o", Later: "l"},
			},
			again:     []feGorm{{Slug: "set"}, {ID: 50, Slug: "key", Role: "r"}, {ID: 60, Slug: "new"}},
			generated: func(v *feGorm) { v.ID = 0 },
			check: func(stored []feGorm, _ []map[string]any) error {
				i := slices.IndexFunc(stored, func(v feGorm) bool { return v.Slug == "key" })
				want := feGorm{ID: 40, Slug: "key", Role: "member", Active: true, Flag: new(true), Level: 3, Nick: new("nick"), Opt: sql.NullString{String: "opt", Valid: true}, Once: "once", Later: "later"}
				if !reflect.DeepEqual(stored[i], want) {
					return fmt.Errorf("stored %s, want %s", feJSON(stored[i]), feJSON(want))
				}
				return nil
			},
		})
		at := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		feRun(t, "named defaults", b, feCase[feServer]{
			on: slug, named: []string{"code", "sum_"},
			rows:      []feServer{{Slug: "a", Code: "c", Sum: 9, At: at}},
			again:     []feServer{{Slug: "a", Sum: 4}, {Slug: "a", At: at}},
			server:    []string{"at"},
			blank:     func(v *feServer) { v.At = time.Time{} },
			generated: func(v *feServer) { v.ID = 0 },
		})
		feRun(t, "defaults of the server", b, feCase[feServer]{
			on:     slug,
			rows:   []feServer{{Slug: "zero"}, {Slug: "zero again"}, {Slug: "sum", Sum: 8}, {Slug: "set", Code: "c", Sum: 9, At: at}},
			again:  []feServer{{Slug: "set"}, {Slug: "new", Code: "n"}},
			server: []string{"at"},
			blank: func(v *feServer) {
				if v.At.Year() < 2020 {
					v.Slug += ": no time"
				}
				v.At = time.Time{}
			},
			generated: func(v *feServer) { *v = feServer{Slug: v.Slug} },
			check: func(stored []feServer, _ []map[string]any) error {
				for _, v := range stored {
					if set := v.Slug == "set"; v.At.Equal(at) != set || !set && (v.Code != "AB" || time.Since(v.At).Abs() > 24*time.Hour) || v.Slug == "zero" && v.Sum != 3 {
						return fmt.Errorf("stored %+v", v)
					}
				}
				return nil
			},
		})
		keys := func(want ...int64) func([]map[string]any) error {
			return func(raw []map[string]any) error {
				for _, k := range want {
					if !slices.ContainsFunc(raw, func(r map[string]any) bool { return fmt.Sprint(r["id"]) == fmt.Sprint(k) }) {
						return fmt.Errorf("no row %d in %v", k, raw)
					}
				}
				return nil
			}
		}
		feRun(t, "a key with omitzero", b, feCase[feKey]{
			on:        slug,
			rows:      []feKey{{Slug: "a"}, {ID: 20, Slug: "b"}, {ID: 10, Slug: "c"}, {Slug: "d"}},
			again:     []feKey{{ID: 30, Slug: "a", N: 5}, {Slug: "b"}, {ID: 31, Slug: "e"}},
			generated: func(v *feKey) { v.ID = feSetKey(v.ID) },
			check:     func(_ []feKey, raw []map[string]any) error { return keys(20, 10)(raw) },
		})
		feRun(t, "an upsert on the key", b, feCase[feKey]{
			on:    []string{"id"},
			rows:  []feKey{{ID: 20, Slug: "b"}, {ID: 10, Slug: "c"}},
			again: []feKey{{ID: 20, Slug: "d", N: 5}, {ID: 40, Slug: "e"}},
		})
		feRun(t, "an untagged key", b, feCase[feBare]{
			on:    slug,
			rows:  []feBare{{ID: 20, Slug: "a"}, {ID: 10, Slug: "b"}},
			again: []feBare{{ID: 30, Slug: "a", N: 5}},
			check: func(_ []feBare, raw []map[string]any) error { return keys(20, 10)(raw) },
		})
		feRun(t, "a key that is a pointer", b, feCase[fePointer]{
			on:        slug,
			rows:      []fePointer{{Slug: "a"}, {ID: new(int64(20)), Slug: "b"}, {ID: new(int64(0)), Slug: "c"}},
			generated: func(v *fePointer) { v.ID = nil },
			check:     func(_ []fePointer, raw []map[string]any) error { return keys(20)(raw) },
		})
		feRun(t, "a key that is never written", b, feCase[feAuto]{
			on:        slug,
			rows:      []feAuto{{ID: 20, Slug: "a"}, {Slug: "b"}},
			again:     []feAuto{{ID: 30, Slug: "a", N: 5}},
			generated: func(v *feAuto) { v.ID = 0 },
			check:     func(_ []feAuto, raw []map[string]any) error { return keys(1, 2)(raw) },
		})
		feRun(t, "omitzero:false on the key", b, feCase[feOff]{
			on:        slug,
			rows:      []feOff{{ID: 20, Slug: "a"}, {Slug: "b"}},
			generated: func(v *feOff) { v.ID = 0 },
			check:     func(_ []feOff, raw []map[string]any) error { return keys(1, 2)(raw) },
		})
		feRun(t, "only a key", b, feCase[feOnlyKey]{
			rows:      []feOnlyKey{{}, {ID: 20}, {}, {ID: 30}},
			generated: func(v *feOnlyKey) { v.ID = feSetKey(v.ID) },
			check:     func(_ []feOnlyKey, raw []map[string]any) error { return keys(20, 30)(raw) },
		})
		feRun(t, "embedded structs", b, feCase[feEmbed]{
			on:        slug,
			rows:      []feEmbed{{Slug: "nil"}, {FeBase: &FeBase{ID: 20}, Slug: "key"}, {FeBase: &FeBase{Role: "r"}, Slug: "set", Home: &FeAddress{City: "Oslo"}}},
			again:     []feEmbed{{Slug: "set"}},
			generated: func(v *feEmbed) { v.FeBase = &FeBase{Role: v.Role} },
			check: func(stored []feEmbed, raw []map[string]any) error {
				i := slices.IndexFunc(stored, func(v feEmbed) bool { return v.Slug == "nil" })
				if v := stored[i]; v.Role != "member" || v.Home.City != "Rome" {
					return fmt.Errorf("stored %s", feJSON(v))
				}
				return keys(20)(raw)
			},
		})
		feRun(t, "a key of two columns", b, feCase[feParts]{
			on:    []string{"tenant", "kind"},
			rows:  []feParts{{Slug: "a"}, {Tenant: 1, Kind: "k", Slug: "b"}, {Tenant: 1, Slug: "c"}},
			again: []feParts{{Tenant: 1, Slug: "d"}},
		})
		feRun(t, "a codec", b, feCase[feCodec]{
			on:        slug,
			rows:      []feCodec{{Slug: "a"}, {Slug: "b", Tags: []string{"x"}, Late: []string{"y"}}},
			again:     []feCodec{{Slug: "b"}},
			generated: func(v *feCodec) { v.ID, v.Tags = 0, nil },
		})
	}
}
