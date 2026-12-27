package conformance_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type scStatus string

type scArrays struct {
	ID       int64
	Tags     []string
	Statuses []scStatus
	Nums     []int64
	Small    [3]int16
	Rates    []float64
	Flags    []bool
	Times    []time.Time
	Blobs    [][]byte
	Key      [16]byte
	Ref      *[16]byte
	Refs     []uuid.UUID
	Grid     [][]int
}

func (scArrays) TableName() string { return "sc_arrays" }

type scOddBytes struct {
	ID  int64
	Sum [4]byte
}

func (scOddBytes) TableName() string { return "sc_odd" }

type scBefore struct {
	ID int64
}

func (scBefore) TableName() string { return "sc_arrays" }

// TestSliceFieldsGetArrayColumns: on a backend with array columns AutoMigrate gives a slice or
// an array an array column of its elements and 16 bytes a uuid, in a new table and in one that
// exists, and the values go in and come back. A field with no such column is an error before
// anything is created.
func TestSliceFieldsGetArrayColumns(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatArray) {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "sc_arrays", "sc_odd")
			t.Cleanup(func() { dropTables(t, db, "sc_arrays", "sc_odd") })
			id := uuid.MustParse("8f14e45f-ceea-467f-a0e6-1f2a3b4c5d6e")
			row := scArrays{
				Tags: []string{"a", `b "c", {d}`}, Statuses: []scStatus{"on"}, Nums: []int64{1, -2}, Small: [3]int16{1, 2, 3}, Rates: []float64{1.5},
				Flags: []bool{true, false}, Times: []time.Time{time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)}, Blobs: [][]byte{{0, 1}, {}},
				Key: id, Ref: (*[16]byte)(&id), Refs: []uuid.UUID{id}, Grid: [][]int{{1, 2}, {3, 4}},
			}
			for _, before := range []bool{false, true} {
				dropTables(t, db, "sc_arrays")
				if before {
					if err := orm.AutoMigrate[scBefore](ctx, db); err != nil {
						t.Fatal(err)
					}
				}
				for range 2 {
					if err := orm.AutoMigrate[scArrays](ctx, db); err != nil {
						t.Fatal(err)
					}
				}
				if ch, err := orm.Diff[scArrays](ctx, db); err != nil || !ch.Empty() {
					t.Errorf("Diff = %+v, %v; want no difference", ch, err)
				}
				one := row
				if err := orm.NewRepo[scArrays](db).Create(ctx, &one); err != nil {
					t.Fatal(err)
				}
				if err := query.NewRepo[scArrays](db).InsertMany(ctx, []scArrays{row, {}}); err != nil {
					t.Fatal(err)
				}
				got, err := query.Select[scArrays](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
				if err != nil || len(got) != 3 {
					t.Fatalf("%d rows, %v; want 3", len(got), err)
				}
				for i := range got {
					for j := range got[i].Times {
						got[i].Times[j] = got[i].Times[j].UTC()
					}
					want := row
					if i == 2 {
						want = scArrays{}
					}
					if want.ID = got[i].ID; !reflect.DeepEqual(got[i], want) {
						t.Errorf("row %d\n got %+v\nwant %+v", i, got[i], want)
					}
				}
				if n, err := query.Select[scArrays](db).Filter(query.Array[string]("tags").ContainsAll("a")).Count(ctx); err != nil || n != 2 {
					t.Errorf("%d rows with a tag, %v; want 2", n, err)
				}
			}
			err := orm.AutoMigrateAll(ctx, db, []any{scOddBytes{}})
			if err == nil || !strings.HasPrefix(err.Error(), "orm: model scOddBytes: field Sum: ") || !strings.Contains(err.Error(), "type:") {
				t.Errorf("AutoMigrate of a [4]byte = %v, want an error that names the field", err)
			}
			if cols, err := orm.IntrospectColumnTypes(ctx, db, "sc_odd"); len(cols) > 0 {
				t.Errorf("the table was created: %v, %v", cols, err)
			}
			execAll(t, db, "CREATE TABLE sc_odd (id BIGSERIAL PRIMARY KEY, sum SMALLINT[] NOT NULL)")
			odd := scOddBytes{Sum: [4]byte{1, 2, 3, 255}}
			if err := errors.Join(orm.AutoMigrate[scOddBytes](ctx, db), orm.NewRepo[scOddBytes](db).Create(ctx, &odd)); err != nil {
				t.Errorf("with a column made by hand: %v", err)
			}
			if got, err := query.Select[scOddBytes](db).First(ctx); err != nil || got != odd {
				t.Errorf("read %+v, %v; want %+v", got, err, odd)
			}
		})
	}
}
