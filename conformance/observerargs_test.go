package conformance_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type oaUser struct {
	ID    int64
	Name  string `orm:"name,size:40"`
	Email string `orm:"email,size:40,unique"`
}

func (oaUser) TableName() string { return "oa_users" }

// oaRedactor hides the arguments it is given, before the statement and after it.
type oaRedactor struct{ seen []any }

func (r *oaRedactor) hide(ev *liteorm.QueryEvent) {
	r.seen = append(r.seen, ev.Args...)
	for i := range ev.Args {
		ev.Args[i] = "***"
	}
}

func (r *oaRedactor) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	r.hide(ev)
	return ctx
}

func (r *oaRedactor) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) { r.hide(ev) }

// TestObserverRedactsArgs: what an observer writes to the event's arguments reaches
// neither the statement nor the slice of the caller.
func TestObserverRedactsArgs(t *testing.T) {
	ctx := context.Background()
	obs := &oaRedactor{}
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "args.db"), liteorm.WithObserver(obs)) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "oa_users")
			t.Cleanup(func() { dropTables(t, b.db, "oa_users") })
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(orm.AutoMigrate[oaUser](ctx, b.db))
			ann := &oaUser{Name: "ann", Email: "ann@x"}
			obs.seen = nil
			check(orm.NewRepo[oaUser](b.db).Create(ctx, ann))
			if !slices.Contains(obs.seen, any("ann@x")) {
				t.Errorf("the observer saw %v, want the values", obs.seen)
			}
			check(liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				users := orm.NewRepo[oaUser](tx)
				if err := users.CreateInBatches(ctx, []*oaUser{{Name: "bob", Email: "bob@x"}, {Name: "cat", Email: "cat@x"}}, 10); err != nil {
					return err
				}
				ann.Name = "anna"
				return users.Update(ctx, ann)
			}))
			_, err := query.NewRepo[oaUser](b.db).InsertIfAbsent(ctx, &oaUser{Name: "dan", Email: "dan@x"}, "email")
			check(err)
			stmt := b.db.Dialect().AppendPlaceholder([]byte("UPDATE oa_users SET name = "), 1)
			stmt = b.db.Dialect().AppendPlaceholder(append(stmt, " WHERE email = "...), 2)
			args := []any{"bobby", "bob@x"}
			_, err = b.db.ExecContext(ctx, string(stmt), args...)
			check(err)
			if want := []any{"bobby", "bob@x"}; !slices.Equal(args, want) {
				t.Errorf("the caller's arguments are %v, want %v", args, want)
			}
			got, err := query.Select[oaUser](b.db).Filter(query.Col[string]("email").In("ann@x", "bob@x", "cat@x", "dan@x")).
				OrderBy(query.Asc(query.Col[string]("email"))).All(ctx)
			check(err)
			var names []string
			for _, u := range got {
				names = append(names, u.Name)
			}
			if want := []string{"anna", "bobby", "cat", "dan"}; !slices.Equal(names, want) {
				t.Errorf("names %q, want %q", names, want)
			}
		})
	}
}
