package orm

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/scan"
)

// taggedModel returns a struct type with a key and one string field T that
// carries tag.
func taggedModel(tag string) reflect.Type {
	return reflect.StructOf([]reflect.StructField{
		{Name: "ID", Type: reflect.TypeFor[int64]()},
		{Name: "T", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)},
	})
}

// TestUniqueFlagValues: unique is a flag in both tags; a value that is not a
// boolean is an error that points at uniqueIndex.
func TestUniqueFlagValues(t *testing.T) {
	for value, want := range map[string]bool{
		"unique": true, "unique:": true, "unique:true": true, "UNIQUE:True": true,
		"unique:false": false, "unique:FALSE": false,
		"unique:on": true, "unique:yes": true, "unique:1": true,
		"unique:off": false, "unique:no": false, "unique:0": false,
	} {
		for _, tag := range []string{`orm:"t,` + value + `"`, `gorm:"` + value + `"`} {
			s, err := buildSchema(taggedModel(tag))
			if err != nil || s.Fields[1].Unique != want {
				t.Errorf("%s: Unique = %v, %v; want %v", tag, err == nil && s.Fields[1].Unique, err, want)
			}
		}
	}
	for _, tag := range []string{`orm:"t,unique:idx_t"`, `gorm:"unique:idx_t"`} {
		_, err := buildSchema(taggedModel(tag))
		const want = `orm: field T: unique takes no value (got "idx_t"); name a unique index with uniqueIndex:<name>`
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %s", tag, err, want)
		}
	}
}

// TestDedupFlagValues: the lob tag's dedup flag takes every boolean spelling.
func TestDedupFlagValues(t *testing.T) {
	field := func(tag string) reflect.StructField {
		return reflect.StructField{Name: "Blob", Type: lobType, Tag: reflect.StructTag(tag)}
	}
	for value, want := range map[string]bool{
		"dedup": true, "dedup=": true, "dedup=on": true, "dedup=TRUE": true, "dedup=yes": true, "dedup=1": true,
		"dedup=off": false, "dedup=false": false, "dedup=No": false, "dedup=0": false,
	} {
		lf, err := lobOptions(field(`lob:"` + value + `"`))
		if err != nil || lf.Dedup != want {
			t.Errorf("%s: Dedup = %v, %v; want %v", value, lf.Dedup, err, want)
		}
	}
	_, err := lobOptions(field(`lob:"dedup=maybe"`))
	if want := `orm: LOB field "Blob": bad dedup value "maybe": want on|off`; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
}

// TestRelationOptions: a relation reads its orm tag when it has one, else its
// gorm tag; a repeated option takes its last value, an alias counting as its
// canonical spelling.
func TestRelationOptions(t *testing.T) {
	for tag, want := range map[string]map[scan.OptKey]string{
		`orm:"m2m"`:                                  {"m2m": ""},
		`orm:"m2m,m2m:user_roles"`:                   {"m2m": "user_roles"},
		`orm:"fk:a,foreignkey:b"`:                    {"fk": "b"},
		`orm:"foreignkey:b,fk:a"`:                    {"fk": "a"},
		`orm:"fk:a,fk:b"`:                            {"fk": "b"},
		`orm:"fk:,foreignkey:b"`:                     {"fk": "b"},
		`orm:"fk:b,fk:"`:                             {"fk": ""},
		`orm:"m2m:user_roles,many2many"`:             {"m2m": ""},
		`orm:"fk:a" gorm:"foreignKey:b;many2many:x"`: {"fk": "a"},
		`gorm:"foreignKey:a;fk:b"`:                   {"fk": "b"},
		`gorm:"many2many:ur; joinForeignKey : u ;joinReferences:r"`: {"m2m": "ur", "joinfk": "u", "joinref": "r"},
		`gorm:"constraint:OnDelete:CASCADE;;"`:                      {"constraint": "OnDelete:CASCADE"},
		`db:"x"`:                                                    {},
	} {
		got := relationOptions(reflect.StructField{Name: "R", Tag: reflect.StructTag(tag)})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", tag, got, want)
		}
	}
}

