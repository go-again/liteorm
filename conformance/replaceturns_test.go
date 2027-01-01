package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type turnOwner struct {
	ID    int64       `orm:"id,pk,noauto"`
	Tags  []*turnTag  `orm:"m2m:rt_links,joinfk:owner_id,joinref:tag_id"`
	Items []*turnItem `orm:"fk:owner_id"`
}

type turnTag struct {
	ID int64 `orm:"id,pk,noauto"`
}

type turnItem struct {
	ID      int64  `orm:"id,pk,noauto"`
	OwnerID *int64 `orm:"owner_id"`
}

func (turnOwner) TableName() string { return "rt_owners" }
func (turnTag) TableName() string   { return "rt_tags" }
func (turnItem) TableName() string  { return "rt_items" }

// TestReplaceTakesTurns: of several Replace calls at once for an owner that has links, the
// set of one remains, and not the links of several, also when each takes away the links
// that the others wait for.
func TestReplaceTakesTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const sessions, rounds = 4, 15
	retry := liteorm.RetryPolicy{MaxAttempts: 50, Backoff: func(int) time.Duration { return time.Duration(rand.IntN(3000)) * time.Microsecond }}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/turns.db", liteorm.WithPool(liteorm.PoolLimits{MaxOpen: sessions, MaxIdle: sessions})) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "rt_links", "rt_items", "rt_tags", "rt_owners")
			t.Cleanup(func() { dropTables(t, b.db, "rt_links", "rt_items", "rt_tags", "rt_owners") })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{turnOwner{}, turnTag{}, turnItem{}}); err != nil {
				t.Fatal(err)
			}
			owner := &turnOwner{ID: 1}
			if err := orm.NewRepo[turnOwner](b.db).Create(ctx, owner); err != nil {
				t.Fatal(err)
			}
			tags, items := make([]*turnTag, sessions+1), make([]*turnItem, sessions+1)
			for i := range tags {
				tags[i], items[i] = &turnTag{ID: int64(i + 1)}, &turnItem{ID: int64(i + 1)}
			}
			if err := orm.NewRepo[turnTag](b.db).CreateMany(ctx, tags, 0); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[turnItem](b.db).CreateMany(ctx, items, 0); err != nil {
				t.Fatal(err)
			}
			replace := func(i int) error {
				return errors.Join(liteorm.TransactionRetry(ctx, b.db, retry, func(tx *liteorm.Tx) error {
					linked, err := orm.AssociationOf[turnOwner, turnTag](tx, owner, "Tags")
					if err != nil {
						return err
					}
					return linked.Replace(ctx, tags[i])
				}), liteorm.TransactionRetry(ctx, b.db, retry, func(tx *liteorm.Tx) error {
					owned, err := orm.AssociationOf[turnOwner, turnItem](tx, owner, "Items")
					if err != nil {
						return err
					}
					item := *items[i]
					return owned.Replace(ctx, &item)
				}))
			}
			for round := range rounds {
				if err := replace(sessions); err != nil { // none of the sets below
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				for i := range sessions {
					wg.Go(func() {
						if err := replace(i); err != nil {
							t.Errorf("round %d: %v", round, err)
						}
					})
				}
				wg.Wait()
				for _, from := range []string{"tag_id FROM rt_links", "id FROM rt_items"} {
					ids, err := query.Raw[int64](ctx, b.db, fmt.Sprintf("SELECT %s WHERE owner_id = 1", from))
					if err != nil {
						t.Fatal(err)
					}
					slices.Sort(ids)
					if len(ids) != 1 {
						t.Fatalf("round %d: %s: %v are linked, want the one of one call", round, from, ids)
					}
				}
			}
		})
	}
}
