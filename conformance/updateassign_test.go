package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type uaCountry struct {
	Code    string `orm:"code,pk,size:2"`
	Name    string `orm:"name,size:40"`
	AddedBy string `gorm:"column:added_by;size:20;<-:create"`
}

func (uaCountry) TableName() string { return "ua_countries" }

// TestUpdateAssignsOnlyWhatUpdatesWrite: the multi-row update refuses the key and a
// create-only column, and writes them when they are unvalidated.
func TestUpdateAssignsOnlyWhatUpdatesWrite(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		db := b.db
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, db, "ua_countries")
			t.Cleanup(func() { dropTables(t, db, "ua_countries") })
			if err := orm.AutoMigrate[uaCountry](ctx, db); err != nil {
				t.Fatal(err)
			}
			repo := query.NewRepo[uaCountry](db)
			old := uaCountry{Code: "FX", Name: "France", AddedBy: "ada"}
			if err := repo.Insert(ctx, &old); err != nil {
				t.Fatal(err)
			}
			code, addedBy, name := query.Col[string]("code"), query.Col[string]("added_by"), query.Col[string]("name")
			update := func(as ...query.Assignment) error {
				_, err := query.Update[uaCountry](db).Set(as...).Filter(code.Eq("FX")).Exec(ctx)
				return err
			}
			for col, a := range map[string]query.Assignment{"code": code.To("FR"), "added_by": addedBy.ToExpr("'x'")} {
				if err := update(name.To("changed"), a); err == nil || !strings.Contains(err.Error(), `cannot assign column "`+col+`"`) {
					t.Errorf("%s: err = %v", col, err)
				}
			}
			if got, err := repo.Get(ctx, "FX"); err != nil || got != old {
				t.Errorf("after the refusals: %+v, %v; want %+v", got, err, old)
			}
			if err := update(code.Unvalidated().To("FR"), addedBy.Unvalidated().To("bob")); err != nil {
				t.Fatal(err)
			}
			if got, err := repo.Get(ctx, "FR"); err != nil || got != (uaCountry{"FR", "France", "bob"}) {
				t.Errorf("after the unvalidated update: %+v, %v", got, err)
			}
		})
	}
}
