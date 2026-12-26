package conformance_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"liteorm.org/orm"
)

type ascTag struct {
	ID   int64
	Name string
}

func (ascTag) TableName() string { return "asc_tags" }

type ascMark struct {
	ID        int64
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (ascMark) TableName() string { return "asc_marks" }

type ascNote struct {
	ID    int64
	Title string
	Tags  []ascTag  `orm:"m2m:asc_note_tags"`
	Marks []ascMark `orm:"m2m:asc_note_marks"`
}

func (ascNote) TableName() string { return "asc_notes" }

// TestAssociationCountAgreesWithLoad: Count is the number of rows Load gives, with links
// whose target is gone or soft-deleted, and with a link that is there twice.
func TestAssociationCountAgreesWithLoad(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"asc_note_tags", "asc_note_marks", "asc_notes", "asc_tags", "asc_marks"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			// A join table without a key, which admits a link twice.
			if _, err := b.db.ExecContext(ctx, "CREATE TABLE asc_note_tags (asc_note_id BIGINT, asc_tag_id BIGINT)"); err != nil {
				t.Fatal(err)
			}
			if err := orm.AutoMigrateAll(ctx, b.db, []any{ascTag{}, ascMark{}, ascNote{}}); err != nil {
				t.Fatal(err)
			}
			notes := make([]ascNote, 2)
			for i := range notes {
				notes[i].Title = fmt.Sprint(i)
				if err := orm.NewRepo[ascNote](b.db).Create(ctx, &notes[i]); err != nil {
					t.Fatal(err)
				}
			}
			tags, marks := make([]*ascTag, 3), make([]*ascMark, 3)
			for i := range tags {
				tags[i], marks[i] = &ascTag{Name: fmt.Sprint(i)}, &ascMark{Name: fmt.Sprint(i)}
				if err := orm.NewRepo[ascTag](b.db).Create(ctx, tags[i]); err != nil {
					t.Fatal(err)
				}
				if err := orm.NewRepo[ascMark](b.db).Create(ctx, marks[i]); err != nil {
					t.Fatal(err)
				}
				for _, n := range notes {
					if _, err := b.db.ExecContext(ctx, fmt.Sprintf("INSERT INTO asc_note_tags VALUES (%d, %d)", n.ID, tags[i].ID)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := orm.Attach(ctx, b.db, "Marks", &notes[0], marks...); err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				fmt.Sprintf("INSERT INTO asc_note_tags VALUES (%d, %d)", notes[0].ID, tags[2].ID),
				fmt.Sprintf("INSERT INTO asc_note_tags VALUES (%d, NULL)", notes[0].ID),
				fmt.Sprintf("DELETE FROM asc_tags WHERE id = %d", tags[0].ID),
				fmt.Sprintf("DELETE FROM asc_marks WHERE id = %d", marks[0].ID),
			} {
				if _, err := b.db.ExecContext(ctx, stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := orm.NewRepo[ascMark](b.db).Delete(ctx, marks[1]); err != nil {
				t.Fatal(err)
			}
			if err := orm.NewPreloader[ascNote](b.db).With("Tags").With("Marks").Load(ctx, notes); err != nil {
				t.Fatal(err)
			}
			for i, want := range []struct{ tags, marks int }{{3, 1}, {2, 0}} {
				tagRel, err := orm.Assoc[ascNote, ascTag](b.db, "Tags", &notes[i])
				if err != nil {
					t.Fatal(err)
				}
				markRel, err := orm.Assoc[ascNote, ascMark](b.db, "Marks", &notes[i])
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range []struct {
					name         string
					count        func(context.Context) (int64, error)
					loaded, want int
				}{
					{"tags", tagRel.Count, len(notes[i].Tags), want.tags},
					{"marks", markRel.Count, len(notes[i].Marks), want.marks},
				} {
					n, err := c.count(ctx)
					if err != nil || n != int64(c.want) || c.loaded != c.want {
						t.Errorf("note %d, %s: Count is %d (%v) and Load gives %d, want %d", i, c.name, n, err, c.loaded, c.want)
					}
				}
			}
		})
	}
}
