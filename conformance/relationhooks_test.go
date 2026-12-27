package conformance_test

import (
	"context"
	"fmt"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

// rhRow has After hooks that change the key in the struct.
type rhRow struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (r *rhRow) AfterCreate(context.Context, *orm.Event[rhRow]) error { r.ID += 1000; return nil }
func (r *rhRow) AfterSave(context.Context, *orm.Event[rhRow]) error   { r.ID += 1000; return nil }

type rhAlbum struct {
	rhRow
	Photos []*rhPhoto `orm:"fk:album_id"`
	Tags   []*rhTag   `orm:"m2m:rh_album_tags,joinfk:album_id,joinref:tag_id"`
}

type rhPhoto struct {
	rhRow
	AlbumID int64    `orm:"album_id"`
	Crops   []rhCrop `orm:"fk:photo_id"`
	Tags    []*rhTag `orm:"m2m:rh_photo_tags,joinfk:photo_id,joinref:tag_id"`
}

type rhCrop struct {
	rhRow
	PhotoID int64 `orm:"photo_id"`
}

type rhTag struct{ rhRow }

func (rhAlbum) TableName() string { return "rh_albums" }
func (rhPhoto) TableName() string { return "rh_photos" }
func (rhCrop) TableName() string  { return "rh_crops" }
func (rhTag) TableName() string   { return "rh_tags" }

// TestCreateWithRelationsKeyHook: the children and the links of a row get the key it is
// stored with, whatever its After hooks do with the one in the struct.
func TestCreateWithRelationsKeyHook(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"rh_album_tags", "rh_photo_tags", "rh_crops", "rh_photos", "rh_albums", "rh_tags"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{&rhAlbum{}, &rhPhoto{}, &rhCrop{}, &rhTag{}}); err != nil {
				t.Fatal(err)
			}
			old := &rhTag{rhRow{Name: "old"}}
			if err := orm.NewRepo[rhTag](b.db).Create(ctx, old); err != nil {
				t.Fatal(err)
			}
			old.ID -= 2000 // what its hooks added
			both := &rhTag{rhRow{Name: "both"}}
			for range 2 {
				both.ID = 0
				if err := orm.NewRepo[rhAlbum](b.db).CreateWithRelations(ctx, &rhAlbum{
					rhRow: rhRow{Name: "album"},
					Tags:  []*rhTag{both, old, {rhRow{Name: "one"}}},
					Photos: []*rhPhoto{
						{rhRow: rhRow{Name: "p1"}, Crops: []rhCrop{{rhRow: rhRow{Name: "c1"}}, {rhRow: rhRow{Name: "c2"}}}},
						{rhRow: rhRow{Name: "p2"}, Tags: []*rhTag{both, {rhRow{Name: "two"}}}},
					},
				}); err != nil {
					t.Fatal(err)
				}
			}
			byID := orm.LoadOrderBy(query.Asc(query.Col[int64]("id")))
			albums, err := orm.NewRepo[rhAlbum](b.db).Preload("Tags", byID).Preload("Photos", byID).
				Preload("Photos.Crops", byID).Preload("Photos.Tags", byID).Find(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(albums) != 2 {
				t.Fatalf("%d albums, want 2", len(albums))
			}
			for _, a := range albums {
				got := a.Name
				for _, tag := range a.Tags {
					got += " #" + tag.Name
				}
				for _, p := range a.Photos {
					got += fmt.Sprintf(" %s(", p.Name)
					for _, c := range p.Crops {
						got += " " + c.Name
					}
					for _, tag := range p.Tags {
						got += " #" + tag.Name
					}
					got += " )"
				}
				if want := "album #old #both #one p1( c1 c2 ) p2( #both #two )"; got != want {
					t.Errorf("stored\n%s, want\n%s", got, want)
				}
			}
		})
	}
}
