package conformance_test

import (
	"os"
	"strings"
	"testing"

	"liteorm.org/dialect/postgres"
	"liteorm.org/orm"
)

type uuidOwner struct {
	ID    string     `orm:"id,pk,type:uuid"`
	Items []uuidItem `orm:"fk:owner_id"`
	Tags  []uuidTag  `orm:"m2m:uuid_owner_tags"`
}

func (uuidOwner) TableName() string { return "uuid_owners" }

type uuidItem struct {
	ID      int64
	OwnerID string     `orm:"owner_id,type:uuid"`
	Owner   *uuidOwner `orm:"fk:owner_id"`
}

func (uuidItem) TableName() string { return "uuid_items" }

type uuidTag struct {
	ID string `orm:"id,pk,type:uuid"`
}

func (uuidTag) TableName() string { return "uuid_tags" }

// TestUUIDKeyLetterCase: a relation on a UUID column finds its rows whatever the letter
// case of the key a struct holds as a string, as the server does. The rows read back have
// it in lower case.
func TestUUIDKeyLetterCase(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("LITEORM_PG_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_PG_DSN to run the Postgres scenario")
	}
	db, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	drop := func() { dropTables(t, db, "uuid_owner_tags", "uuid_items", "uuid_owners", "uuid_tags") }
	drop()
	defer drop()
	if err := orm.AutoMigrateAll(ctx, db, []any{uuidOwner{}, uuidItem{}, uuidTag{}}); err != nil {
		t.Fatal(err)
	}
	owner := uuidOwner{ID: strings.ToUpper("b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11")}
	tag := uuidTag{ID: strings.ToUpper("c0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11")}
	if err := orm.NewRepo[uuidOwner](db).Create(ctx, &owner); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[uuidTag](db).Create(ctx, &tag); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[uuidItem](db).Create(ctx, &uuidItem{OwnerID: owner.ID}); err != nil {
		t.Fatal(err)
	}
	if err := orm.Attach(ctx, db, &owner, "Tags", &tag); err != nil {
		t.Fatal(err)
	}
	owners := []uuidOwner{owner}
	if err := orm.Load[uuidOwner, uuidItem](ctx, db, owners, "Items"); err != nil || len(owners[0].Items) != 1 {
		t.Errorf("Load of the items = %v, %v; want one", owners[0].Items, err)
	}
	if err := orm.Load[uuidOwner, uuidTag](ctx, db, owners, "Tags"); err != nil || len(owners[0].Tags) != 1 {
		t.Errorf("Load of the tags = %v, %v; want one", owners[0].Tags, err)
	}
	items := []uuidItem{{OwnerID: owner.ID}}
	if err := orm.Load[uuidItem, uuidOwner](ctx, db, items, "Owner"); err != nil || items[0].Owner == nil {
		t.Errorf("Load of the owner = %v, %v; want the row", items[0].Owner, err)
	}
}
