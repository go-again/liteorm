package conformance_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type sliceField struct {
	ID   int64
	Tags []string
}

type mapField struct {
	ID    int64
	Attrs map[string]any `orm:"attrs,notnull"`
}

// TestSliceAndMapFieldsNeedCodecAllBackends: a model with a slice or map field
// and no codec is refused by both front-ends, before any SQL.
func TestSliceAndMapFieldsNeedCodecAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			checkUnstorable(ctx, t, b.db, o, sliceField{Tags: []string{"a"}}, "Tags")
			checkUnstorable(ctx, t, b.db, o, mapField{Attrs: map[string]any{"a": 1}}, "Attrs")
		})
	}
}

func checkUnstorable[T any](ctx context.Context, t *testing.T, db *liteorm.DB, o *countObserver, v T, field string) {
	t.Helper()
	before := o.n
	_, selErr := query.Select[T](db).All(ctx)
	_, updErr := query.Update[T](db).Set("id", 1).Where("1 = 1").Exec(ctx)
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
