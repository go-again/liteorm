package conformance_test

import (
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type diUser struct {
	ID   int64
	Mail string `orm:"mail,size:40,unique"`
	Name string `orm:"name,size:40,unique"`
}

func (diUser) TableName() string { return "di_users" }

// TestDoNothingWithoutColumn: without a conflict column a row that conflicts on any unique key
// is left out, on every database but SQL Server.
func TestDoNothingWithoutColumn(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendMSSQL {
			continue
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "di_users")
			t.Cleanup(func() { dropTables(t, b.db, "di_users") })
			if err := orm.AutoMigrate[diUser](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			skip := query.OnConflict().DoNothing()
			repo := query.NewRepo[diUser](b.db)
			if err := repo.InsertMany(ctx, []diUser{{Mail: "a", Name: "x"}, {Mail: "b", Name: "y"}}); err != nil {
				t.Fatal(err)
			}
			if err := repo.Upsert(ctx, &diUser{Mail: "a", Name: "new"}, skip); err != nil {
				t.Errorf("Upsert: %v", err)
			}
			if err := repo.UpsertMany(ctx, []diUser{{Mail: "c", Name: "y"}, {Mail: "d", Name: "z"}}, skip); err != nil {
				t.Errorf("UpsertMany: %v", err)
			}
			n, err := query.InsertFrom[diUser](b.db, query.Select[diUser](b.db)).
				Set(query.Col[string]("mail").ToExpr("CONCAT(mail, '')"), query.Col[string]("name").ToExpr("CONCAT(name, '1')")).OnConflict(skip).Exec(ctx)
			if err != nil || n != 0 {
				t.Errorf("InsertFrom stored %d rows, %v; want none", n, err)
			}
			got, err := query.Pluck(ctx, query.Select[diUser](b.db).OrderBy(query.Asc(query.Col[string]("mail"))), query.Col[string]("mail"))
			if err != nil || len(got) != 3 || got[2] != "d" {
				t.Errorf("the rows are %v, %v; want a, b and d", got, err)
			}
		})
	}
}
