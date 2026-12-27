package conformance_test

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type rftOwner struct {
	ID    int64
	Name  string
	Pets  *[]rftPet  `orm:"fk:owner_id"`
	Ptrs  *[]*rftPet `orm:"fk:owner_id"`
	Deep  []**rftPet `orm:"fk:owner_id"`
	Badge **rftBadge `orm:"fk:owner_id"`
	Tags  *[]rftTag  `orm:"m2m:rft_owner_tags,joinfk:owner_id,joinref:tag_id"`
}

func (rftOwner) TableName() string { return "rft_owners" }

type rftPet struct {
	ID      int64
	Name    string
	OwnerID int64
	Owner   *rftOwner
	Toys    *[]rftToy `orm:"fk:pet_id"`
}

func (rftPet) TableName() string { return "rft_pets" }

type rftToy struct {
	ID    int64
	Name  string
	PetID int64
}

func (rftToy) TableName() string { return "rft_toys" }

type rftBadge struct {
	ID      int64
	Name    string
	OwnerID int64
}

func (rftBadge) TableName() string { return "rft_badges" }

type rftTag struct {
	ID   int64
	Name string
}

func (rftTag) TableName() string { return "rft_tags" }

type rftNested struct {
	ID   int64
	Pets [][]rftPet `orm:"fk:owner_id"`
}

// TestRelationFieldTypes: a relation field may be a pointer to a slice, or have a pointer to
// a pointer in it, for a load and for CreateWithRelations, and a slice of slices is an error.
func TestRelationFieldTypes(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"rft_owner_tags", "rft_toys", "rft_pets", "rft_badges", "rft_tags", "rft_owners"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{rftOwner{}, rftPet{}, rftToy{}, rftBadge{}, rftTag{}}); err != nil {
				t.Fatal(err)
			}
			badge := &rftBadge{Name: "b"}
			full := rftOwner{
				Name: "full", Badge: &badge,
				Pets: &[]rftPet{{Name: "a", Toys: &[]rftToy{{Name: "ball"}}}, {Name: "b"}},
				Tags: &[]rftTag{{Name: "t"}},
			}
			owners := orm.NewRepo[rftOwner](b.db)
			if err := owners.Create(ctx, &full); err == nil {
				t.Error("Create took an owner with pets behind a pointer to a slice")
			}
			if err := owners.CreateWithRelations(ctx, &full); err != nil {
				t.Fatal(err)
			}
			bare := rftOwner{Name: "bare", Pets: &[]rftPet{}, Tags: &[]rftTag{}}
			if err := owners.Create(ctx, &bare); err != nil {
				t.Fatalf("an owner with empty slices behind pointers: %v", err)
			}
			byID := orm.LoadOrderBy(query.Asc(query.Col[int64]("id")))
			got, err := owners.Preload("Pets", byID).Preload("Pets.Toys").Preload("Ptrs", byID).Preload("Deep", byID).Preload("Badge").Preload("Tags").Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range got {
				pets := 0
				if o.Name == "full" {
					pets = 2
				}
				if o.Pets == nil || o.Ptrs == nil || o.Tags == nil || o.Deep == nil {
					t.Fatalf("%s: a loaded relation is nil: %+v", o.Name, o)
				}
				if len(*o.Pets) != pets || len(*o.Ptrs) != pets || len(o.Deep) != pets || len(*o.Tags) != pets/2 || (o.Badge != nil) != (pets > 0) {
					t.Errorf("%s: loaded %d, %d, %d pets, %d tags and badge %v", o.Name, len(*o.Pets), len(*o.Ptrs), len(o.Deep), len(*o.Tags), o.Badge)
				}
				if pets > 0 && ((*o.Pets)[0].Name != "a" || (*o.Ptrs)[1].Name != "b" || (**o.Deep[1]).Name != "b" || (**o.Badge).Name != "b" || len(*(*o.Pets)[0].Toys) != 1) {
					t.Errorf("%s: loaded the wrong rows", o.Name)
				}
			}
			// Two pets with one owner get an owner each, with pets of its own.
			pets, err := orm.NewRepo[rftPet](b.db).Preload("Owner.Pets", byID).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			(*pets[0].Owner.Pets)[0].Name = "changed"
			if name := (*pets[1].Owner.Pets)[0].Name; name != "a" {
				t.Errorf("the owners of two pets share their pets: %q", name)
			}
		})
	}
	if _, err := orm.SchemaOf[rftNested](); err == nil || !strings.Contains(err.Error(), "rftNested.Pets") {
		t.Errorf("a slice of slices: %v", err)
	}
}
