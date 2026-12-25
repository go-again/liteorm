package conformance_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// fkaOwner declares constraints on the tables of its has-many, has-one and many-to-many
// relations, whose models know nothing of them; fkaPost declares its own.
type (
	fkaOwner struct {
		ID    int64
		Name  string
		Notes []fkaNote `gorm:"foreignKey:OwnerID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE;"`
		Card  *fkaCard  `orm:"fk:owner_id,onDelete:cascade"`
		Teams []fkaTeam `gorm:"many2many:fka_owner_teams;constraint:OnDelete:CASCADE"`
		Posts []fkaPost `orm:"fk:owner_id"`
	}
	fkaTeam struct {
		ID   int64
		Name string
	}
	fkaNote struct {
		ID      int64
		OwnerID int64
		Text    string
	}
	fkaCard struct {
		ID      int64
		OwnerID int64
		Number  string
	}
	fkaPost struct {
		ID      int64
		OwnerID *int64
		TeamID  *int64
		Title   string
		Owner   *fkaOwner `gorm:"constraint:OnDelete:SET NULL"`
		Team    *fkaTeam  `orm:"fk:team_id,constraint:fk"`
	}
)

func (fkaOwner) TableName() string { return "fka_owners" }
func (fkaTeam) TableName() string  { return "fka_teams" }
func (fkaNote) TableName() string  { return "fka_notes" }
func (fkaCard) TableName() string  { return "fka_cards" }
func (fkaPost) TableName() string  { return "fka_posts" }

var (
	fkaModels = []any{fkaOwner{}, fkaTeam{}, fkaNote{}, fkaCard{}, fkaPost{}}
	fkaTables = []string{"fka_owner_teams", "fka_posts", "fka_cards", "fka_notes", "fka_teams", "fka_owners"}
)

// TestForeignKeyActionsWork: the actions of a constraint declared on either side of a
// relation, and on a join table, happen when the row they refer to is deleted.
func TestForeignKeyActionsWork(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, fkaTables...)
			t.Cleanup(func() { dropTables(t, db, fkaTables...) })
			for run := range 2 {
				if err := orm.AutoMigrateAll(ctx, db, fkaModels); err != nil {
					t.Fatalf("run %d: %v", run+1, err)
				}
			}
			owners := orm.NewRepo[fkaOwner](db)
			team := &fkaTeam{Name: "x"}
			if err := orm.NewRepo[fkaTeam](db).Create(ctx, team); err != nil {
				t.Fatal(err)
			}
			var ids []int64
			for _, name := range []string{"a", "b"} {
				o := &fkaOwner{Name: name, Notes: []fkaNote{{Text: "1"}, {Text: "2"}}, Card: &fkaCard{Number: "7"}, Teams: []fkaTeam{*team}, Posts: []fkaPost{{Title: "p", TeamID: &team.ID}}}
				if err := owners.CreateWithRelations(ctx, o); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, o.ID)
			}
			if err := orm.NewRepo[fkaNote](db).Create(ctx, &fkaNote{OwnerID: 999}); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("a note of no owner: %v, want ErrForeignKey", err)
			}
			if err := orm.NewRepo[fkaTeam](db).Delete(ctx, team); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("deleting a team with posts: %v, want ErrForeignKey, as its constraint names no action", err)
			}
			if err := owners.Delete(ctx, &fkaOwner{ID: ids[0]}); err != nil {
				t.Fatal(err)
			}
			count := func(table, where string) int64 {
				t.Helper()
				n, err := query.Raw[int64](ctx, db, "SELECT COUNT(*) FROM "+table+" "+where)
				if err != nil || len(n) != 1 {
					t.Fatal(n, err)
				}
				return n[0]
			}
			for _, c := range []struct {
				table, where string
				want         int64
			}{
				{"fka_notes", "", 2}, {"fka_cards", "", 1}, {"fka_owner_teams", "", 1},
				{"fka_posts", "", 2}, {"fka_posts", "WHERE owner_id IS NULL", 1},
			} {
				if n := count(c.table, c.where); n != c.want {
					t.Errorf("%s %s has %d rows after the owner was deleted, want %d", c.table, c.where, n, c.want)
				}
			}
			// The second owner still has all of its rows.
			o, err := owners.Preload("Notes").Preload("Card").Preload("Teams").Preload("Posts").Get(ctx, ids[1])
			if err != nil || len(o.Notes) != 2 || o.Card == nil || len(o.Teams) != 1 || len(o.Posts) != 1 {
				t.Errorf("the other owner is %+v, %v", o, err)
			}
		})
	}
}

