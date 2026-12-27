package conformance_test

import (
	"context"
	"math"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// u32Owner has a uint32 key the database counts, u32Item one the program sets.
type (
	u32Owner struct {
		ID    uint32 `orm:"id,pk,autoincrement"`
		Name  string
		Tags  []u32Tag  `orm:"m2m:u32_owner_tags"`
		Items []u32Item `orm:"fk:owner_id"`
	}
	u32Tag struct {
		ID uint32 `orm:"id,pk,noauto"`
	}
	u32Item struct {
		ID      uint32 `orm:"id,pk,noauto"`
		OwnerID uint32 `orm:"owner_id,index"`
		TagID   *uint32
		Size    uint32
		Owner   *u32Owner `orm:"fk:owner_id,constraint:fk"`
		Tag     *u32Tag   `orm:"fk:tag_id,constraint:fk"`
	}
)

func (u32Owner) TableName() string { return "u32_owners" }
func (u32Tag) TableName() string   { return "u32_tags" }
func (u32Item) TableName() string  { return "u32_items" }

var u32Tables = []string{"u32_owner_tags", "u32_items", "u32_tags", "u32_owners"}

// u32Use writes a tag with the key id, an item and links to both, and reads them back.
func u32Use(t *testing.T, db *liteorm.DB, id uint32) {
	t.Helper()
	ctx := t.Context()
	owner, tag := &u32Owner{Name: "a"}, &u32Tag{ID: id}
	if err := orm.NewRepo[u32Owner](db).Create(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[u32Tag](db).Create(ctx, tag); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[u32Item](db).Create(ctx, &u32Item{ID: id, OwnerID: owner.ID, TagID: &tag.ID, Size: id}); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach(ctx, db, owner, "Tags", tag); err != nil {
		t.Fatal(err)
	}
	item, err := orm.NewRepo[u32Item](db).Preload("Owner").Preload("Tag").Filter(query.Col[uint32]("size").Eq(id)).First(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != id || item.Size != id || item.Owner == nil || item.Owner.ID != owner.ID || item.Tag == nil || item.Tag.ID != id {
		t.Errorf("read %+v, want %d in each column and both relations", item, id)
	}
	back, err := orm.NewRepo[u32Owner](db).Preload("Tags").Preload("Items").Get(ctx, owner.ID)
	if err != nil || len(back.Tags) != 1 || back.Tags[0].ID != id || len(back.Items) != 1 {
		t.Errorf("read %+v, %v; want the tag and the item %d", back, err, id)
	}
}

// u32Types returns the types of every integer column of the tables, by "table.column".
func u32Types(t *testing.T, db *liteorm.DB) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, table := range u32Tables {
		cols, err := orm.IntrospectColumnTypes(t.Context(), db, table)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cols {
			if c.Name != "name" {
				out[table+"."+c.Name] = strings.ToLower(c.Type)
			}
		}
	}
	return out
}

// TestUint32: a uint32 keeps every value it has in a key, a foreign key, a join table and a
// plain column, and the constraints between them can be made.
func TestUint32(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, u32Tables...)
			t.Cleanup(func() { dropTables(t, b.db, u32Tables...) })
			if err := orm.AutoMigrateAll(t.Context(), b.db, []any{u32Owner{}, u32Tag{}, u32Item{}}); err != nil {
				t.Fatal(err)
			}
			u32Use(t, b.db, math.MaxUint32)
			want := "bigint"
			if b.id == conformance.BackendSQLite {
				want = "integer"
			}
			for col, typ := range u32Types(t, b.db) {
				if typ != want {
					t.Errorf("%s is a %s, want %s", col, typ, want)
				}
			}
			u32NoDiff(t, b.db)
		})
	}
}

func u32NoDiff(t *testing.T, db *liteorm.DB) {
	t.Helper()
	for what, diff := range map[string]func(context.Context, liteorm.Session) (orm.Changes, error){"owner": orm.Diff[u32Owner], "tag": orm.Diff[u32Tag], "item": orm.Diff[u32Item]} {
		if ch, err := diff(t.Context(), db); err != nil || !ch.Empty() {
			t.Errorf("Diff of %s: %+v, %v; want none", what, ch, err)
		}
	}
}

// TestUint32BesideOldKeys: a new table that refers to one with 32-bit keys declares its own
// columns alike, so the server accepts the constraint, and Diff reports the narrow columns.
// Unsigned ones hold every uint32 and are no change.
func TestUint32BesideOldKeys(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendSQLite {
			continue // has one integer type
		}
		types := []string{"int"}
		if b.id == conformance.BackendMySQL || b.id == conformance.BackendMariaDB {
			types = append(types, "int unsigned", "bigint unsigned")
		}
		for _, typ := range types {
			t.Run(string(b.id)+"/"+typ, func(t *testing.T) {
				dropTables(t, b.db, u32Tables...)
				t.Cleanup(func() { dropTables(t, b.db, u32Tables...) })
				id, live := typ+" NOT NULL AUTO_INCREMENT PRIMARY KEY", typ
				switch b.id {
				case conformance.BackendPostgres:
					id, live = "SERIAL PRIMARY KEY", "integer"
				case conformance.BackendMSSQL:
					id = "INT IDENTITY(1,1) PRIMARY KEY"
				}
				execAll(t, b.db, "CREATE TABLE u32_owners (id "+id+", name VARCHAR(20))", "CREATE TABLE u32_tags (id "+typ+" NOT NULL PRIMARY KEY)")
				if err := orm.AutoMigrateAll(ctx, b.db, []any{u32Owner{}, u32Tag{}, u32Item{}}); err != nil {
					t.Fatal(err)
				}
				types := u32Types(t, b.db)
				for _, col := range []string{"u32_items.owner_id", "u32_items.tag_id", "u32_owner_tags.u32_owner_id", "u32_owner_tags.u32_tag_id"} {
					if types[col] != live {
						t.Errorf("%s is a %q, want %s like the key", col, types[col], live)
					}
				}
				if types["u32_items.size"] != "bigint" {
					t.Errorf("size, which refers to nothing, is a %s", types["u32_items.size"])
				}
				if typ != "int" {
					u32Use(t, b.db, math.MaxUint32)
					u32NoDiff(t, b.db)
					return
				}
				u32Use(t, b.db, 7)
				ch, err := orm.Diff[u32Tag](ctx, b.db)
				if err != nil || len(ch.Changed) != 1 || ch.Changed[0].Column != "id" || !strings.EqualFold(ch.Changed[0].To, "bigint") {
					t.Errorf("Diff of the old table: %+v, %v; want id to become a BIGINT", ch, err)
				}
				// A column added later refers to the old key as well.
				execAll(t, b.db, "DROP TABLE u32_items", "CREATE TABLE u32_items (id BIGINT NOT NULL PRIMARY KEY)")
				if err := orm.AutoMigrate[u32Item](ctx, b.db); err != nil {
					t.Fatal(err)
				}
				if got := u32Types(t, b.db)["u32_items.owner_id"]; got != live {
					t.Errorf("the added owner_id is a %s, want %s like the key", got, live)
				}
			})
		}
	}
}
