package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/mssql"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type (
	level int8

	// smallNumber has the numbers narrower than 64 bits in the forms a field takes.
	smallNumber struct {
		ID    int64          `orm:"id,pk"`
		Key   int8           `orm:"key,unique"`
		I8    int8           `orm:"i8,notnull"`
		Ptr   *int8          `orm:"ptr"`
		Named level          `orm:"named"`
		Null  sql.Null[int8] `orm:"null_i8"`
		JSON  []int8         `orm:"js,codec:json"`
		I16   int16          `orm:"i16"`
		I32   int32          `orm:"i32"`
		U8    uint8          `orm:"u8"`
		U16   uint16         `orm:"u16"`
		U32   uint32         `orm:"u32"`
		F32   float32        `orm:"f32"`
		PF32  *float32       `orm:"pf32"`
	}

	// smallKey has an int8 key, and smallChild refers to it.
	smallKey struct {
		ID       int8         `orm:"id,pk,noauto"`
		Name     string       `orm:"name"`
		Children []smallChild `orm:"fk:key_id"`
		Tags     []smallTag   `orm:"m2m:small_key_tags"`
	}
	smallChild struct {
		ID    int64     `orm:"id,pk"`
		KeyID int8      `orm:"key_id"`
		Key   *smallKey `orm:"fk:key_id"`
	}
	smallTag struct {
		ID int8 `orm:"id,pk,noauto"`
	}
)

func (smallNumber) TableName() string { return "small_numbers" }
func (smallKey) TableName() string    { return "small_keys" }
func (smallChild) TableName() string  { return "small_children" }
func (smallTag) TableName() string    { return "small_tags" }

// smallNumbers are the ends of each type and the values around zero.
func smallNumbers() []smallNumber {
	return []smallNumber{
		{Key: -128, I8: math.MinInt8, Ptr: new(int8(math.MinInt8)), Named: math.MinInt8, Null: sql.Null[int8]{V: math.MinInt8, Valid: true}, JSON: []int8{-128, -1},
			I16: math.MinInt16, I32: math.MinInt32, F32: -math.MaxFloat32, PF32: new(float32(0.1))},
		{Key: -1, I8: -1, Ptr: new(int8(-1)), Named: -1, Null: sql.Null[int8]{V: -1, Valid: true}, JSON: []int8{-1}, I16: -1, I32: -1, F32: -0.1},
		{Key: 0, JSON: []int8{}},
		{Key: 127, I8: math.MaxInt8, Ptr: new(int8(math.MaxInt8)), Named: math.MaxInt8, Null: sql.Null[int8]{V: math.MaxInt8, Valid: true}, JSON: []int8{127},
			I16: math.MaxInt16, I32: math.MaxInt32, U8: math.MaxUint8, U16: math.MaxUint16, U32: math.MaxUint32, F32: 16777217.0 / 3, PF32: new(float32(math.MaxFloat32))},
	}
}

func (n smallNumber) String() string {
	return fmt.Sprintf("%d i8=%d %v named=%d %v %v i16=%d i32=%d u=%d,%d,%d f=%v %v", n.Key, n.I8, deref(n.Ptr), n.Named, n.Null, n.JSON, n.I16, n.I32, n.U8, n.U16, n.U32, n.F32, deref(n.PF32))
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestSmallNumbersAllBackends: a number narrower than 64 bits keeps its value and its sign
// through every way of writing it and is compared as itself.
func TestSmallNumbersAllBackends(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			t.Cleanup(func() { _, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS small_numbers") })
			repo, plain := orm.NewRepo[smallNumber](b.db), query.NewRepo[smallNumber](b.db)
			all := func() []smallNumber { return smallNumbers() }
			pointers := func() []*smallNumber {
				var out []*smallNumber
				for _, n := range all() {
					out = append(out, &n)
				}
				return out
			}
			each := func(write func(n *smallNumber) error) func() error {
				return func() error {
					for _, n := range all() {
						if err := write(&n); err != nil {
							return err
						}
					}
					return nil
				}
			}
			onKey := query.OnConflict("key")
			for _, w := range []struct {
				name  string
				write func() error
			}{
				{"Create", each(func(n *smallNumber) error { return repo.Create(ctx, n) })},
				{"CreateInBatches", func() error { return repo.CreateInBatches(ctx, pointers(), 3) }},
				{"CreateIfAbsent", each(func(n *smallNumber) error { _, err := repo.CreateIfAbsent(ctx, n, "key"); return err })},
				{"InsertMany", func() error { return plain.InsertMany(ctx, all()) }},
				{"InsertMany in a transaction", func() error {
					return liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
						return query.NewRepo[smallNumber](tx).InsertMany(ctx, all())
					})
				}},
				{"Upsert of new rows", each(func(n *smallNumber) error { return repo.Upsert(ctx, n, onKey) })},
				{"Upsert of stored rows", each(func(n *smallNumber) error {
					if err := repo.Create(ctx, &smallNumber{Key: n.Key, I8: 5}); err != nil {
						return err
					}
					return repo.Upsert(ctx, n, onKey)
				})},
				{"UpsertMany", func() error { return plain.UpsertMany(ctx, all(), onKey) }},
				{"Update", each(func(n *smallNumber) error {
					stored := smallNumber{Key: n.Key}
					if err := repo.Create(ctx, &stored); err != nil {
						return err
					}
					n.ID = stored.ID
					return repo.Update(ctx, n)
				})},
			} {
				t.Run(w.name, func(t *testing.T) {
					execAll(t, b.db, "DROP TABLE IF EXISTS small_numbers")
					if err := orm.AutoMigrate[smallNumber](ctx, b.db); err != nil {
						t.Fatal(err)
					}
					if err := w.write(); err != nil {
						t.Fatal(err)
					}
					got, err := repo.OrderBy(query.Asc(query.Col[int8]("key"))).Find(ctx)
					if err != nil {
						t.Fatal(err)
					}
					for i, want := range all() {
						if i >= len(got) || got[i].String() != want.String() {
							t.Errorf("row %d\n got  %v\n want %v", i, got, want)
						}
					}
				})
			}
			if t.Failed() {
				return
			}
			smallNumberConditions(t, b.db)
		})
	}
}

