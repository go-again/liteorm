package conformance_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
)

// The key of skUser has two columns. The other models refer to one of them, or to a column
// with a unique index that holds all of the rows, or some.
type (
	skUser struct {
		TenantID int64  `orm:"tenant_id,pk"`
		ID       int64  `orm:"id,pk"`
		Email    string `orm:"email,size:40,uniqueindex,notnull"`
	}
	skTenantLog struct {
		ID       int64   `orm:"id,pk"`
		TenantID *int64  `orm:"tenant_id"`
		User     *skUser `orm:"fk:tenant_id,references:tenant_id,ondelete:cascade"`
	}
	skUserLog struct {
		ID     int64   `orm:"id,pk"`
		UserID *int64  `orm:"user_id"`
		User   *skUser `orm:"fk:user_id,references:id,constraint:fk"`
	}
	skMail struct {
		ID    int64   `orm:"id,pk"`
		Email *string `orm:"email,size:40"`
		User  *skUser `orm:"fk:email,references:email,ondelete:cascade"`
	}
	skGroup struct {
		ID    int64    `orm:"id,pk"`
		Users []skUser `orm:"m2m:sk_members,references:id,joinfk:group_id,joinref:user_id,constraint:fk"`
	}
	skPage struct {
		ID        int64      `orm:"id,pk"`
		Slug      string     `orm:"slug,size:40,unique,notnull"`
		DeletedAt *time.Time `orm:"deleted_at,softdelete"`
	}
	skPageLink struct {
		ID   int64   `orm:"id,pk"`
		Slug *string `orm:"slug,size:40"`
		Page *skPage `orm:"fk:slug,references:slug,ondelete:cascade"`
	}
	// skPlainUser is skUser without the unique index, which the table still has.
	skPlainUser struct {
		TenantID int64  `orm:"tenant_id,pk"`
		ID       int64  `orm:"id,pk"`
		Email    string `orm:"email,size:40,notnull"`
	}
	skPlainMail struct {
		ID    int64        `orm:"id,pk"`
		Email *string      `orm:"email,size:40"`
		User  *skPlainUser `orm:"fk:email,references:email,ondelete:cascade"`
	}
)

func (skUser) TableName() string      { return "sk_users" }
func (skTenantLog) TableName() string { return "sk_tenant_logs" }
func (skUserLog) TableName() string   { return "sk_user_logs" }
func (skMail) TableName() string      { return "sk_mails" }
func (skGroup) TableName() string     { return "sk_groups" }
func (skPage) TableName() string      { return "sk_pages" }
func (skPageLink) TableName() string  { return "sk_page_links" }
func (skPlainUser) TableName() string { return "sk_users" }
func (skPlainMail) TableName() string { return "sk_mails" }

var skTables = []string{"sk_members", "sk_groups", "sk_mails", "sk_user_logs", "sk_tenant_logs", "sk_users", "sk_page_links", "sk_pages"}

// TestForeignKeyToSharedValue: a foreign key constraint to a column that may hold one value
// in several rows is an error before its table is created, whether the referenced table exists
// or not. SQLite would take it and then refuse every write, and MariaDB would delete the
// referring rows with the first of those they refer to.
func TestForeignKeyToSharedValue(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, skTables...)
			t.Cleanup(func() { dropTables(t, db, skTables...) })
			refused := func(what, want string, models ...any) {
				t.Helper()
				err := orm.AutoMigrateAll(ctx, db, models)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v\nwant %s", what, err, want)
				}
			}
			const part = "which may hold one value in several rows: it is only a part of the primary key; give it a unique index of its own"
			refused("a part of the key", "orm: skTenantLog.User: the foreign key sk_tenant_logs.tenant_id can't refer to sk_users.tenant_id, "+part, skUser{}, skTenantLog{})
			refused("the other part", "sk_users.id, "+part, skUserLog{})
			refused("a join table", "orm: skGroup.Users: the foreign key sk_members.user_id can't refer to sk_users.id, "+part, skGroup{})
			if b.id == conformance.BackendMariaDB { // where such an index holds every row
				if err := orm.AutoMigrateAll(ctx, db, []any{skPage{}, skPageLink{}}); err != nil {
					t.Error(err)
				}
			} else {
				const scoped = "its unique index ux_sk_pages_slug leaves out the soft-deleted rows; tag it uniqueindex::includedeleted"
				refused("an index of the live rows", scoped, skPage{}, skPageLink{})
				if b.id == conformance.BackendSQLite {
					dropTables(t, db, "sk_pages")
					refused("the same before the table exists", scoped, skPageLink{})
				}
			}
			have, err := orm.IntrospectTables(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range have {
				if name == "sk_tenant_logs" || name == "sk_user_logs" || name == "sk_members" {
					t.Errorf("the table %s was created", name)
				}
			}

			// A unique column beside the key is fine, by the model or by the table alone.
			email := "ann"
			for _, models := range [][]any{{skMail{}}, {skPlainMail{}}} {
				dropTables(t, db, "sk_mails")
				if err := orm.AutoMigrateAll(ctx, db, models); err != nil {
					t.Fatal(err)
				}
				user := &skUser{TenantID: 1, ID: 1, Email: email}
				if err := orm.NewRepo[skUser](db).Create(ctx, user); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[skMail](db).Create(ctx, &skMail{ID: 1, Email: &email}); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[skUser](db).Delete(ctx, user); err != nil {
					t.Fatal(err)
				}
				if n := countRows(t, db, "sk_mails"); n != 0 {
					t.Errorf("%d mails are left, want none", n)
				}
			}
		})
	}
}

