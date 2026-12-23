package conformance_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type switchRow struct {
	ID int64
	On *bool `orm:"is_on"`
}

func (switchRow) TableName() string { return "switches" }

type switchBool struct {
	ID int64
	On bool `orm:"is_on"`
}

func (switchBool) TableName() string { return "switches" }

type switchNull struct {
	ID int64
	On sql.NullBool `orm:"is_on"`
}

func (switchNull) TableName() string { return "switches" }

// TestNullIntoBoolAllBackends: a NULL read into a bool is an error in every read
// path, as it is for an int64; a *bool and a sql.NullBool keep it apart from
// false.
func TestNullIntoBoolAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "switches")
			t.Cleanup(func() { dropTables(t, db, "switches") })
			if err := orm.AutoMigrate[switchRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			off := false
			for _, on := range []*bool{&off, nil} {
				if err := query.NewRepo[switchRow](db).Insert(ctx, &switchRow{On: on}); err != nil {
					t.Fatal(err)
				}
			}
			const all, null = "SELECT id, is_on FROM switches ORDER BY id", "SELECT is_on FROM switches WHERE is_on IS NULL"
			_, rawErr := query.Raw[switchBool](ctx, db, all)
			_, scalarErr := query.Raw[bool](ctx, db, null)
			_, intErr := query.Raw[int64](ctx, db, null)
			_, selErr := query.Select[switchBool](db).All(ctx)
			_, pluckErr := query.Pluck(ctx, query.Select[switchBool](db), query.Col[bool]("is_on"))
			_, findErr := orm.NewRepo[switchBool](db).Find(ctx)
			for op, err := range map[string]error{"Raw": rawErr, "Raw[bool]": scalarErr, "Raw[int64]": intErr, "Select": selErr, "Pluck": pluckErr, "orm Find": findErr} {
				if err == nil || !strings.Contains(err.Error(), "NULL") {
					t.Errorf("%s: %v; want an error about NULL", op, err)
				}
			}
			ptrs, err := query.Select[switchRow](db).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
			if err != nil || len(ptrs) != 2 || ptrs[0].On == nil || *ptrs[0].On || ptrs[1].On != nil {
				t.Errorf("*bool = %+v, %v; want false and nil", ptrs, err)
			}
			nulls, err := query.Raw[switchNull](ctx, db, all)
			if err != nil || len(nulls) != 2 || !nulls[0].On.Valid || nulls[0].On.Bool || nulls[1].On.Valid {
				t.Errorf("sql.NullBool = %+v, %v; want false and NULL", nulls, err)
			}
		})
	}
}
