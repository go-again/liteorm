package orm

import (
	"testing"
)

// erBase is an unexported base struct whose relations are promoted into the
// models embedding it.
type erBase struct {
	ID    int64
	Notes []erNote
	Tags  []erTag `orm:"m2m:er_post_tags"`
}

type erPost struct {
	erBase
	Title string
}

func (erPost) TableName() string { return "er_posts" }

type erNote struct {
	ID       int64
	ErPostID int64 `orm:"er_post_id"`
}

func (erNote) TableName() string { return "er_notes" }

type erTag struct {
	ID int64
}

func (erTag) TableName() string { return "er_tags" }

// ErBase is an exported base struct carrying a belongs-to whose key lives on the
// embedding model.
type ErBase struct {
	ID     int64
	Author *erAuthor
}

type erBook struct {
	ErBase
	ErAuthorID int64 `orm:"er_author_id"`
}

func (erBook) TableName() string { return "er_books" }

type erAuthor struct {
	ID int64
}

func (erAuthor) TableName() string { return "er_authors" }

// A relation promoted from an embedded struct belongs to the model: its keys are
// inferred from the model's name and columns, not the embedded struct's.
func TestEmbeddedRelationKeys(t *testing.T) {
	s, err := SchemaOf[erPost]()
	if err != nil {
		t.Fatal(err)
	}
	if r := s.Relations["Notes"]; r == nil || r.Kind != RelHasMany || r.TargetKey != "er_post_id" || r.OwnerKey != "id" {
		t.Errorf("Notes = %+v, want has-many on er_notes.er_post_id", r)
	}
	if r := s.Relations["Tags"]; r == nil || r.Kind != RelManyToMany || r.OwnerFK != "er_post_id" || r.TargetFK != "er_tag_id" {
		t.Errorf("Tags = %+v, want join keys er_post_id, er_tag_id", r)
	}
	b, err := SchemaOf[erBook]()
	if err != nil {
		t.Fatal(err)
	}
	if r := b.Relations["Author"]; r == nil || r.Kind != RelBelongsTo || r.OwnerKey != "er_author_id" {
		t.Errorf("Author = %+v, want belongs-to on er_books.er_author_id", r)
	}
}