// fkbUser and fkbOrder refer to each other. Only fkbUser says what the constraint does.
type (
	fkbUser struct {
		ID     int64
		Orders []fkbOrder `gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE"`
	}
	fkbOrder struct {
		ID     int64
		UserID int64
		User   *fkbUser
	}
	// fkbNode refers to itself, through a relation that only has the children.
	fkbNode struct {
		ID       int64
		ParentID *int64
		Children []fkbNode `orm:"fk:parent_id,constraint:fk"`
	}
)

func (fkbUser) TableName() string  { return "fkb_users" }
func (fkbOrder) TableName() string { return "fkb_orders" }
func (fkbNode) TableName() string  { return "fkb_nodes" }

// TestForeignKeyOfHasManyModelByModel: a constraint on a has-many reaches the other table
// also when each model is migrated on its own, if that model knows the relation, and when
// the relation stays within one table.
func TestForeignKeyOfHasManyModelByModel(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, "fkb_orders", "fkb_users", "fkb_nodes")
			t.Cleanup(func() { dropTables(t, db, "fkb_orders", "fkb_users", "fkb_nodes") })
			for range 2 {
				if err := errors.Join(orm.AutoMigrate[fkbUser](ctx, db), orm.AutoMigrate[fkbOrder](ctx, db), orm.AutoMigrate[fkbNode](ctx, db)); err != nil {
					t.Fatal(err)
				}
			}
			users, orders, nodes := orm.NewRepo[fkbUser](db), orm.NewRepo[fkbOrder](db), orm.NewRepo[fkbNode](db)
			u := &fkbUser{Orders: []fkbOrder{{}}}
			if err := users.CreateWithRelations(ctx, u); err != nil {
				t.Fatal(err)
			}
			if err := users.Delete(ctx, u); err != nil {
				t.Fatal(err)
			}
			if left, err := orders.Find(ctx); err != nil || len(left) != 0 {
				t.Errorf("%d orders left, %v; want none", len(left), err)
			}
			none := int64(999)
			if err := nodes.Create(ctx, &fkbNode{ParentID: &none}); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("a node with no such parent: %v, want ErrForeignKey", err)
			}
		})
	}
}

// fkcUser declares a constraint on the table of a model that doesn't know it.
type (
	fkcUser struct {
		ID    int64
		Notes []fkcNote `gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE"`
	}
	fkcNote struct {
		ID     int64
		UserID int64
	}
	// fkcTag has a join table with constraints, and nothing leads back from fkcUser.
	fkcTag struct {
		ID    int64
		Users []fkcUser `gorm:"many2many:fkc_tag_users;constraint:OnDelete:CASCADE"`
	}
)

func (fkcUser) TableName() string { return "fkc_users" }
func (fkcNote) TableName() string { return "fkc_notes" }
func (fkcTag) TableName() string  { return "fkc_tags" }

// TestForeignKeyOutOfReach: a constraint that a migration of one model can't create is an
// error that leaves the database as it was, and works when both models are migrated together,
// in either order for a join table.
func TestForeignKeyOutOfReach(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			tables := []string{"fkc_tag_users", "fkc_notes", "fkc_tags", "fkc_users"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if err := orm.AutoMigrate[fkcUser](ctx, db); err == nil || !strings.Contains(err.Error(), "AutoMigrateAll") || !strings.Contains(err.Error(), "fkcUser.Notes") {
				t.Errorf("a has-many whose model is not migrated with it: %v, want an error that names it", err)
			}
			if err := orm.AutoMigrate[fkcTag](ctx, db); err == nil || !strings.Contains(err.Error(), "fkc_users") {
				t.Errorf("a join table to a missing table: %v, want an error that names it", err)
			}
			assertTables(t, db, map[string]bool{"fkc_users": false, "fkc_tags": false, "fkc_tag_users": false})
			if err := orm.AutoMigrateAll(ctx, db, []any{fkcTag{}, fkcUser{}, fkcNote{}}); err != nil {
				t.Fatal(err)
			}
			tag := &fkcTag{Users: []fkcUser{{Notes: []fkcNote{{}}}}}
			if err := orm.NewRepo[fkcTag](db).CreateWithRelations(ctx, tag); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[fkcTag](db).Delete(ctx, tag); err != nil {
				t.Errorf("deleting a tag with users: %v, want its links gone too", err)
			}
			// Now that the tables are there, each model can be migrated alone.
			if err := errors.Join(orm.AutoMigrate[fkcUser](ctx, db), orm.AutoMigrate[fkcTag](ctx, db)); err != nil {
				t.Error(err)
			}
		})
	}
}

