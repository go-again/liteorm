package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type plGroup struct {
	ID      int64     `orm:"id,pk"`
	Name    string    `orm:"name,size:40"`
	OwnerID int64     `orm:"owner_id"`
	Owner   *plUser   // belongs-to
	Claims  []plClaim `orm:"fk:group_id"`
	Users   []plUser  `orm:"m2m:pl_group_users,joinfk:group_id,joinref:user_id"`
	AtFind  string    `orm:"-"`
}

func (g *plGroup) AfterFind(context.Context, *orm.Event[plGroup]) error {
	g.AtFind = fmt.Sprint(g.Owner != nil && g.Owner.Found, len(g.Claims), len(g.Users))
	if g.Name == "refused" {
		return errRefused
	}
	return nil
}

type plClaim struct {
	ID        int64      `orm:"id,pk"`
	GroupID   int64      `orm:"group_id"`
	Name      string     `orm:"name,size:40"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

type plUser struct {
	ID    int64    `orm:"id,pk"`
	Name  string   `orm:"name,size:40"`
	Teams []plTeam `orm:"fk:user_id"`
	Found bool     `orm:"-"`
}

// AfterFind answers ErrNoRows for one row, which must not pass for a group not found.
func (u *plUser) AfterFind(context.Context, *orm.Event[plUser]) error {
	u.Found = true
	if u.Name == "ghost" {
		return liteorm.ErrNoRows
	}
	return nil
}

type plTeam struct {
	ID     int64 `orm:"id,pk"`
	UserID int64 `orm:"user_id"`
}

func (plGroup) TableName() string { return "pl_groups" }
func (plClaim) TableName() string { return "pl_claims" }
func (plUser) TableName() string  { return "pl_users" }
func (plTeam) TableName() string  { return "pl_teams" }

// TestPreload: a view with Preload returns its rows with their relations from every read,
// with one query for each relation, and says so when it can't.
func TestPreload(t *testing.T) {
	ctx := t.Context()
	var log lockLog
	opts := []liteorm.Option{liteorm.WithObserver(&log), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1}), liteorm.WithOptionalRowLocks(true)}
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "pl.db"), opts...) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"pl_group_users", "pl_claims", "pl_teams", "pl_groups", "pl_users"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(orm.AutoMigrateAll(ctx, b.db, []any{plUser{}, plTeam{}, plGroup{}, plClaim{}}))
			users := []plUser{{Name: "zoe"}, {Name: "ann"}, {Name: "ghost"}}
			for i := range users {
				must(orm.NewRepo[plUser](b.db).Create(ctx, &users[i]))
				must(orm.NewRepo[plTeam](b.db).Create(ctx, &plTeam{UserID: users[i].ID}))
			}
			now := time.Now().UTC()
			var ids []any
			for _, name := range []string{"one", "two", "three"} {
				g := plGroup{Name: name, OwnerID: users[0].ID}
				must(orm.NewRepo[plGroup](b.db).Create(ctx, &g))
				must(orm.NewRepo[plClaim](b.db).Create(ctx, &plClaim{GroupID: g.ID, Name: "live"}))
				must(orm.NewRepo[plClaim](b.db).Create(ctx, &plClaim{GroupID: g.ID, Name: "gone", DeletedAt: &now}))
				must(orm.Attach(ctx, b.db, &g, "Users", &users[0], &users[1]))
				ids = append(ids, g.ID)
			}
			id := query.Col[int64]("id")
			repo := orm.NewRepo[plGroup](b.db)
			full := repo.Preload("Owner").Preload("Claims").Preload("Users", orm.LoadOrderBy(query.RawOrderTerm("pl_users.name")))
			finished := func(what string, g plGroup, err error) {
				t.Helper()
				if err != nil {
					t.Errorf("%s: %v", what, err)
				} else if g.AtFind != "true 1 2" || g.Users[0].Name != "ann" || g.Users[0].Teams != nil {
					t.Errorf("%s: %+v", what, g)
				}
			}
			queries := func(what string, want int) {
				t.Helper()
				if got := log.take(); len(got) != want {
					t.Errorf("%s ran %d statements, want %d: %q", what, len(got), want, got)
				}
			}

			log.take()
			g, err := full.Get(ctx, ids[1])
			finished("Get", g, err)
			queries("Get", 4)
			g, err = full.OrderBy(query.Desc(id)).First(ctx)
			finished("First", g, err)
			queries("First", 4)
			all, err := full.OrderBy(query.Asc(id)).Find(ctx)
			must(err)
			queries("Find", 4)
			some, err := full.GetMany(ctx, ids[0], ids[2])
			must(err)
			queries("GetMany", 4)
			var batches []plGroup
			must(full.FindInBatches(ctx, 2, func(rows []plGroup) error { batches = append(batches, rows...); return nil }))
			queries("FindInBatches", 8)
			for _, g := range slices.Concat(all, some, batches) {
				finished("a list", g, nil)
			}
			if len(all) != 3 || len(some) != 2 || len(batches) != 3 {
				t.Errorf("read %d, %d and %d groups", len(all), len(some), len(batches))
			}
			one := query.Col[string]("name").Eq("one")
			got := plGroup{Name: "one"}
			created, err := full.FirstOrCreate(ctx, &got, one)
			finished("FirstOrCreate", got, err)
			got = plGroup{}
			found, err := full.FirstOrInit(ctx, &got, one)
			finished("FirstOrInit", got, err)
			if created || !found {
				t.Errorf("created %v, found %v", created, found)
			}
			log.take()
			if n, err := full.Count(ctx); err != nil || n != 3 {
				t.Errorf("Count: %d, %v", n, err)
			}
			if ok, err := full.Exists(ctx); err != nil || !ok {
				t.Errorf("Exists: %v, %v", ok, err)
			}
			queries("Count and Exists", 2)
			if none, err := full.Where("1 = 0").Find(ctx); err != nil || none == nil || len(none) != 0 {
				t.Errorf("Find without rows: %v, %v", none, err)
			}
			queries("Find without rows", 1)

			// A view derived from another has relations of its own, and options that reach
			// the related rows only.
			deep := full.Preload("Users.Teams")
			g, err = deep.Get(ctx, ids[0])
			must(err)
			queries("a nested relation", 5)
			if len(g.Users[0].Teams) != 1 {
				t.Errorf("nested: %+v", g.Users)
			}
			g, err = full.Get(ctx, ids[0])
			finished("the view it was derived from", g, err)
			g, err = repo.IncludeDeleted().Preload("Claims").Get(ctx, ids[0])
			if err != nil || len(g.Claims) != 1 {
				t.Errorf("IncludeDeleted on the view: %d claims, %v", len(g.Claims), err)
			}
			g, err = repo.Preload("Claims", orm.LoadIncludeDeleted()).Get(ctx, ids[0])
			if err != nil || len(g.Claims) != 2 {
				t.Errorf("LoadIncludeDeleted: %d claims, %v", len(g.Claims), err)
			}

			// A row in hand, in a transaction, and a locked view.
			must(liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				g, err := query.Select[plGroup](tx).Filter(id.Eq(ids[0].(int64))).ForUpdate().First(ctx)
				if err != nil {
					return err
				}
				if err := orm.NewPreloader[plGroup](tx).With("Users.Teams").LoadOne(ctx, &g); err != nil || len(g.Users) != 2 || len(g.Users[1].Teams) != 1 || g.AtFind != "" {
					t.Errorf("LoadOne: %+v, %v", g, err)
				}
				lock := func(q *query.SelectBuilder[plGroup]) *query.SelectBuilder[plGroup] { return q.ForUpdate() }
				g, err = orm.NewRepo[plGroup](tx).Scopes(lock).Preload("Owner").Get(ctx, ids[0])
				if err != nil || g.Owner == nil {
					t.Errorf("a locked view: %+v, %v", g, err)
				}
				return nil
			}))
			if err := orm.NewPreloader[plGroup](b.db).With("Users").LoadOne(ctx, nil); err == nil {
				t.Error("LoadOne took nil")
			}

			// A path that names nothing is an error before any statement, rows or not.
			log.take()
			for _, path := range []string{"Members", "Users.Nope", ""} {
				bad := repo.Where("1 = 0").Preload(path)
				_, find := bad.Find(ctx)
				_, first := bad.First(ctx)
				_, get := bad.Get(ctx, ids[0])
				_, keys := bad.GetMany(ctx)
				_, create := bad.FirstOrCreate(ctx, &plGroup{Name: "no"}, one)
				batch := bad.FindInBatches(ctx, 1, func([]plGroup) error { return nil })
				for i, err := range []error{find, first, get, keys, create, batch} {
					if err == nil || errors.Is(err, liteorm.ErrNoRows) || !strings.Contains(err.Error(), "relation") {
						t.Errorf("Preload(%q), read %d: %v", path, i, err)
					}
				}
			}
			queries("a path that names nothing", 0)

			// A select list without the column a relation joins on.
			project := func(cols ...string) *orm.Repo[plGroup] {
				return repo.Scopes(func(q *query.SelectBuilder[plGroup]) *query.SelectBuilder[plGroup] { return q.Project(cols...) })
			}
			if _, err := project("name").Preload("Users").Find(ctx); err == nil || !strings.Contains(err.Error(), `needs the column "id"`) {
				t.Errorf("a projection without the key: %v", err)
			}
			if _, err := project("id", "name").Preload("Users").Preload("Owner").Get(ctx, ids[0]); err == nil || !strings.Contains(err.Error(), `"owner_id"`) {
				t.Errorf("a projection without the foreign key: %v", err)
			}
			if g, err := project("id", "name").Preload("Users").Get(ctx, ids[0]); err != nil || len(g.Users) != 2 {
				t.Errorf("a projection with the key: %+v, %v", g, err)
			}
			if _, err := project("name").Find(ctx); err != nil {
				t.Errorf("a projection without Preload: %v", err)
			}

			// A related row that fails fails the read, and isn't a row that wasn't found.
			ghost := plGroup{Name: "haunted", OwnerID: users[2].ID}
			must(orm.NewRepo[plGroup](b.db).Create(ctx, &ghost))
			haunted := query.Col[string]("name").Eq("haunted")
			v := plGroup{Name: "mine"}
			if created, err := full.FirstOrCreate(ctx, &v, haunted); !errors.Is(err, liteorm.ErrNoRows) || created || v.Name != "mine" {
				t.Errorf("FirstOrCreate with a relation that fails: created %v, %+v, %v", created, v, err)
			}
			if found, err := full.FirstOrInit(ctx, &v, haunted); !errors.Is(err, liteorm.ErrNoRows) || found || v.Name != "mine" {
				t.Errorf("FirstOrInit with a relation that fails: found %v, %+v, %v", found, v, err)
			}
			if rows, err := full.Find(ctx); err == nil || rows != nil {
				t.Errorf("Find with a relation that fails: %d rows, %v", len(rows), err)
			}
			if n, err := repo.Count(ctx); err != nil || n != 4 {
				t.Errorf("%d groups at the end, %v", n, err)
			}
			must(repo.Create(ctx, &plGroup{Name: "refused", OwnerID: users[0].ID}))
			if _, err := full.Filter(query.Col[string]("name").Eq("refused")).First(ctx); !errors.Is(err, errRefused) {
				t.Errorf("the row's own hook: %v", err)
			}
		})
	}
}
