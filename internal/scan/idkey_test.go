package scan_test

import (
	"reflect"
	"slices"
	"testing"

	"liteorm.org/internal/scan"
	"liteorm.org/orm"
)

type gormKeyedByCode struct {
	ID   int64
	Code string `gorm:"primaryKey"`
	Name string
}

type gormKeyedTaggedID struct {
	ID   int64  `gorm:"column:id"`
	Code string `gorm:"primaryKey"`
}

type gormKeyedEmbed struct {
	gormKeyBase
	ID int64
}

type gormKeyBase struct {
	Code string `gorm:"primaryKey"`
}

type gormBothKeys struct {
	ID   int64  `gorm:"primaryKey"`
	Code string `gorm:"primaryKey"`
}

type ormKeyedByCode struct {
	ID   int64
	Code string `orm:"code,pk"`
}

type gormIDOnly struct {
	ID   int64
	Name string `gorm:"size:20"`
}

// TestIDKeyBesideGormPrimaryKey: a field that is a key only because its column
// is named id is no key when another field is one through a gorm primaryKey,
// as gorm reads the model; beside a key an orm or db tag declares, it stays
// part of a composite key. Both front-ends agree.
func TestIDKeyBesideGormPrimaryKey(t *testing.T) {
	for _, c := range []struct {
		typ      reflect.Type
		scanKeys func() []string
		pks      []string
		auto     string
	}{
		{reflect.TypeFor[gormKeyedByCode](), scan.PrimaryKeys[gormKeyedByCode], []string{"code"}, ""},
		{reflect.TypeFor[gormKeyedTaggedID](), scan.PrimaryKeys[gormKeyedTaggedID], []string{"code"}, ""},
		{reflect.TypeFor[gormKeyedEmbed](), scan.PrimaryKeys[gormKeyedEmbed], []string{"code"}, ""},
		{reflect.TypeFor[gormBothKeys](), scan.PrimaryKeys[gormBothKeys], []string{"id", "code"}, ""},
		{reflect.TypeFor[ormKeyedByCode](), scan.PrimaryKeys[ormKeyedByCode], []string{"id", "code"}, ""},
		{reflect.TypeFor[gormIDOnly](), scan.PrimaryKeys[gormIDOnly], []string{"id"}, "id"},
	} {
		s, err := orm.SchemaOfType(c.typ)
		if err != nil {
			t.Fatalf("%s: %v", c.typ.Name(), err)
		}
		var pks []string
		auto := ""
		for _, f := range s.PKs {
			pks = append(pks, f.Column)
			if f.AutoIncrement {
				auto = f.Column
			}
		}
		if !slices.Equal(pks, c.pks) || auto != c.auto {
			t.Errorf("%s: orm keys %v (auto %q), want %v (auto %q)", c.typ.Name(), pks, auto, c.pks, c.auto)
		}
		if got := c.scanKeys(); !slices.Equal(got, c.pks) {
			t.Errorf("%s: scan keys %v, want %v", c.typ.Name(), got, c.pks)
		}
	}
	if cols := scan.CreateColumns[gormKeyedByCode](); !slices.Equal(cols, []string{"id", "code", "name"}) {
		t.Errorf("create columns %v, want id, code and name (id is no key, so it is written)", cols)
	}
}