// TestFlagOptionValues: a flag option set to a boolean false is off in either
// tag, as if the option were absent, and any other value turns it on.
func TestFlagOptionValues(t *testing.T) {
	flags := []struct {
		orm, gorm string
		typ       reflect.Type
		on        func(*Field) bool
	}{
		{"pk", "primaryKey", reflect.TypeFor[string](), func(f *Field) bool { return f.PrimaryKey }},
		{"notnull", "not null", reflect.TypeFor[string](), func(f *Field) bool { return f.NotNull }},
		{"autocreatetime", "autoCreateTime", reflect.TypeFor[time.Time](), func(f *Field) bool { return f.AutoCreate }},
		{"autoupdatetime", "autoUpdateTime", reflect.TypeFor[time.Time](), func(f *Field) bool { return f.AutoUpdate }},
		{"readonly", "", reflect.TypeFor[string](), func(f *Field) bool { return !f.Writable }},
		{"writeonly", "", reflect.TypeFor[string](), func(f *Field) bool { return !f.Readable }},
		{"nomigrate", "", reflect.TypeFor[string](), func(f *Field) bool { return f.NoMigrate }},
		{"soft_delete", "", reflect.TypeFor[*time.Time](), func(f *Field) bool { return f.SoftDelete }},
	}
	for _, fl := range flags {
		for suffix, want := range map[string]bool{"": true, ":true": true, ":1": true, ":false": false, ":FALSE": false, ": false ": false, ":0": false} {
			tags := []string{`orm:"t,` + fl.orm + suffix + `"`}
			if fl.gorm != "" {
				tags = append(tags, `gorm:"`+fl.gorm+suffix+`"`)
			}
			for _, tag := range tags {
				s, err := buildSchema(reflect.StructOf([]reflect.StructField{
					{Name: "ID", Type: reflect.TypeFor[int64]()},
					{Name: "T", Type: fl.typ, Tag: reflect.StructTag(tag)},
				}))
				if err != nil {
					t.Errorf("%s: %v", tag, err)
				} else if got := fl.on(s.Fields[1]); got != want {
					t.Errorf("%s: on = %v, want %v", tag, got, want)
				}
			}
		}
	}
	s, err := buildSchema(reflect.StructOf([]reflect.StructField{
		{Name: "ID", Type: reflect.TypeFor[int64]()},
		{Name: "T", Type: reflect.TypeFor[int64](), Tag: `gorm:"autoCreateTime:milli"`},
	}))
	if err != nil || !s.Fields[1].AutoCreate {
		t.Errorf("autoCreateTime:milli is off (%v), want on", err)
	}
}

// TestAutoIncrementFlagValues: autoincrement:false (and noauto) makes an
// integer key caller-assigned; noauto:false keeps the default.
func TestAutoIncrementFlagValues(t *testing.T) {
	for tag, want := range map[string]bool{
		`gorm:"primaryKey"`:                            true,
		`gorm:"primaryKey;autoIncrement"`:              true,
		`gorm:"primaryKey;autoIncrement:true"`:         true,
		`gorm:"primaryKey;autoIncrement:false"`:        false,
		`gorm:"autoIncrement:false"`:                   false,
		`orm:"id,pk,autoincrement:false"`:              false,
		`db:"id,pk,autoincrement:false"`:               false,
		`orm:"id,pk,noauto"`:                           false,
		`orm:"id,pk,noauto:false"`:                     true,
		`orm:"id,pk,autoincrement:false,noauto:false"`: false,
	} {
		s, err := buildSchema(reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64](), Tag: reflect.StructTag(tag)},
			{Name: "T", Type: reflect.TypeFor[string]()},
		}))
		if err != nil || !s.Fields[0].PrimaryKey {
			t.Errorf("%s: %v, want a primary key", tag, err)
			continue
		}
		if f := s.Fields[0]; f.AutoIncrement != want || f.dialField.AutoIncrement != want {
			t.Errorf("%s: Auto = %v, want %v", tag, f.AutoIncrement, want)
		}
	}
}