// The models of fkd_items as they were and as they are now.
type (
	fkdUser struct{ ID int64 }
	fkdOld  struct {
		ID      int64
		UserID  *int64
		OtherID *int64
		User    *fkdUser `orm:"fk:user_id,constraint:fk"`
	}
	fkdItem struct {
		ID      int64
		UserID  *int64
		OtherID *int64
		User    *fkdUser `orm:"fk:user_id,onDelete:cascade"`
		Other   *fkdUser `orm:"fk:other_id,onDelete:set null"`
	}
	fkdSame struct {
		ID      int64
		UserID  *int64
		OtherID *int64
		User    *fkdUser `orm:"fk:user_id,onDelete:no action"`
	}
)

func (fkdUser) TableName() string { return "fkd_users" }
func (fkdOld) TableName() string  { return "fkd_items" }
func (fkdItem) TableName() string { return "fkd_items" }
func (fkdSame) TableName() string { return "fkd_items" }

// TestForeignKeyOfExistingTable: AutoMigrate leaves the constraints of a table that exists
// alone, and says which differ from the model; so does a generated migration.
func TestForeignKeyOfExistingTable(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "fkd.db"), liteorm.WithLogger(logger)) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, "fkd_items", "fkd_users")
			t.Cleanup(func() { dropTables(t, db, "fkd_items", "fkd_users") })
			if err := orm.AutoMigrateAll(ctx, db, []any{fkdUser{}, fkdOld{}}); err != nil {
				t.Fatal(err)
			}
			logs.Reset()
			if err := orm.AutoMigrate[fkdSame](ctx, db); err != nil || logs.Len() > 0 {
				t.Errorf("a constraint that says NO ACTION itself: %v\n%s", err, logs.String())
			}
			if up, _, err := orm.GenerateMigration[fkdSame](ctx, db); err != nil || up != "" {
				t.Errorf("migration for the same constraint: %v\n%s", err, up)
			}
			if err := orm.AutoMigrate[fkdItem](ctx, db); err != nil {
				t.Fatal(err)
			}
			if out := logs.String(); strings.Count(out, "level=WARN") != 2 || !strings.Contains(out, "column=user_id") || !strings.Contains(out, "column=other_id") || !strings.Contains(out, "live=none") {
				t.Errorf("logged %s\nwant a warning for each of the two constraints", out)
			}
			ch, err := orm.Diff[fkdItem](ctx, db)
			if err != nil || !ch.Empty() {
				t.Errorf("Diff: %+v, %v; want no change of columns or indexes", ch, err)
			}
			up, down, err := orm.GenerateMigration[fkdItem](ctx, db)
			if err != nil || strings.Count(up, "\n") != 1 || down != "" {
				t.Fatalf("migration: %v\n%s\n%s", err, up, down)
			}
			for line := range strings.SplitSeq(up, "\n") {
				if !strings.HasPrefix(line, "-- foreign key fkd_items.") {
					t.Errorf("line %q is no note about a foreign key", line)
				}
			}
			if !strings.Contains(up, "ON DELETE CASCADE") || !strings.Contains(up, "ON DELETE SET NULL") || !strings.Contains(up, "no such constraint") {
				t.Errorf("migration notes\n%s", up)
			}
			// The live constraint still refuses the delete.
			u := &fkdUser{}
			if err := orm.NewRepo[fkdUser](db).Create(ctx, u); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[fkdItem](db).Create(ctx, &fkdItem{UserID: &u.ID}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[fkdUser](db).Delete(ctx, u); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("deleting the user: %v, want ErrForeignKey", err)
			}
		})
	}
}