// smallNumberConditions compares the columns of the rows of smallNumbers.
func smallNumberConditions(t *testing.T, db *liteorm.DB) {
	ctx := t.Context()
	i8 := query.Col[int8]("i8")
	raw := func(cond string, args ...any) query.Predicate { return query.RawPredicate(cond, args...) }
	for name, c := range map[string]struct {
		p    query.Predicate
		want []int8
	}{
		"Eq":                 {i8.Eq(-1), []int8{-1}},
		"Ne":                 {i8.Ne(-1), []int8{-128, 0, 127}},
		"Gt":                 {i8.Gt(-100), []int8{-1, 0, 127}},
		"Lt":                 {i8.Lt(0), []int8{-128, -1}},
		"In":                 {i8.In(-128, -1), []int8{-128, -1}},
		"NotIn":              {i8.NotIn(-128, -1), []int8{0, 127}},
		"a pointer":          {query.Col[*int8]("ptr").Eq(new(int8(-1))), []int8{-1}},
		"a nil pointer":      {query.Col[*int8]("ptr").Eq(nil), nil},
		"a named type":       {query.Col[level]("named").Le(-1), []int8{-128, -1}},
		"a sql.Null":         {query.Col[sql.Null[int8]]("null_i8").Eq(sql.Null[int8]{V: -128, Valid: true}), []int8{-128}},
		"raw":                {raw("i8 = ?", int8(-1)), []int8{-1}},
		"raw, a list":        {raw("i8 IN ?", []int8{-128, 127}), []int8{-128, 127}},
		"raw, a named list":  {raw("i8 IN (?)", []level{-128, -1}), []int8{-128, -1}},
		"raw, a pointer":     {raw("i8 < ?", new(int8(-1))), []int8{-128}},
		"raw, a sum":         {raw("i8 + ? = ?", int8(-1), int8(-2)), []int8{-1}},
		"int16":              {query.Col[int16]("i16").Eq(math.MinInt16), []int8{-128}},
		"int32":              {query.Col[int32]("i32").Eq(math.MinInt32), []int8{-128}},
		"uint8":              {query.Col[uint8]("u8").Eq(math.MaxUint8), []int8{127}},
		"uint16":             {query.Col[uint16]("u16").Eq(math.MaxUint16), []int8{127}},
		"uint32":             {query.Col[uint32]("u32").Eq(math.MaxUint32), []int8{127}},
		"float32":            {query.Col[float32]("f32").Eq(-0.1), []int8{-1}},
		"float32, a pointer": {query.Col[*float32]("pf32").Eq(new(float32(0.1))), []int8{-128}},
		"float32 as float64": {query.Col[float64]("f32").Eq(float64(float32(-0.1))), []int8{-1}},
	} {
		got, err := query.Pluck(ctx, query.Select[smallNumber](db).Filter(c.p).OrderBy(query.Asc(query.Col[int8]("key"))), query.Col[int8]("key"))
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, %v; want %v", name, got, err, c.want)
		}
	}
	for name, get := range map[string]func() (int8, error){
		"Min": func() (int8, error) { return query.Min(ctx, query.Select[smallNumber](db), i8) },
		"FirstOrCreate": func() (int8, error) {
			v := smallNumber{Key: 5}
			_, err := orm.NewRepo[smallNumber](db).FirstOrCreate(ctx, &v, i8.Eq(-128))
			return v.I8, err
		},
		"RawWithMarkers": func() (int8, error) {
			v, err := query.RawWithMarkers[int8](ctx, db, "SELECT i8 FROM small_numbers WHERE i8 = ?", int8(-128))
			return append(v, 0)[0], err
		},
	} {
		if got, err := get(); err != nil || got != -128 {
			t.Errorf("%s: %d, %v; want -128", name, got, err)
		}
	}

	// Assignments, and a delete that spares the row it names.
	set := func(a query.Assignment) int8 {
		t.Helper()
		if n, err := query.Update[smallNumber](db).Set(a).Filter(query.Col[int8]("key").Eq(-1)).Exec(ctx); err != nil || n != 1 {
			t.Fatalf("update: %d, %v", n, err)
		}
		v, err := query.Select[smallNumber](db).Where("i8 <> ? AND id IN (SELECT id FROM small_numbers WHERE i16 = ?)", int8(100), int16(-1)).First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v.I8
	}
	for _, c := range []struct {
		name string
		a    query.Assignment
		want int8
	}{{"To", i8.To(-7), -7}, {"Inc", i8.Inc(-3), -10}, {"Dec", i8.Dec(-4), -6}, {"ToExpr", i8.ToExpr("? + ?", i8, int8(-1)), -7}} {
		if got := set(c.a); got != c.want {
			t.Errorf("%s stored %d, want %d", c.name, got, c.want)
		}
	}
	if n, err := query.Delete[smallNumber](db).Filter(i8.Ne(-128)).Exec(ctx); err != nil || n != 3 {
		t.Errorf("deleted %d, %v; want 3", n, err)
	}
}

