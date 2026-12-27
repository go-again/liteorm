package conformance_test

import (
	"context"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type swAuthor struct {
	ID   int64 `orm:"id,pk,noauto"`
	Name string
}

type swPost struct {
	ID        int64 `orm:"id,pk,noauto"`
	Title     string
	AuthorID  int64
	Author    *swAuthor
	UpdatedAt time.Time `orm:"updated_at,autoupdatetime"`
}

func (swAuthor) TableName() string { return "sw_authors" }
func (swPost) TableName() string   { return "sw_posts" }

// TestWritesOfOneRow: a partial update stamps the update time only when it is named, a
// write takes a belongs-to key from its field and never from the struct beside it, and of
// several first saves of one key each stores the row or is ErrUnique, where an upsert
// always succeeds.
func TestWritesOfOneRow(t *testing.T) {
	ctx := context.Background()
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "sw_posts", "sw_authors")
			t.Cleanup(func() { dropTables(t, db, "sw_posts", "sw_authors") })
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(orm.AutoMigrateAll(ctx, db, []any{swAuthor{}, swPost{}}))
			posts, updated := orm.NewRepo[swPost](db), query.Col[time.Time]("updated_at")
			must(posts.Create(ctx, &swPost{ID: 1, Title: "a", AuthorID: 1, UpdatedAt: old}))
			stamped := func(name string, want bool) {
				t.Helper()
				p, err := posts.Get(ctx, 1)
				must(err)
				if got := !p.UpdatedAt.Equal(old); got != want {
					t.Errorf("%s: updated_at = %v, written %v, want %v", name, p.UpdatedAt, got, want)
				}
				_, err = query.Update[swPost](db).Set(updated.To(old)).Where("id = 1").Exec(ctx)
				must(err)
			}
			title := query.Col[string]("title")
			must(posts.UpdateOnly(ctx, &swPost{ID: 1, Title: "b"}, "title"))
			stamped("UpdateOnly", false)
			must(posts.UpdateOnly(ctx, &swPost{ID: 1, Title: "c", UpdatedAt: old}, "title", "updated_at"))
			stamped("UpdateOnly that names it", true)
			_, err := query.Update[swPost](db).Set(title.To("d")).Where("id = 1").Exec(ctx)
			must(err)
			stamped("query.Update", false)
			_, err = query.Update[swPost](db).Set(title.To("e"), updated.To(db.Now())).Where("id = 1").Exec(ctx)
			must(err)
			stamped("query.Update that sets it", true)

			for name, write := range map[string]func(context.Context, *swPost) error{"Update": posts.Update, "Save": posts.Save} {
				must(write(ctx, &swPost{ID: 1, AuthorID: 1, Author: &swAuthor{ID: 2, Name: "other"}}))
				if p, err := posts.Get(ctx, 1); err != nil || p.AuthorID != 1 {
					t.Errorf("%s with another author's struct: author_id = %d, %v; want 1", name, p.AuthorID, err)
				}
			}
			if n, err := orm.NewRepo[swAuthor](db).Count(ctx); n != 0 || err != nil {
				t.Errorf("%d authors, %v; want none", n, err)
			}

			at := func(id int64, write func(context.Context, *swPost) error) (failed int) {
				var wg sync.WaitGroup
				var mu sync.Mutex
				for range 8 {
					wg.Go(func() {
						if err := write(ctx, &swPost{ID: id, Title: "x"}); err != nil {
							mu.Lock()
							defer mu.Unlock()
							if failed++; !liteorm.IsUniqueViolation(err) {
								t.Errorf("a concurrent write: %v, want ErrUnique or nothing", err)
							}
						}
					})
				}
				wg.Wait()
				if n, err := posts.Where("id = ?", id).Count(ctx); n != 1 || err != nil {
					t.Errorf("%d rows, %v; want 1", n, err)
				}
				return failed
			}
			at(10, posts.Save)
			if n := at(11, func(ctx context.Context, p *swPost) error { return posts.Upsert(ctx, p, query.OnConflict("id")) }); n != 0 {
				t.Errorf("%d of 8 upserts of one key failed", n)
			}
		})
	}
}
