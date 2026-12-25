package orm

import "testing"

type polyOwner struct {
	ID   int64
	Name string
	Toys []polyToy `orm:"polymorphic:Owner"`
}

func (polyOwner) TableName() string { return "poly_owners" }

type polyToy struct {
	ID        int64
	Name      string
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type"`
}

func (polyToy) TableName() string { return "poly_toys" }

func TestPolymorphicInference(t *testing.T) {
	s, err := SchemaOf[polyOwner]()
	if err != nil {
		t.Fatal(err)
	}
	rel, ok := s.Relations["Toys"]
	if !ok {
		t.Fatal("Toys relation not inferred")
	}
	if rel.Kind != RelHasMany {
		t.Errorf("Kind = %v, want RelHasMany", rel.Kind)
	}
	if rel.TargetKey != "owner_id" {
		t.Errorf("TargetKey = %q, want owner_id", rel.TargetKey)
	}
	if rel.PolymorphicType != "owner_type" {
		t.Errorf("PolymorphicType = %q, want owner_type", rel.PolymorphicType)
	}
	if rel.PolymorphicValue != "poly_owners" { // defaults to the owner's table name
		t.Errorf("PolymorphicValue = %q, want poly_owners", rel.PolymorphicValue)
	}
}

// polyBadOwner points at a target missing the owner_type column.
type polyBadOwner struct {
	ID    int64
	Items []polyBadItem `orm:"polymorphic:Owner"`
}

func (polyBadOwner) TableName() string { return "poly_bad_owners" }

type polyBadItem struct {
	ID      int64
	OwnerID int64 `orm:"owner_id"` // no owner_type column
}

func (polyBadItem) TableName() string { return "poly_bad_items" }

func TestPolymorphicMissingColumnErrors(t *testing.T) {
	if _, err := SchemaOf[polyBadOwner](); err == nil {
		t.Fatal("expected a hard error when the target lacks the owner_type column")
	}
}

type polyNamed struct {
	ID    int64
	Code  string
	Toys  []polyNamedToy `orm:"polymorphictype:Kind,polymorphicid:kind_id"`
	Gorm  []polyNamedToy `gorm:"polymorphicType:Kind;polymorphicId:KindID;polymorphicValue:x"`
	Dolls []polyNamedToy `gorm:"polymorphicType:Kind;polymorphicId:KindID;foreignKey:Code"`
}

type polyNamedToy struct {
	ID     int64
	Kind   string
	KindID int64
}

// TestPolymorphicNamedColumns: naming both columns makes a relation polymorphic, without
// a polymorphic option.
func TestPolymorphicNamedColumns(t *testing.T) {
	s, err := SchemaOf[polyNamed]()
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]Relation{
		"Toys":  {OwnerKey: "id", PolymorphicValue: s.Table},
		"Gorm":  {OwnerKey: "id", PolymorphicValue: "x"},
		"Dolls": {OwnerKey: "code", PolymorphicValue: s.Table},
	} {
		r := s.Relations[field]
		if r == nil || r.Kind != RelHasMany || r.TargetKey != "kind_id" || r.PolymorphicType != "kind" || r.OwnerKey != want.OwnerKey || r.PolymorphicValue != want.PolymorphicValue {
			t.Errorf("%s = %+v, want a polymorphic has-many through kind and kind_id, with %+v", field, r, want)
		}
	}
}
