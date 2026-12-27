package orm

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

type amRegion struct {
	Code   string    `orm:"code,pk,type:varchar(10)"`
	Shops  []amShop  `orm:"fk:region_code"`
	Tags   []amTag   `orm:"m2m:am_region_tags"`
	Photos []amPhoto `orm:"polymorphic:Owner"`
}

type amShop struct {
	Code       string  `orm:"code,pk,type:char(4)"`
	RegionCode *string `orm:"region_code,type:varchar(10)"`
}

type amTag struct {
	Name string `orm:"name,pk,type:varchar(20)"`
}

type amPhoto struct {
	ID        int64
	OwnerID   *string `orm:"owner_id,type:varchar(10)"`
	OwnerType string  `orm:"owner_type,type:varchar(30)"`
}

// TestAssociationsMarkDeclaredTypes: every key an association reads or writes by is
// marked with the declared type of the column it meets, in a join table as in the
// model's own, on a dialect that binds by it, and is plain elsewhere.
func TestAssociationsMarkDeclaredTypes(t *testing.T) {
	ctx := context.Background()
	key := "eu"
	regions := func() []amRegion { return []amRegion{{Code: key}, {Code: "us"}} }
	shop, tag, photo := &amShop{Code: "s1"}, &amTag{Name: "new"}, &amPhoto{ID: 7}
	assoc := func(s *recordSession, op string) error {
		owner := &regions()[0]
		shops, err := AssociationOf[amRegion, amShop](s, owner, "Shops")
		if err != nil {
			return err
		}
		tags, err := AssociationOf[amRegion, amTag](s, owner, "Tags")
		if err != nil {
			return err
		}
		photos, err := AssociationOf[amRegion, amPhoto](s, owner, "Photos")
		if err != nil {
			return err
		}
		do := func(append, del, clear, count func() error) error {
			switch op {
			case "Attach":
				return append()
			case "Detach":
				return del()
			case "Clear":
				return clear()
			}
			return count()
		}
		counted := func(_ int64, err error) error { return err }
		for _, err := range []error{
			do(func() error { return shops.Attach(ctx, shop) }, func() error { return shops.Detach(ctx, shop) }, func() error { return shops.Clear(ctx) }, func() error { return counted(shops.Count(ctx)) }),
			do(func() error { return tags.Attach(ctx, tag) }, func() error { return tags.Detach(ctx, tag) }, func() error { return tags.Clear(ctx) }, func() error { return counted(tags.Count(ctx)) }),
			do(func() error { return photos.Attach(ctx, photo) }, func() error { return photos.Detach(ctx, photo) }, func() error { return photos.Clear(ctx) }, func() error { return counted(photos.Count(ctx)) }),
		} {
			if err != nil {
				return err
			}
		}
		return nil
	}
	for name, do := range map[string]func(s *recordSession) error{
		"Load has-many":    func(s *recordSession) error { return Load[amRegion, amShop](ctx, s, regions(), "Shops") },
		"Load m2m":         func(s *recordSession) error { return Load[amRegion, amTag](ctx, s, regions(), "Tags") },
		"Load polymorphic": func(s *recordSession) error { return Load[amRegion, amPhoto](ctx, s, regions(), "Photos") },
		"Attach":           func(s *recordSession) error { return assoc(s, "Attach") },
		"Detach":           func(s *recordSession) error { return assoc(s, "Detach") },
		"Clear":            func(s *recordSession) error { return assoc(s, "Clear") },
		"Count":            func(s *recordSession) error { return assoc(s, "Count") },
	} {
		t.Run(name, func(t *testing.T) {
			s := &recordSession{d: sqlgen.MSSQL}
			if err := do(s); err != nil {
				t.Fatal(err)
			}
			var plain [][]any
			for i, stmt := range s.stmts {
				if len(s.args[i]) == 0 {
					t.Errorf("%s binds nothing", stmt)
				}
				for j, a := range s.args[i] {
					if a == nil || a == int64(7) {
						continue // the detached key, and the photo's integer key
					}
					if m, ok := a.(typedarg.Arg); !ok || m.Kind != typedarg.VarChar {
						t.Errorf("argument %d of %s is %#v, want it marked varchar", j+1, stmt, a)
					}
				}
				plain = append(plain, typedarg.Plain(s.args[i]))
			}
			pg := &recordSession{d: sqlgen.Postgres}
			if err := do(pg); err != nil {
				t.Fatal(err)
			}
			if got, want := fmt.Sprint(pg.args), fmt.Sprint(plain); got != want || strings.Contains(got, "varchar") {
				t.Errorf("Postgres binds %s, want the plain values %s", got, want)
			}
		})
	}
}

// TestMarkedLinkKeepsTheTarget: linking sets a target's foreign key to the owner's
// key itself, not to its marked form.
func TestMarkedLinkKeepsTheTarget(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	shop := &amShop{Code: "s1"}
	owner := &amRegion{Code: "eu"}
	a, err := AssociationOf[amRegion, amShop](&recordSession{d: sqlgen.MSSQL}, owner, "Shops")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Attach(context.Background(), shop); err != nil || shop.RegionCode == nil || *shop.RegionCode != "eu" {
		t.Errorf("Attach sets %v, %v; want eu", shop.RegionCode, err)
	}
	for col, v := range map[string]any{"region_code": at, "nope": "x"} {
		if got, err := a.core.stored(col, v); err != nil || got != v {
			t.Errorf("stored(%q, %v) = %v, %v: a value the column's type says nothing about is marked", col, v, got, err)
		}
	}
}
