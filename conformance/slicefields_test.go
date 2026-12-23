package conformance_test

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type sliceField struct {
	ID   int64
	Tags []string
}

type arrayField struct {
	ID   int64
	Nums [3]int
}

type byteArrayField struct {
	ID  int64
	Key [16]byte
}

type mapField struct {
	ID    int64
	Attrs map[string]any `orm:"attrs,notnull"`
}

// TestSliceAndMapFieldsNeedCodecAllBackends: a model with a map field and no
// codec is refused by both front-ends, before any SQL; so is one with a slice or
// fixed-size array field and no codec, bytes included for an array, except on a
// backend with native array columns.
func TestSliceAndMapFieldsNeedCodecAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatArray) {
				checkUnstorable(ctx, t, b.db, o, sliceField{Tags: []string{"a"}}, "Tags")
				checkUnstorable(ctx, t, b.db, o, arrayField{Nums: [3]int{1, 2, 3}}, "Nums")
				checkUnstorable(ctx, t, b.db, o, byteArrayField{Key: [16]byte{1}}, "Key")
			}
			checkUnstorable(ctx, t, b.db, o, mapField{Attrs: map[string]any{"a": 1}}, "Attrs")
		})
	}
}

type arrayModel struct {
	ID   int64
	Tags []string `orm:"tags,type:text[]"`
	Nums []int64  `orm:"nums,type:bigint[]"`
}

// TestSliceFieldOnNativeArrays: on a backend with native array columns a slice
// field with no codec is an array column through both front-ends: migrated,
// written singly and in bulk, filtered with the array operators, updated and
// read back.
func TestSliceFieldOnNativeArrays(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatArray) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS array_model"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP TABLE IF EXISTS array_model") })
			if err := orm.AutoMigrate[arrayModel](ctx, db); err != nil {
				t.Fatalf("AutoMigrate: %v", err)
			}
			one := arrayModel{Tags: []string{"go", "sql"}, Nums: []int64{1, 2}}
			if err := orm.NewRepo[arrayModel](db).Create(ctx, &one); err != nil {
				t.Fatalf("orm Create: %v", err)
			}
			if err := query.NewRepo[arrayModel](db).InsertMany(ctx, []arrayModel{{Tags: []string{"db"}, Nums: []int64{3}}, {Tags: nil, Nums: []int64{}}}); err != nil {
				t.Fatalf("query InsertMany: %v", err)
			}
			got, err := query.Select[arrayModel](db).Filter(query.Array[string]("tags").Has("sql")).All(ctx)
			if err != nil || len(got) != 1 || !slices.Equal(got[0].Tags, []string{"go", "sql"}) || !slices.Equal(got[0].Nums, []int64{1, 2}) {
				t.Fatalf("Select with Array.Has = %+v, %v; want the first row", got, err)
			}
			one.Tags = append(one.Tags, "orm")
			if err := orm.NewRepo[arrayModel](db).Update(ctx, &one); err != nil {
				t.Fatalf("orm Update: %v", err)
			}
			back, err := orm.NewRepo[arrayModel](db).Get(ctx, one.ID)
			if err != nil || !slices.Equal(back.Tags, []string{"go", "sql", "orm"}) {
				t.Fatalf("Get = %+v, %v; want the updated tags", back, err)
			}
			n, err := query.Select[arrayModel](db).Filter(query.Array[int64]("nums").Overlaps(2, 3)).Count(ctx)
			if err != nil || n != 2 {
				t.Fatalf("Count with Array.Overlaps = %d, %v; want 2", n, err)
			}
			if ch, err := orm.Diff[arrayModel](ctx, db); err != nil || !ch.Empty() {
				t.Fatalf("Diff after AutoMigrate = %+v, %v; want no changes", ch, err)
			}
		})
	}
}

// fixedArrays has fixed-size arrays for native array columns, and one of 16 bytes
// for a uuid column, as a value and through a pointer.
type fixedArrays struct {
	ID    [16]byte  `orm:"id,pk,type:uuid"`
	Nums  [3]int    `orm:"nums,type:bigint[]"`
	Names [2]string `orm:"names,type:text[]"`
	Ref   *[16]byte `orm:"ref,type:uuid"`
}

