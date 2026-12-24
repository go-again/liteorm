package conformance_test

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type clockTyped struct {
	ID int64
	At clockValue `gorm:"type:datetime"`
}

type clockRequired struct {
	ID int64
	At *clockValue `orm:",notnull"`
}

// TestStructFieldWithColumnOptionAllBackends: a struct field whose tag has a
// column option and no name is a column, so both front-ends refuse the model
// before any SQL instead of leaving the column out.
func TestStructFieldWithColumnOptionAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			checkUnstorable(ctx, t, b.db, o, clockTyped{}, "At")
			checkUnstorable(ctx, t, b.db, o, clockRequired{}, "At")
		})
	}
}

// nullNames has a slice of a type that converts itself, without a tag.
type nullNames struct {
	ID    int64
	Names []sql.NullString
}

type nullCounts struct {
	ID     int64
	Counts []sql.NullInt64 `orm:",type:bigint[]"`
}

// TestSliceOfScannersAllBackends: a slice of a type that converts itself is an
// array column, not an association: written and read where there are native
// arrays, and refused before any SQL elsewhere.
func TestSliceOfScannersAllBackends(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			if !db.Dialect().Features().Has(dialect.FeatArray) {
				checkUnstorable(ctx, t, db, o, nullNames{}, "Names")
				checkUnstorable(ctx, t, db, o, nullCounts{}, "Counts")
				return
			}
			dropTables(t, db, "null_names", "null_counts")
			t.Cleanup(func() { dropTables(t, db, "null_names", "null_counts") })
			if _, err := db.ExecContext(ctx, "CREATE TABLE null_names (id bigserial PRIMARY KEY, names text[])"); err != nil {
				t.Fatal(err)
			}
			names := nullNames{Names: []sql.NullString{{String: "a", Valid: true}, {}}}
			if err := query.NewRepo[nullNames](db).Insert(ctx, &names); err != nil {
				t.Fatalf("query Insert: %v", err)
			}
			if got, err := orm.NewRepo[nullNames](db).Get(ctx, names.ID); err != nil || !reflect.DeepEqual(got, names) {
				t.Errorf("orm Get = %+v, %v; want %+v", got, err, names)
			}
			if err := orm.AutoMigrate[nullCounts](ctx, db); err != nil {
				t.Fatalf("AutoMigrate: %v", err)
			}
			counts := nullCounts{Counts: []sql.NullInt64{{}, {Int64: 7, Valid: true}}}
			if err := orm.NewRepo[nullCounts](db).Create(ctx, &counts); err != nil {
				t.Fatalf("orm Create: %v", err)
			}
			if got, err := query.Select[nullCounts](db).All(ctx); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], counts) {
				t.Errorf("Select = %+v, %v; want %+v", got, err, counts)
			}
		})
	}
}
