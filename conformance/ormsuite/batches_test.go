package ormsuite

import (
	"context"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

// TestFindInBatchesPagesOnce: the view's Offset skips rows once at the start of
// the scan and its Limit caps the total, in primary-key order, whatever the
// batch size.
func TestFindInBatchesPagesOnce(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	var ids []int64
	for range 10 {
		u := &User{Name: "fib-page"}
		mustCreate(t, u)
		ids = append(ids, u.ID)
	}
	view := orm.NewRepo[User](DB).Where("name = ?", "fib-page")
	var got []int64
	err := view.Offset(1).Limit(7).FindInBatches(ctx, 3, func(batch []User) error {
		for _, u := range batch {
			got = append(got, u.ID)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, ids[1:8]) {
		t.Errorf("scanned %v, want %v", got, ids[1:8])
	}
}

// TestLoadAgainDropsRemovedRelations: loading a relation again replaces what
// the previous load assigned, so a pet or account removed in between, or a
// company the user no longer points at, is gone from the parent. The pets are an empty
// slice, not nil.
func TestLoadAgainDropsRemovedRelations(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	u := seedUser(t, "reload", Config{Account: true, Pets: 1, Company: true})
	users := []User{*u}
	users[0].Pets, users[0].Account, users[0].Company = nil, nil, nil
	pre := orm.NewPreloader[User](DB).With("Pets").With("Account").With("Company")
	if err := pre.Load(ctx, users); err != nil {
		t.Fatal(err)
	}
	if len(users[0].Pets) != 1 || users[0].Account == nil || users[0].Company == nil {
		t.Fatalf("first load: pets %v, account %v, company %v", users[0].Pets, users[0].Account, users[0].Company)
	}

	if err := orm.NewRepo[Pet](DB).Delete(ctx, &u.Pets[0]); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[Account](DB).Delete(ctx, u.Account); err != nil {
		t.Fatal(err)
	}
	users[0].CompanyID = 0
	if err := pre.Load(ctx, users); err != nil {
		t.Fatal(err)
	}
	if users[0].Pets == nil || len(users[0].Pets) != 0 || users[0].Account != nil || users[0].Company != nil {
		t.Errorf("second load kept: pets %v, account %v, company %v", users[0].Pets, users[0].Account, users[0].Company)
	}
}

// TestCreateInBatchesAllOrNothing: a database error in a later batch leaves no
// row of the call written.
func TestCreateInBatchesAllOrNothing(t *testing.T) {
	useDB(t)
	ctx := context.Background()
	repo := orm.NewRepo[Language](DB)
	mustCreate(t, &Language{Code: "ciba-taken", Name: "taken"})
	langs := []*Language{{Code: "ciba-1"}, {Code: "ciba-2"}, {Code: "ciba-3"}, {Code: "ciba-taken"}}
	if err := repo.CreateInBatches(ctx, langs, 2); !errors.Is(err, liteorm.ErrUnique) {
		t.Fatalf("err = %v, want a unique violation", err)
	}
	n, err := repo.Where("code LIKE ?", "ciba-%").Count(ctx)
	if err != nil || n != 1 {
		t.Errorf("rows = %d, %v; want only the pre-existing one", n, err)
	}
}
