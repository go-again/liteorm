package conformance_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"liteorm.org/orm"
	"liteorm.org/query"
)

// stopSite is a struct stored through a codec.
type stopSite struct{ Name string }

// stopRow holds what a NULL column can be read into, and writes one.
type stopRow struct {
	ID      int64
	RouteID int64          `orm:"route_id"`
	Site    *stopSite      `orm:"site,codec:json"`
	Seen    *time.Time     `orm:"seen_at,codec:unixtime"`
	Attrs   map[string]any `orm:"attrs,codec:gob"`
}

func (stopRow) TableName() string { return "stops" }

// stopStruct and stopTime read the same table into fields that hold no NULL.
type stopStruct struct {
	ID      int64
	RouteID int64    `orm:"route_id"`
	Site    stopSite `orm:"site,codec:json"`
}

func (stopStruct) TableName() string { return "stops" }

type stopTime struct {
	ID      int64
	RouteID int64     `orm:"route_id"`
	Seen    time.Time `gorm:"column:seen_at;serializer:unixtime"`
}

func (stopTime) TableName() string { return "stops" }

type stopRoute struct {
	ID    int64
	Stops []stopStruct `orm:"fk:route_id"`
	Times []stopTime   `orm:"m2m:route_stops,joinfk:route_id,joinref:stop_id"`
}

func (stopRoute) TableName() string { return "routes" }

// TestNullIntoCodecFieldAllBackends: a NULL read into a field with a codec whose
// type can't hold it is an error naming the column in every read path, eager loads
// included, as it is for a field without a codec; a pointer and a map keep it
// apart from the zero value.
func TestNullIntoCodecFieldAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range singleConnBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "route_stops", "stops", "routes")
			t.Cleanup(func() { dropTables(t, db, "route_stops", "stops", "routes") })
			if err := orm.AutoMigrate[stopRow](ctx, db); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrate[stopRoute](ctx, db); err != nil {
				t.Fatal(err)
			}
			route := stopRoute{}
			if err := orm.NewRepo[stopRoute](db).Create(ctx, &route); err != nil {
				t.Fatal(err)
			}
			stop := stopRow{RouteID: route.ID}
			if err := query.NewRepo[stopRow](db).Insert(ctx, &stop); err != nil {
				t.Fatal(err)
			}
			times, err := orm.AssociationOf[stopRoute, stopTime](db, &route, "Times")
			if err == nil {
				err = times.Attach(ctx, &stopTime{ID: stop.ID})
			}
			if err != nil {
				t.Fatal(err)
			}

			_, structSel := query.Select[stopStruct](db).All(ctx)
			_, timeSel := query.Select[stopTime](db).All(ctx)
			_, rawErr := query.Raw[stopStruct](ctx, db, "SELECT id, route_id, site FROM stops")
			_, findErr := orm.NewRepo[stopStruct](db).Find(ctx)
			_, getErr := orm.NewRepo[stopTime](db).Get(ctx, stop.ID)
			var iterErr error
			for _, err := range query.Select[stopStruct](db).Iter(ctx) {
				iterErr = err
			}
			manyErr := orm.Load[stopRoute, stopStruct](ctx, db, []stopRoute{route}, "Stops")
			joinErr := orm.Load[stopRoute, stopTime](ctx, db, []stopRoute{route}, "Times")
			pathErr := orm.LoadPath(ctx, db, []stopRoute{route}, "Stops")
			joinPathErr := orm.LoadPath(ctx, db, []stopRoute{route}, "Times")
			for op, c := range map[string]struct {
				err error
				col string
			}{
				"Select of a struct": {structSel, "site"}, "Select of a time": {timeSel, "seen_at"}, "Raw": {rawErr, "site"},
				"orm Find": {findErr, "site"}, "orm Get": {getErr, "seen_at"}, "Iter": {iterErr, "site"},
				"has-many Load": {manyErr, "site"}, "many-to-many Load": {joinErr, "seen_at"}, "has-many LoadPath": {pathErr, "site"}, "many-to-many LoadPath": {joinPathErr, "seen_at"},
			} {
				if c.err == nil || !strings.Contains(c.err.Error(), "NULL") || !strings.Contains(c.err.Error(), c.col) {
					t.Errorf("%s: %v; want an error about NULL in %s", op, c.err, c.col)
				}
			}
			got, err := orm.NewRepo[stopRow](db).Get(ctx, stop.ID)
			if err != nil || got.Site != nil || got.Seen != nil || len(got.Attrs) != 0 {
				t.Errorf("fields that hold NULL = %+v, %v; want them unset", got, err)
			}
		})
	}
}
