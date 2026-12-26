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

type idAuthor struct {
	ID   int64
	Name string
}

type idTaggedAuthor struct {
	ID int64 `orm:"id,pk"`
}

type idGormTaggedAuthor struct {
	ID int64 `gorm:"primaryKey"`
}

type idNested struct {
	ID    int64
	Inner idAuthor `orm:"embedded,embeddedprefix:inner_"`
}

type idBesideEmbeds struct {
	Author    idAuthor `orm:"embedded,embeddedprefix:author_"`
	*idNested `gorm:"embeddedPrefix:nested_"`
	ID        int64
}

type idBase struct{ ID int64 }

type idInBase struct {
	Author *idAuthor `orm:"embedded,embeddedprefix:author_"`
	idBase
}

type idBesideCode struct {
	Code   string   `orm:"code,pk"`
	Author idAuthor `orm:"embedded,embeddedprefix:author_"`
}

type idBesideNestedCode struct {
	Author idAuthor    `gorm:"embedded;embeddedPrefix:author_"`
	Code   gormKeyBase `gorm:"embedded;embeddedPrefix:c_"`
}

type idOfEmbedOnly struct {
	Author idAuthor `orm:"embedded,embeddedprefix:author_"`
	Note   string
}

type idOfTwoEmbeds struct {
	Author idAuthor `orm:"embedded,embeddedprefix:author_"`
	Editor idAuthor `orm:"embedded,embeddedprefix:editor_"`
}

type idBesideTagged struct {
	ID     int64
	Author idTaggedAuthor `orm:"embedded,embeddedprefix:author_"`
}

type idBesideGormTagged struct {
	ID     int64              `gorm:"primaryKey"`
	Author idGormTaggedAuthor `gorm:"embedded;embeddedPrefix:author_"`
}

// TestIDKeyBesideGormPrimaryKey: a field that is a key only because its column
// is named id is no key when another field is one through a gorm primaryKey,
// as gorm reads the model; beside a key an orm or db tag declares, it stays
// part of a composite key. The id of a struct embedded with a prefix is one only when the
// model has no other key. Both front-ends agree.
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
		{reflect.TypeFor[idBesideEmbeds](), scan.PrimaryKeys[idBesideEmbeds], []string{"id"}, "id"},
		{reflect.TypeFor[idInBase](), scan.PrimaryKeys[idInBase], []string{"id"}, "id"},
		{reflect.TypeFor[idBesideCode](), scan.PrimaryKeys[idBesideCode], []string{"code"}, ""},
		{reflect.TypeFor[idBesideNestedCode](), scan.PrimaryKeys[idBesideNestedCode], []string{"c_code"}, ""},
		{reflect.TypeFor[idOfEmbedOnly](), scan.PrimaryKeys[idOfEmbedOnly], []string{"author_id"}, "author_id"},
		{reflect.TypeFor[idOfTwoEmbeds](), scan.PrimaryKeys[idOfTwoEmbeds], []string{"author_id", "editor_id"}, ""},
		{reflect.TypeFor[idBesideTagged](), scan.PrimaryKeys[idBesideTagged], []string{"id", "author_id"}, ""},
		{reflect.TypeFor[idBesideGormTagged](), scan.PrimaryKeys[idBesideGormTagged], []string{"id", "author_id"}, ""},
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
