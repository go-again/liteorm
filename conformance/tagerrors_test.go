package conformance_test

import (
	"context"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// teUser is a sound model; the types after it are models of its table with a wrong tag.
type teUser struct {
	ID   int64
	Name string `orm:"name,notnull,default:anon,omitzero"`
}

type teTypo struct {
	ID   int64
	Name string `orm:"name,dflt:anon,omitzero"`
}

type teNoDefault struct {
	ID   int64
	Name string `orm:"name,omitzero"`
}

// teTwice has two fields for one column.
type teTwice struct {
	ID    int64
	Name  string
	Alias string `orm:"name"`
}

// teRelated has a wrong option that only orm has a use for.
type teRelated struct {
	ID    int64
	Name  string
	Users []teUser `orm:"fk:id,onDelet:cascade"`
}

func (teUser) TableName() string      { return "te_users" }
func (teTypo) TableName() string      { return "te_users" }
func (teNoDefault) TableName() string { return "te_users" }
func (teTwice) TableName() string     { return "te_users" }
func (teRelated) TableName() string   { return "te_users" }

// TestWrongTag: query and orm refuse a model with a wrong option in a tag, or with two
// fields for one column, with the same words, before they send anything. A struct that only takes a result needs no option
// to be right, and query takes a relation whatever its tag says.
func TestWrongTag(t *testing.T) {
	ctx := context.Background()
	o := &countObserver{}
	for _, b := range singleConnBackends(t, liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "te_users")
			t.Cleanup(func() { dropTables(t, b.db, "te_users") })
			if err := orm.AutoMigrate[teUser](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			if err := query.NewRepo[teUser](b.db).Insert(ctx, &teUser{}); err != nil {
				t.Fatal(err)
			}
			refuse(t, b, o, teTypo{}, `field Name: unknown orm tag option "dflt"`)
			refuse(t, b, o, teNoDefault{}, "field Name: omitzero needs a default:")
			refuse(t, b, o, teTwice{}, `fields Name and Alias both map to column "name"`)

			if got, err := query.Raw[teTypo](ctx, b.db, "SELECT id, name FROM te_users"); err != nil || len(got) != 1 || got[0].Name != "anon" {
				t.Errorf("Raw: %v, %v", got, err)
			}
			if got, err := query.Select[teRelated](b.db).All(ctx); err != nil || len(got) != 1 || got[0].Name != "anon" {
				t.Errorf("a relation's option: %v, %v", got, err)
			}
			if _, err := orm.NewRepo[teRelated](b.db).Find(ctx); err == nil || !strings.Contains(err.Error(), `"onDelet"`) {
				t.Errorf("orm, a relation's option: %v", err)
			}
		})
	}
}

// refuse checks that both front-ends return the error want for the model T, and that o sees
// no statement.
func refuse[T any](t *testing.T, b liveDB, o *countObserver, _ T, want string) {
	t.Helper()
	ctx := context.Background()
	q := query.NewRepo[T](b.db)
	before := o.n
	_, find := query.Select[T](b.db).All(ctx)
	for call, err := range map[string]error{
		"Select":     find,
		"Insert":     q.Insert(ctx, new(T)),
		"InsertMany": q.InsertMany(ctx, make([]T, 2)),
		"Delete":     q.Delete(ctx, 1),
		"orm Create": orm.NewRepo[T](b.db).Create(ctx, new(T)),
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%T, %s: %v; want an error with %q", *new(T), call, err, want)
		}
	}
	if n := o.n - before; n != 0 {
		t.Errorf("%T: %d statements were sent", *new(T), n)
	}
}
