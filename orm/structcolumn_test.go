package orm

import (
	"strings"
	"testing"
)

type scPerson struct {
	ID   int64
	Name string
}

type scDBColumn struct {
	ID int64
	At scPerson `db:"at"`
}

type scOrmColumn struct {
	ID int64
	At *scPerson `orm:"at,notnull"`
}

type scGormColumn struct {
	ID int64
	At []scPerson `gorm:"column:at"`
}

type scNamedRelation struct {
	ID      int64
	OwnerID int64
	Owner   *scPerson `gorm:"column:owner;foreignKey:OwnerID"`
}

// TestStructFieldNamedAsColumn: a struct field whose tag names a column is no
// association: without a codec the schema error names the field and its type. A
// relation option beside the name keeps the association.
func TestStructFieldNamedAsColumn(t *testing.T) {
	_, dbErr := SchemaOf[scDBColumn]()
	_, ormErr := SchemaOf[scOrmColumn]()
	_, gormErr := SchemaOf[scGormColumn]()
	for name, err := range map[string]error{"db": dbErr, "orm": ormErr, "gorm": gormErr} {
		if err == nil || !strings.Contains(err.Error(), "field At:") || !strings.Contains(err.Error(), "scPerson") || !strings.Contains(err.Error(), "codec:json") {
			t.Errorf("%s tag: %v; want an error naming the field, its type and codec:json", name, err)
		}
	}
	s, err := SchemaOf[scNamedRelation]()
	if err != nil {
		t.Fatal(err)
	}
	if rel := s.Relations["Owner"]; rel == nil || rel.Kind != RelBelongsTo || rel.OwnerKey != "owner_id" {
		t.Errorf("Owner = %+v, want a belongs-to through owner_id", rel)
	}
}
