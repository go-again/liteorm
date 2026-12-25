package conformance_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type elItem struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (elItem) TableName() string { return "el_items" }

// TestListWithoutRows: every read that returns a slice returns an empty one, not nil, when
// it finds no rows, and nil with an error.
func TestListWithoutRows(t *testing.T) {
	ctx := context.Background()
	name := query.Col[string]("name")
	sel := query.Select[elItem]
	const all, scalar = "SELECT id, name FROM el_items", "SELECT name FROM el_items"
	type read func(sess liteorm.Session) (any, error)
	reads := map[string]read{
		"All":             func(s liteorm.Session) (any, error) { return sel(s).All(ctx) },
		"All, limited":    func(s liteorm.Session) (any, error) { return sel(s).Limit(0).All(ctx) },
		"All of a set":    func(s liteorm.Session) (any, error) { return sel(s).Union(sel(s)).All(ctx) },
		"Into":            func(s liteorm.Session) (any, error) { return query.Into[elItem, elItem](ctx, sel(s), name.Expr()) },
		"Pluck":           func(s liteorm.Session) (any, error) { return query.Pluck(ctx, sel(s), name) },
		"PluckExpr":       func(s liteorm.Session) (any, error) { return query.PluckExpr[elItem, string](ctx, sel(s), "name") },
		"Raw":             func(s liteorm.Session) (any, error) { return query.Raw[elItem](ctx, s, all) },
		"Raw of a scalar": func(s liteorm.Session) (any, error) { return query.Raw[string](ctx, s, scalar) },
		"RawWithMarkers": func(s liteorm.Session) (any, error) {
			return query.RawWithMarkers[elItem](ctx, s, all+" WHERE id = ?", 1)
		},
		"query Find": func(s liteorm.Session) (any, error) { return query.NewRepo[elItem](s).Find(ctx, name.Eq("x")) },
		"orm Find":   func(s liteorm.Session) (any, error) { return orm.NewRepo[elItem](s).Find(ctx) },
		"GetByKeys":  func(s liteorm.Session) (any, error) { return orm.NewRepo[elItem](s).GetByKeys(ctx, 1, 2) },
	}
	returning := map[string]read{
		"Update.Returning": func(s liteorm.Session) (any, error) {
			return query.Update[elItem](s).Set(name.To("y")).Filter(name.Eq("x")).Returning(ctx)
		},
		"Delete.Returning": func(s liteorm.Session) (any, error) {
			return query.Delete[elItem](s).Filter(name.Eq("x")).Returning(ctx)
		},
	}
	changes := func(s liteorm.Session) (any, error) {
		return query.Update[elItem](s).Set(name.To("y")).Filter(name.Eq("x")).ReturningChanges(ctx)
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "el_items")
			t.Cleanup(func() { dropTables(t, b.db, "el_items") })
			if err := orm.AutoMigrate[elItem](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			run := map[string]read{
				"GetByKeys of none":     func(s liteorm.Session) (any, error) { return orm.NewRepo[elItem](s).GetByKeys(ctx) },
				"IntrospectColumns":     func(s liteorm.Session) (any, error) { return orm.IntrospectColumns(ctx, s, "el_none") },
				"IntrospectColumnsFull": func(s liteorm.Session) (any, error) { return orm.IntrospectColumnsFull(ctx, s, "el_none") },
				"IntrospectIndexes":     func(s liteorm.Session) (any, error) { return orm.IntrospectIndexes(ctx, s, "el_items") },
			}
			fails := map[string]read{}
			for k, f := range reads {
				run[k], fails[k] = f, f
			}
			if f := b.db.Dialect().Features(); f.Has(dialect.FeatReturning) || f.Has(dialect.FeatOutput) {
				for k, f := range returning {
					run[k], fails[k] = f, f
				}
				if f.Has(dialect.FeatReturningOld) {
					run["ReturningChanges"], fails["ReturningChanges"] = changes, changes
				}
			}
			for k, f := range run {
				got, err := f(b.db)
				if err != nil {
					t.Errorf("%s: %v", k, err)
					continue
				}
				if j, err := json.Marshal(got); string(j) != "[]" || reflect.ValueOf(got).IsNil() {
					t.Errorf("%s = %#v, %s in JSON (%v); want an empty slice", k, got, j, err)
				}
			}
			dropTables(t, b.db, "el_items")
			for k, f := range fails {
				if got, err := f(b.db); err == nil || !reflect.ValueOf(got).IsNil() {
					t.Errorf("%s without its table = %#v, %v; want nil and an error", k, got, err)
				}
			}
		})
	}
}
