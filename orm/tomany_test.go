package orm

import (
	"reflect"
	"testing"
)

type tmOwner struct {
	ID          int64
	TmCompanyID int64
	Company     tmCompany
	Profile     *tmProfile
	Orders      []tmOrder
	Roles       []tmRole `orm:"m2m:tm_owner_roles"`
	Toys        []tmToy  `orm:"polymorphic:Owner"`
	Pet         *tmPet   `orm:"polymorphic:Owner"`
}

type tmCompany struct{ ID int64 }

type tmProfile struct {
	ID        int64
	TmOwnerID int64
}

type tmOrder struct {
	ID        int64
	TmOwnerID int64
}

type tmRole struct{ ID int64 }

type tmToy struct {
	ID        int64
	OwnerID   int64
	OwnerType string
}

type tmPet struct {
	ID        int64
	OwnerID   int64
	OwnerType string
}

// TestRelKindToMany: a relation is to-many exactly when its field is a slice,
// for every relation kind, polymorphic ones included.
func TestRelKindToMany(t *testing.T) {
	s, err := SchemaOf[tmOwner]()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]RelKind{
		"Company": RelBelongsTo,
		"Profile": RelHasOne,
		"Orders":  RelHasMany,
		"Roles":   RelManyToMany,
		"Toys":    RelHasMany,
		"Pet":     RelHasOne,
	}
	if len(s.Relations) != len(want) {
		t.Fatalf("relations = %v, want %d", s.Relations, len(want))
	}
	owner := reflect.TypeFor[tmOwner]()
	for name, kind := range want {
		rel := s.Relations[name]
		if rel == nil || rel.Kind != kind {
			t.Fatalf("%s: relation = %+v, want kind %d", name, rel, kind)
		}
		isSlice := owner.FieldByIndex(rel.GoIndex).Type.Kind() == reflect.Slice
		if rel.Kind.ToMany() != isSlice {
			t.Errorf("%s: ToMany() = %v, field is a slice: %v", name, rel.Kind.ToMany(), isSlice)
		}
	}
}
