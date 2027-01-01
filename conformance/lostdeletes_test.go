package conformance_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
)

type (
	ldUser struct{ ID int64 }
	ldPost struct {
		ID         int64
		AuthorID   *int64
		ReviewerID *int64
		Author     *ldUser `orm:"fk:author_id,ondelete:cascade"`
		Reviewer   *ldUser `orm:"fk:reviewer_id,ondelete:set null"`
	}
	ldComment struct {
		ID     int64
		PostID int64
		Post   *ldPost `orm:"fk:post_id,ondelete:cascade"`
	}
)

func (ldUser) TableName() string    { return "ld_users" }
func (ldPost) TableName() string    { return "ld_posts" }
func (ldComment) TableName() string { return "ld_comments" }

// TestLostDeleteActions: AutoMigrate warns of a schema whose ON DELETE actions the server can
// leave out, on a server that does, and on no other. On one that doesn't they all work.
func TestLostDeleteActions(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "ld.db"), liteorm.WithLogger(logger)) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			if b.id == conformance.BackendMSSQL {
				t.Skip("refuses a table that two cascading ways lead to")
			}
			drop := func() { dropTables(t, db, "ld_comments", "ld_posts", "ld_users") }
			drop()
			t.Cleanup(drop)
			warned := func(migrate func(context.Context) error) bool {
				t.Helper()
				logs.Reset()
				if err := migrate(ctx); err != nil {
					t.Fatal(err)
				}
				out := logs.String()
				if out == "" {
					return false
				}
				for _, want := range []string{"level=WARN", "table=ld_posts", "references=ld_users", "referred_by=ld_comments", "setting=\"innodb_native_foreign_keys=ON\""} {
					if strings.Count(out, want) != 1 {
						t.Errorf("logged %s\nwant %s once", out, want)
					}
				}
				return true
			}
			if warned(func(ctx context.Context) error { return orm.AutoMigrateAll(ctx, db, []any{ldUser{}, ldPost{}}) }) {
				t.Error("warned without the third table")
			}
			loses := warned(func(ctx context.Context) error { return orm.AutoMigrate[ldComment](ctx, db) })
			if again := warned(func(ctx context.Context) error {
				return orm.AutoMigrateAll(ctx, db, []any{ldUser{}, ldPost{}, ldComment{}})
			}); again != loses {
				t.Errorf("warned %v with all models, %v with the last", again, loses)
			}
			if warned(func(ctx context.Context) error { return orm.AutoMigrate[ldUser](ctx, db) }) {
				t.Error("warned for a model that names no action")
			}

			u := &ldUser{}
			if err := orm.NewRepo[ldUser](db).Create(ctx, u); err != nil {
				t.Fatal(err)
			}
			posts := orm.NewRepo[ldPost](db)
			reviewed := &ldPost{ReviewerID: &u.ID}
			for _, p := range []*ldPost{{AuthorID: &u.ID}, reviewed} {
				if err := posts.Create(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			if err := orm.NewRepo[ldUser](db).Delete(ctx, u); err != nil {
				t.Fatal(err)
			}
			left, err := posts.Find(ctx)
			if err != nil || len(left) != 1 || left[0].ID != reviewed.ID {
				t.Fatalf("posts left: %+v, %v; want the reviewed one", left, err)
			}
			if lost := left[0].ReviewerID != nil; lost != loses {
				t.Errorf("the reviewer's action was left out: %v, and AutoMigrate warned: %v", lost, loses)
			}
		})
	}
}