// fkeItem has two ways from fkeUser that cascade.
type (
	fkeUser struct{ ID int64 }
	fkeItem struct {
		ID    int64
		AID   int64    `orm:"a_id"`
		BID   int64    `orm:"b_id"`
		First *fkeUser `orm:"fk:a_id,onDelete:cascade"`
		Next  *fkeUser `orm:"fk:b_id,onDelete:cascade"`
	}
)

func (fkeUser) TableName() string { return "fke_users" }
func (fkeItem) TableName() string { return "fke_items" }

// TestForeignKeyCascadePaths: SQL Server refuses a second cascading way from one table to
// another, and the error names the relations and carries the server's reason.
func TestForeignKeyCascadePaths(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			dropTables(t, db, "fke_items", "fke_users")
			t.Cleanup(func() { dropTables(t, db, "fke_items", "fke_users") })
			err := orm.AutoMigrateAll(ctx, db, []any{fkeUser{}, fkeItem{}})
			if b.id != conformance.BackendMSSQL {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error for two cascading ways")
			}
			for _, want := range []string{"fkeItem.First", "fkeItem.Next", "ON DELETE CASCADE", "multiple cascade paths"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error lacks %q: %v", want, err)
				}
			}
			assertTables(t, db, map[string]bool{"fke_items": false})
		})
	}
}

// A constraint whose referenced table is missing says so.
func TestForeignKeyBeforeItsTable(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // creates it
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "fkb_orders", "fkb_users")
			err := orm.AutoMigrateAll(context.Background(), b.db, []any{fkbOrder{}, fkbUser{}})
			if err == nil || !strings.Contains(err.Error(), "no table fkb_users yet") {
				t.Errorf("%v, want an error that names the missing table", err)
			}
		})
	}
}

// fkfDoc has a key whose text a codec writes, and fkfUser one that other tools make unsigned.
type (
	fkfDoc struct {
		Key   []string  `orm:"doc_key,pk,codec:json"`
		Parts []fkfPart `orm:"fk:doc_key,onDelete:cascade"`
	}
	fkfPart struct {
		ID     int64
		DocKey []string `orm:"doc_key,codec:json"`
	}
	fkfUser struct {
		ID    uint64    `orm:"id,pk,noauto"`
		Notes []fkfNote `orm:"fk:user_id,onDelete:cascade"`
	}
	fkfNote struct {
		ID     int64
		UserID uint64
	}
)

func (fkfDoc) TableName() string  { return "fkf_docs" }
func (fkfPart) TableName() string { return "fkf_parts" }
func (fkfUser) TableName() string { return "fkf_users" }
func (fkfNote) TableName() string { return "fkf_notes" }

// TestForeignKeyTypeOfHasMany: the column on the other table gets a type that the server
// accepts for a constraint to the key, though its own model knows of no key.
func TestForeignKeyTypeOfHasMany(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx, db := t.Context(), b.db
			tables := []string{"fkf_parts", "fkf_docs", "fkf_notes", "fkf_users"}
			dropTables(t, db, tables...)
			t.Cleanup(func() { dropTables(t, db, tables...) })
			if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
				execAll(t, db, "CREATE TABLE fkf_users (id BIGINT UNSIGNED PRIMARY KEY)")
			}
			if err := orm.AutoMigrateAll(ctx, db, []any{fkfDoc{}, fkfPart{}, fkfUser{}, fkfNote{}}); err != nil {
				t.Fatal(err)
			}
			doc := &fkfDoc{Key: []string{"a", "b"}, Parts: []fkfPart{{}, {}}}
			docs := orm.NewRepo[fkfDoc](db)
			if err := docs.CreateWithRelations(ctx, doc); err != nil {
				t.Fatal(err)
			}
			if err := docs.Delete(ctx, doc); err != nil {
				t.Fatal(err)
			}
			if left, err := orm.NewRepo[fkfPart](db).Find(ctx); err != nil || len(left) != 0 {
				t.Errorf("%d parts left, %v; want none", len(left), err)
			}
		})
	}
}