// TestFixedArrayFieldOnNativeArrays: on a backend with native array columns a
// fixed-size array field with no codec is an array column, and one of 16 bytes a
// uuid column, through both front-ends.
func TestFixedArrayFieldOnNativeArrays(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatArray) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "fixed_arrays")
			t.Cleanup(func() { dropTables(t, db, "fixed_arrays") })
			if err := orm.AutoMigrate[fixedArrays](ctx, db); err != nil {
				t.Fatalf("AutoMigrate: %v", err)
			}
			full := fixedArrays{ID: [16]byte{1, 0xff}, Nums: [3]int{1, 2, 3}, Names: [2]string{"a", "b"}, Ref: &[16]byte{2}}
			if err := orm.NewRepo[fixedArrays](db).Create(ctx, &full); err != nil {
				t.Fatalf("orm Create: %v", err)
			}
			bare := fixedArrays{ID: [16]byte{3}, Nums: [3]int{4, 5, 6}}
			if err := query.NewRepo[fixedArrays](db).InsertMany(ctx, []fixedArrays{bare}); err != nil {
				t.Fatalf("query InsertMany: %v", err)
			}
			for _, want := range []fixedArrays{full, bare} {
				got, err := orm.NewRepo[fixedArrays](db).Get(ctx, want.ID)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("Get = %+v, %v; want %+v", got, err, want)
				}
			}
			if ch, err := orm.Diff[fixedArrays](ctx, db); err != nil || !ch.Empty() {
				t.Errorf("Diff after AutoMigrate = %+v, %v; want no changes", ch, err)
			}
		})
	}
}

func checkUnstorable[T any](ctx context.Context, t *testing.T, db *liteorm.DB, o *countObserver, v T, field string) {
	t.Helper()
	before := o.n
	_, selErr := query.Select[T](db).All(ctx)
	_, updErr := query.Update[T](db).Set(query.Col[int64]("id").To(1)).Where("1 = 1").Exec(ctx)
	_, delErr := query.Delete[T](db).Where("1 = 1").Exec(ctx)
	for op, err := range map[string]error{
		"AutoMigrate":       orm.AutoMigrate[T](ctx, db),
		"orm Create":        orm.NewRepo[T](db).Create(ctx, &v),
		"query Insert":      query.NewRepo[T](db).Insert(ctx, &v),
		"query InsertMany":  query.NewRepo[T](db).InsertMany(ctx, []T{v}),
		"query Upsert":      query.NewRepo[T](db).Upsert(ctx, &v, query.OnConflict("id")),
		"query Repo.Update": query.NewRepo[T](db).Update(ctx, &v),
		"query Repo.Delete": query.NewRepo[T](db).Delete(ctx, 1),
		"query Select":      selErr,
		"query Update":      updErr,
		"query Delete":      delErr,
	} {
		if err == nil || !strings.Contains(err.Error(), "field "+field+":") || !strings.Contains(err.Error(), "codec:json") {
			t.Errorf("%s on %T: %v; want an error naming field %s and codec:json", op, v, err, field)
		}
	}
	if o.n != before {
		t.Errorf("%T: %d statements ran", v, o.n-before)
	}
}

// TestNativeArrayIntoResultStruct: a Postgres array still reads into a slice
// field of a result struct, which needs no codec because the driver scans it.
func TestNativeArrayIntoResultStruct(t *testing.T) {
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres array test")
	}
	ctx := context.Background()
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	type arrays struct {
		Tags []string `db:"tags"`
		Nums []int64  `db:"nums"`
	}
	got, err := query.Raw[arrays](ctx, db, "SELECT ARRAY['a','b']::text[] AS tags, ARRAY[1,2]::bigint[] AS nums")
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Tags, []string{"a", "b"}) || !slices.Equal(got[0].Nums, []int64{1, 2}) {
		t.Errorf("Raw = %+v, %v; want both arrays", got, err)
	}
}
