package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
)

type lmPerson struct {
	ID        int64
	Addresses []lmAddress `orm:"m2m:lm_person_address"`
}
type lmAddress struct{ ID int64 }

// lmStay is the join table of lmPerson.Addresses with a key and a column of its own, which
// may hold a pair more than once.
type lmStay struct {
	ID          int64
	LmPersonID  int64
	LmAddressID int64
	Role        string `orm:"role,notnull,size:20"`
}

func (lmStay) TableName() string { return "lm_person_address" }

// TestJoinTableWithItsOwnModel: a join table that a model in the call describes is made from
// that model, wherever it stands among the models.
func TestJoinTableWithItsOwnModel(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() { dropTables(t, b.db, "lm_person_address", "lm_person", "lm_address") }
			t.Cleanup(drop)
			for order, models := range map[string][]any{
				"first": {lmStay{}, lmPerson{}, lmAddress{}},
				"last":  {lmPerson{}, lmAddress{}, lmStay{}},
			} {
				drop()
				for range 2 {
					if err := orm.AutoMigrateAll(ctx, b.db, models); err != nil {
						t.Fatalf("%s: %v", order, err)
					}
				}
				cols, err := orm.IntrospectColumnsFull(ctx, b.db, "lm_person_address")
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range cols {
					if (c.PKPos > 0) != (c.Name == "id") || c.Name == "role" && !c.NotNull {
						t.Errorf("%s: column %+v", order, c)
					}
				}
				p, a := lmPerson{}, lmAddress{}
				if err := orm.NewRepo[lmPerson](b.db).Create(ctx, &p); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[lmAddress](b.db).Create(ctx, &a); err != nil {
					t.Fatal(err)
				}
				for _, role := range []string{"home", "work"} {
					v := lmStay{LmPersonID: p.ID, LmAddressID: a.ID, Role: role}
					if err := orm.NewRepo[lmStay](b.db).Create(ctx, &v); err != nil || v.ID == 0 {
						t.Errorf("%s: %+v, %v", order, v, err)
					}
				}
			}
			// The table was made from the relation, in an earlier call.
			drop()
			if err := orm.AutoMigrateAll(ctx, b.db, []any{lmPerson{}, lmAddress{}}); err != nil {
				t.Fatal(err)
			}
			err := orm.AutoMigrate[lmStay](ctx, b.db)
			if b.id == conformance.BackendSQLite {
				if err == nil || !strings.Contains(err.Error(), "AutoMigrateAll") {
					t.Errorf("a key SQLite can't add: %v", err)
				}
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}
