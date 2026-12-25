package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
)

// ktOwner's key is a number, which its toys and its tag hold as text.
type ktOwner struct {
	ID   int64
	Toys []ktToy `orm:"polymorphic:Owner"`
	Tag  *ktTag  `orm:"fk:owner_ref"`
}

type ktToy struct {
	ID        int64
	OwnerID   string `orm:"owner_id,size:40"`
	OwnerType string `orm:"owner_type,size:40"`
}

type ktTag struct {
	ID       int64
	OwnerRef string   `orm:"owner_ref,size:40"`
	Owner    *ktOwner `orm:"fk:owner_ref"`
}

func (ktOwner) TableName() string { return "kt_owners" }
func (ktToy) TableName() string   { return "kt_toys" }
func (ktTag) TableName() string   { return "kt_tags" }

// TestRelationKeyTypes: a relation whose two keys are of kinds that no value is equal in, a
// number and text, is an error, not a load that leaves the rows out.
func TestRelationKeyTypes(t *testing.T) {
	ctx := context.Background()
	tables := []string{"kt_toys", "kt_tags", "kt_owners"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ktOwner{}, ktToy{}, ktTag{}}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ktOwner](b.db).Create(ctx, &ktOwner{}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ktToy](b.db).Create(ctx, &ktToy{OwnerID: "1", OwnerType: "kt_owners"}); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewRepo[ktTag](b.db).Create(ctx, &ktTag{OwnerRef: "1"}); err != nil {
				t.Fatal(err)
			}
			owners, err := orm.NewRepo[ktOwner](b.db).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			tags, err := orm.NewRepo[ktTag](b.db).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for name, err := range map[string]error{
				"polymorphic": orm.Load[ktOwner, ktToy](ctx, b.db, owners, "Toys"),
				"has-one":     orm.NewPreloader[ktOwner](b.db).With("Tag").Load(ctx, owners),
				"belongs-to":  orm.Load[ktTag, ktOwner](ctx, b.db, tags, "Owner"),
			} {
				// Postgres refuses the comparison itself.
				if err == nil || b.id != conformance.BackendPostgres && !strings.Contains(err.Error(), "give both fields the same type") {
					t.Errorf("%s: %v, want an error about the types of the keys", name, err)
				}
			}
		})
	}
}