// TestLinkToMissingSharedKey: CreateWithRelations notices a many-to-many target that no row
// has also where the join table refers to a column that two rows share for another target.
func TestLinkToMissingSharedKey(t *testing.T) {
	ctx := context.Background()
	type group struct {
		ID    int64    `orm:"id,pk"`
		Users []skUser `orm:"m2m:sk_members,references:id,joinfk:group_id,joinref:user_id"`
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			tables := append([]string{"group"}, skTables...)
			dropGroup := "DROP TABLE IF EXISTS " + string(db.Dialect().QuoteIdent(nil, tables[0]))
			execAll(t, db, dropGroup)
			dropTables(t, db, skTables...)
			t.Cleanup(func() { execAll(t, db, dropGroup); dropTables(t, db, skTables...) })
			if err := orm.AutoMigrateAll(ctx, db, []any{skUser{}, group{}}); err != nil {
				t.Fatal(err)
			}
			for _, u := range []skUser{{TenantID: 1, ID: 5, Email: "a"}, {TenantID: 2, ID: 5, Email: "b"}} {
				if err := orm.NewRepo[skUser](db).Create(ctx, &u); err != nil {
					t.Fatal(err)
				}
			}
			groups := orm.NewRepo[group](db)
			err := groups.CreateWithRelations(ctx, &group{ID: 1, Users: []skUser{{TenantID: 1, ID: 5}, {TenantID: 9, ID: 99}}})
			if !errors.Is(err, liteorm.ErrNoRows) || !strings.Contains(err.Error(), "group.Users[1]: no skUser has the key 99") {
				t.Errorf("a link to a user that isn't there: %v", err)
			}
			if n := countRows(t, db, "sk_members"); n != 0 {
				t.Errorf("%d links are stored, want none", n)
			}
			if err := groups.CreateWithRelations(ctx, &group{ID: 1, Users: []skUser{{TenantID: 1, ID: 5}}}); err != nil {
				t.Error(err)
			}
		})
	}
}

// skPlace refers to a row of its own table by a unique column beside the key.
type skPlace struct {
	ID     int64    `orm:"id,pk"`
	Code   string   `orm:"code,size:40,notnull,unique"`
	UpCode *string  `orm:"up_code,size:40"`
	Up     *skPlace `orm:"fk:up_code,references:code,constraint:fk"`
}

func (skPlace) TableName() string { return "sk_places" }

// TestForeignKeyToOwnUniqueColumn: a constraint on a unique column of the same table is there
// after the first migration, which has to make the index before it.
func TestForeignKeyToOwnUniqueColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "sk_places")
			t.Cleanup(func() { dropTables(t, db, "sk_places") })
			for run := range 2 {
				if err := orm.AutoMigrate[skPlace](ctx, db); err != nil {
					t.Fatalf("run %d: %v", run+1, err)
				}
			}
			places, top, none := orm.NewRepo[skPlace](db), "top", "none"
			if err := places.Create(ctx, &skPlace{Code: top}); err != nil {
				t.Fatal(err)
			}
			if err := places.Create(ctx, &skPlace{Code: "sub", UpCode: &top}); err != nil {
				t.Error(err)
			}
			if err := places.Create(ctx, &skPlace{Code: "lost", UpCode: &none}); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("a place under none: %v", err)
			}
		})
	}
}
