package conformance_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// eachBackend runs f on every backend, on fresh tables of models.
func eachBackend(t *testing.T, models []any, tables []string, f func(t *testing.T, b liveDB)) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			drop := func() {
				for _, name := range tables {
					_, _ = b.db.ExecContext(context.Background(), "DROP TABLE IF EXISTS "+string(b.db.Dialect().QuoteIdent(nil, name)))
				}
			}
			drop()
			t.Cleanup(drop)
			if err := orm.AutoMigrateAll(context.Background(), b.db, models); err != nil {
				t.Fatal(err)
			}
			f(t, b)
		})
	}
}

type xfMember struct {
	ID      int64
	Name    string     `orm:"name,size:40"`
	Friends []xfMember `orm:"m2m:xf_friends,joinfk:member_id,joinref:friend_id"`
}

// TestConcurrentLinks: links added at once, some of them twice, are all there once.
func TestConcurrentLinks(t *testing.T) {
	eachBackend(t, []any{xfMember{}}, []string{"xf_friends", "xf_member"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		ms := []xfMember{{Name: "a"}, {Name: "b"}, {Name: "c"}}
		for i := range ms {
			if err := orm.NewRepo[xfMember](b.db).Create(ctx, &ms[i]); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		errs := make([]error, 12)
		for i := range errs {
			wg.Go(func() {
				friends, err := orm.Assoc[xfMember, xfMember](b.db, "Friends", &ms[0])
				if err == nil {
					err = friends.Append(ctx, &xfMember{ID: ms[1+i%2].ID})
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		if got, err := orm.NewRepo[xfMember](b.db).Preload("Friends").Get(ctx, ms[0].ID); err != nil || len(got.Friends) != 2 {
			t.Errorf("friends %+v, %v; want b and c", got.Friends, err)
		}
	})
}

type xfOdd struct {
	ID    int64
	Order string `gorm:"column:order;size:20;index"`
	Slot  string `gorm:"column:the group;size:20;uniqueIndex"`
	Dash  string `gorm:"column:a-b;size:20"`
}

func (xfOdd) TableName() string { return "xf odd-table" }

// TestNamesThatNeedQuotes: a table and columns with a space, a dash or a reserved word work in
// the DDL, an index, every write, an upsert, a condition, an order and Diff.
func TestNamesThatNeedQuotes(t *testing.T) {
	eachBackend(t, []any{xfOdd{}}, []string{"xf odd-table"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		rows := orm.NewRepo[xfOdd](b.db)
		v := xfOdd{Order: "1", Slot: "s", Dash: "d"}
		if err := errors.Join(rows.Create(ctx, &v), rows.Updates(ctx, &v, "a-b"), rows.Update(ctx, &v)); err != nil {
			t.Fatal(err)
		}
		if err := rows.Upsert(ctx, &xfOdd{Order: "2", Slot: "s", Dash: "e"}, query.OnConflict("the group")); err != nil {
			t.Fatal(err)
		}
		got, err := rows.Filter(query.Col[string]("a-b").Eq("e")).OrderBy(query.Desc(query.Col[string]("order"))).First(ctx)
		if err != nil || got != (xfOdd{ID: v.ID, Order: "2", Slot: "s", Dash: "e"}) {
			t.Errorf("got %+v, %v", got, err)
		}
		c, err := orm.Diff[xfOdd](ctx, b.db)
		if n := len(c.Added) + len(c.Removed) + len(c.Changed) + len(c.AddedIndexes) + len(c.ChangedIndexes) + len(c.RemovedIndexes); n != 0 || err != nil {
			t.Errorf("Diff after AutoMigrate: %+v, %v", c, err)
		}
		if err := rows.Delete(ctx, &v); err != nil {
			t.Error(err)
		}
	})
}

type xfAccount struct {
	ID       int64
	MemberID int64
	Number   string `orm:"number,size:20"`
}

// TestUpdateFromAnotherTable: a correlated subquery takes the new value from another table,
// and EXISTS picks the rows, in one form for every backend.
func TestUpdateFromAnotherTable(t *testing.T) {
	eachBackend(t, []any{xfMember{}, xfAccount{}}, []string{"xf_account", "xf_friends", "xf_member"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		members := orm.NewRepo[xfMember](b.db)
		for _, name := range []string{"a", "b", "c"} {
			m := xfMember{Name: name}
			if err := members.Create(ctx, &m); err != nil {
				t.Fatal(err)
			}
			if name == "c" {
				continue
			}
			if err := orm.NewRepo[xfAccount](b.db).Create(ctx, &xfAccount{MemberID: m.ID, Number: "no-" + name}); err != nil {
				t.Fatal(err)
			}
		}
		name := query.Col[string]("name")
		n, err := query.Update[xfMember](b.db).
			Set(name.ToExpr("(SELECT number FROM xf_account WHERE xf_account.member_id = xf_member.id)")).
			Where("EXISTS (SELECT 1 FROM xf_account WHERE xf_account.member_id = xf_member.id AND number IN ?)", []string{"no-a", "no-b"}).Exec(ctx)
		if err != nil || n != 2 {
			t.Fatalf("updated %d, %v; want 2", n, err)
		}
		got, err := query.Pluck(ctx, query.Select[xfMember](b.db).OrderBy(query.Asc(name)), name)
		if want := []string{"c", "no-a", "no-b"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("names %q, %v; want %q", got, err, want)
		}
	})
}

type xfContact struct {
	ID    string `gorm:"primaryKey;size:40"`
	Name  string `gorm:"size:40;default:null"`
	Phone string `gorm:"size:40;default:'none'"`
}

// TestUpsertStoresDefaults: a zero value with a default takes it in the update of an upsert
// too, and the struct has what the row has.
func TestUpsertStoresDefaults(t *testing.T) {
	eachBackend(t, []any{xfContact{}}, []string{"xf_contact"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		contacts := orm.NewRepo[xfContact](b.db)
		v := xfContact{ID: "00501", Name: "n", Phone: "1"}
		if err := contacts.Create(ctx, &v); err != nil {
			t.Fatal(err)
		}
		v.Name, v.Phone = "m", ""
		if err := contacts.Upsert(ctx, &v, query.OnConflict("id")); err != nil {
			t.Fatal(err)
		}
		want := xfContact{ID: "00501", Name: "m", Phone: "none"}
		if got, err := contacts.Get(ctx, "00501"); err != nil || got != want || v != want {
			t.Errorf("stored %+v, %v, in the struct %+v; want %+v", got, err, v, want)
		}
		v.Name = ""
		if err := contacts.UpsertInBatches(ctx, []*xfContact{&v}, query.OnConflict("id"), 0); err != nil {
			t.Fatal(err)
		}
		if n, err := contacts.Where("name IS NULL").Count(ctx); n != 1 || err != nil {
			t.Errorf("rows without a name: %d, %v; want 1", n, err)
		}
	})
}

// TestBatchesOfAPage: FindInBatches of a view with Limit and Offset hands out that page, also
// when the callback saves the rows.
func TestBatchesOfAPage(t *testing.T) {
	eachBackend(t, []any{xfMember{}}, []string{"xf_friends", "xf_member"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		members := orm.NewRepo[xfMember](b.db)
		var all []*xfMember
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
			all = append(all, &xfMember{Name: name})
		}
		if err := members.CreateInBatches(ctx, all, 0); err != nil {
			t.Fatal(err)
		}
		var got []string
		err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
			members := orm.NewRepo[xfMember](tx)
			return members.Offset(1).Limit(5).FindInBatches(ctx, 2, func(ms []xfMember) error {
				for i := range ms {
					got = append(got, ms[i].Name)
					ms[i].Name += "!"
					if err := members.Save(ctx, &ms[i]); err != nil {
						return err
					}
				}
				return nil
			})
		})
		if want := []string{"b", "c", "d", "e", "f"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("batches %q, %v; want %q", got, err, want)
		}
		if n, err := members.Where("name LIKE ?", "%!").Count(ctx); n != 5 || err != nil {
			t.Errorf("saved %d, %v; want 5", n, err)
		}
	})
}

type xfTopic struct {
	ID   string `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	Name string
}
type xfEntry struct {
	ID     string `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	Title  string
	Topics []xfTopic `gorm:"many2many:xf_entry_topics"`
}

// TestKeysTheDatabaseMakes: a UUID key with a default is read back by a single insert, by one
// with related rows and by a batch, where a key that is set stays.
func TestKeysTheDatabaseMakes(t *testing.T) {
	for _, b := range liveBackends(t) {
		if b.id != conformance.BackendPostgres {
			continue
		}
		ctx := context.Background()
		tables := []string{"xf_entry_topics", "xf_entry", "xf_topic"}
		dropTables(t, b.db, tables...)
		t.Cleanup(func() { dropTables(t, b.db, tables...) })
		if err := orm.AutoMigrateAll(ctx, b.db, []any{xfTopic{}, xfEntry{}}); err != nil {
			t.Fatal(err)
		}
		entries := orm.NewRepo[xfEntry](b.db)
		v := xfEntry{Title: "t", Topics: []xfTopic{{Name: "x"}, {Name: "y"}}}
		if err := entries.CreateWithRelations(ctx, &v); err != nil {
			t.Fatal(err)
		}
		if got, err := entries.Preload("Topics").Get(ctx, v.ID); err != nil || len(got.Topics) != 2 {
			t.Errorf("got %+v, %v", got, err)
		}
		const set = "11111111-1111-1111-1111-111111111111"
		batch := []*xfEntry{{Title: "u"}, {ID: set, Title: "v"}}
		if err := entries.CreateInBatches(ctx, batch, 0); err != nil || len(batch[0].ID) != len(set) || batch[1].ID != set {
			t.Errorf("batch keys %q and %q, %v", batch[0].ID, batch[1].ID, err)
		}
	}
}

type xfToy struct {
	ID        int64
	Name      string `orm:"name,size:40"`
	OwnerID   int64
	OwnerType string `orm:"owner_type,size:40"`
}
type xfPet struct {
	ID       int64
	PersonID *int64
	Name     string  `orm:"name,size:40"`
	Toys     []xfToy `orm:"polymorphic:Owner"`
}
type xfPerson struct {
	ID        int64
	Name      string `orm:"name,size:40"`
	ManagerID *int64
	Manager   *xfPerson
	Pets      []*xfPet `orm:"fk:person_id"`
}

// TestPreloadThroughMissingRows: a path goes on through the rows that have the relation and
// leaves it empty in the others, and the condition of a level holds whether it is named
// before or after the path that passes through it.
func TestPreloadThroughMissingRows(t *testing.T) {
	eachBackend(t, []any{xfPerson{}, xfPet{}, xfToy{}}, []string{"xf_toy", "xf_pet", "xf_person"}, func(t *testing.T, b liveDB) {
		ctx := context.Background()
		people := orm.NewRepo[xfPerson](b.db)
		boss := xfPerson{Name: "boss", Pets: []*xfPet{{Name: "p", Toys: []xfToy{{Name: "t"}, {Name: "u"}}}, {Name: "q"}}}
		if err := people.CreateWithRelations(ctx, &boss); err != nil {
			t.Fatal(err)
		}
		if err := people.Create(ctx, &xfPerson{Name: "a", ManagerID: &boss.ID}); err != nil {
			t.Fatal(err)
		}
		// A toy of a person whose key is that of the pet belongs to neither pet.
		if err := orm.NewRepo[xfToy](b.db).Create(ctx, &xfToy{Name: "alien", OwnerID: boss.Pets[0].ID, OwnerType: "xf_person"}); err != nil {
			t.Fatal(err)
		}
		got, err := people.Preload("Manager.Pets.Toys").OrderBy(query.Asc(query.Col[string]("name"))).Find(ctx)
		if err != nil || len(got) != 2 {
			t.Fatal(got, err)
		}
		if got[1].Manager != nil || got[0].Manager == nil || len(got[0].Manager.Pets) != 2 || len(got[0].Manager.Pets[0].Toys) != 2 || len(got[0].Manager.Pets[1].Toys) != 0 {
			t.Errorf("a: %+v, boss: %+v", got[0], got[1])
		}
		onlyQ := orm.LoadWhere("name = ?", "q")
		for order, view := range map[string]*orm.Repo[xfPerson]{
			"level first": people.Preload("Pets", onlyQ).Preload("Pets.Toys"),
			"path first":  people.Preload("Pets.Toys").Preload("Pets", onlyQ),
		} {
			if got, err := view.Get(ctx, boss.ID); err != nil || len(got.Pets) != 1 || got.Pets[0].Name != "q" {
				t.Errorf("%s: %+v, %v; want the pet q", order, got.Pets, err)
			}
		}
	})
}