// TestSmallKeysAllBackends: rows with a negative int8 key are found, loaded and linked.
func TestSmallKeysAllBackends(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			drop := func() {
				for _, table := range []string{"small_key_tags", "small_children", "small_tags", "small_keys"} {
					_, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+table)
				}
			}
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(ctx, b.db, []any{smallKey{}, smallChild{}, smallTag{}}); err != nil {
				t.Fatal(err)
			}
			keys := orm.NewRepo[smallKey](b.db)
			for _, id := range []int8{-3, -2, -1, 0, 1} {
				if err := keys.Create(ctx, &smallKey{ID: id, Name: fmt.Sprint(id)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := orm.NewRepo[smallChild](b.db).Create(ctx, &smallChild{KeyID: -2}); err != nil {
				t.Fatal(err)
			}
			tag := &smallTag{ID: -9}
			if err := orm.NewRepo[smallTag](b.db).Create(ctx, tag); err != nil {
				t.Fatal(err)
			}
			if err := orm.Attach(ctx, b.db, "Tags", &smallKey{ID: -2}, tag); err != nil {
				t.Fatal(err)
			}
			v, err := keys.Preload("Children.Key").Preload("Tags").Get(ctx, int8(-2))
			if err != nil || v.Name != "-2" || len(v.Children) != 1 || v.Children[0].Key == nil || v.Children[0].Key.ID != -2 || len(v.Tags) != 1 || v.Tags[0].ID != -9 {
				t.Errorf("Get(-2) = %+v, %v", v, err)
			}
			if vs, err := keys.GetByKeys(ctx, int8(-3), int8(-1)); err != nil || len(vs) != 2 {
				t.Errorf("GetByKeys = %+v, %v", vs, err)
			}
			var pages []int8
			err = keys.FindInBatches(ctx, 2, func(batch []smallKey) error {
				for _, k := range batch {
					if pages = append(pages, k.ID); len(pages) > 9 {
						return fmt.Errorf("the pages don't end")
					}
				}
				return nil
			})
			if err != nil || !slices.Equal(pages, []int8{-3, -2, -1, 0, 1}) {
				t.Errorf("FindInBatches read %v, %v", pages, err)
			}
			if err := keys.Updates(ctx, &smallKey{ID: -3, Name: "x"}, "name"); err != nil {
				t.Error(err)
			}
			if err := keys.Delete(ctx, &smallKey{ID: -3}); err != nil {
				t.Error(err)
			}
			if n, err := keys.Count(ctx); err != nil || n != 4 {
				t.Errorf("%d keys, %v; want 4", n, err)
			}
		})
	}
}

// TestInt8ParametersOnMSSQL: an int8 keeps its sign in the SQL a caller writes, by position,
// by name and as an output parameter.
func TestInt8ParametersOnMSSQL(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the SQL Server parameter test")
	}
	ctx := t.Context()
	db, err := mssql.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	execAll(t, db, "CREATE OR ALTER PROCEDURE small_out @in SMALLINT, @out SMALLINT OUTPUT AS SET @out = @out + @in")
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP PROCEDURE small_out") })

	for name, a := range map[string]any{"a value": int8(-5), "a pointer": new(int8(-5)), "a named type": level(-5), "a sql.Null": sql.Null[int8]{V: -5, Valid: true}} {
		got, err := query.Raw[int8](ctx, db, "SELECT CAST(@p1 AS INT)", a)
		if err != nil || got[0] != -5 {
			t.Errorf("%s: %v, %v", name, got, err)
		}
		got, err = query.Raw[int8](ctx, db, "SELECT CAST(@v AS INT)", sql.Named("v", a))
		if err != nil || got[0] != -5 {
			t.Errorf("%s by name: %v, %v", name, got, err)
		}
	}
	out := int8(-100)
	if _, err := db.ExecContext(ctx, "EXEC small_out @in = @in, @out = @out OUTPUT", sql.Named("in", int8(-7)), sql.Named("out", sql.Out{Dest: &out})); err != nil || out != -107 {
		t.Errorf("the output parameter is %d, %v; want -107", out, err)
	}
}
