package conformance_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"liteorm.org/orm"
)

type lsdTag struct {
	ID        int64
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (lsdTag) TableName() string { return "lsd_tags" }

type lsdNote struct {
	ID        int64
	Title     string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
	Tags      []lsdTag     `orm:"m2m:lsd_note_tags"`
}

func (lsdNote) TableName() string { return "lsd_notes" }

// lsdLink is the join table, which has a deleted_at column of its own.
type lsdLink struct {
	NoteID    int64        `orm:"lsd_note_id,pk"`
	TagID     int64        `orm:"lsd_tag_id,pk"`
	DeletedAt sql.NullTime `orm:"deleted_at"`
}

func (lsdLink) TableName() string { return "lsd_note_tags" }

// TestLoadManyToManySoftDeleteScope: loading a many-to-many relation filters on
// the target's own soft-delete column, when the join table has a column of the
// same name too.
func TestLoadManyToManySoftDeleteScope(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"lsd_note_tags", "lsd_notes", "lsd_tags"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{lsdLink{}, lsdTag{}, lsdNote{}}); err != nil {
				t.Fatal(err)
			}
			note := lsdNote{Title: "n"}
			if err := orm.NewRepo[lsdNote](b.db).Create(ctx, &note); err != nil {
				t.Fatal(err)
			}
			tags := orm.NewRepo[lsdTag](b.db)
			var gone lsdTag
			for i, name := range []string{"live", "unlinked", "gone"} {
				tag := lsdTag{Name: name}
				if err := tags.Create(ctx, &tag); err != nil {
					t.Fatal(err)
				}
				link := lsdLink{NoteID: note.ID, TagID: tag.ID}
				if i == 1 { // the link is marked, the tag is live
					link.DeletedAt = sql.NullTime{Time: time.Now().UTC(), Valid: true}
				}
				if err := orm.NewRepo[lsdLink](b.db).Create(ctx, &link); err != nil {
					t.Fatal(err)
				}
				gone = tag
			}
			if err := tags.Delete(ctx, &gone); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				name string
				opts []orm.LoadOption
				want int
			}{
				{"live", nil, 2},
				{"with deleted", []orm.LoadOption{orm.LoadIncludeDeleted()}, 3},
			} {
				notes := []lsdNote{note}
				if err := orm.Load[lsdNote, lsdTag](ctx, b.db, notes, "Tags", c.opts...); err != nil {
					t.Errorf("%s: %v", c.name, err)
				} else if len(notes[0].Tags) != c.want {
					t.Errorf("%s: loaded %+v, want %d tags", c.name, notes[0].Tags, c.want)
				}
			}
		})
	}
}
