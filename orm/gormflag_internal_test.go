package orm

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// gormFlagValues are the suffixes a gorm flag is tried with, each mapped to
// whether GORM reads the flag as set: bare, or any value but an empty one and
// false in any letter case.
var gormFlagValues = map[string]bool{
	"":       true,
	":":      false,
	":false": false,
	":FALSE": false,
	":0":     true,
	":no":    true,
	":off":   true,
	":true":  true,
	":1":     true,
	":junk":  true,
}

// TestGormFlagValues: each flag of a gorm tag reads its value as GORM does, so
// primaryKey:0 is a key and autoCreateTime:off stamps, while primaryKey: and
// autoCreateTime:false do not; no value is an error.
func TestGormFlagValues(t *testing.T) {
	flags := []struct {
		key string // the gorm key, as written
		typ reflect.Type
		on  func(*Field) bool
	}{
		{"primaryKey", reflect.TypeFor[string](), func(f *Field) bool { return f.PrimaryKey }},
		{"primary_key", reflect.TypeFor[string](), func(f *Field) bool { return f.PrimaryKey }},
		{"not null", reflect.TypeFor[string](), func(f *Field) bool { return f.NotNull }},
		{"notNull", reflect.TypeFor[string](), func(f *Field) bool { return f.NotNull }},
		{"unique", reflect.TypeFor[string](), func(f *Field) bool { return f.Unique }},
		{"autoCreateTime", reflect.TypeFor[time.Time](), func(f *Field) bool { return f.AutoCreate }},
		{"autoUpdateTime", reflect.TypeFor[time.Time](), func(f *Field) bool { return f.AutoUpdate }},
		{"autoCreateTime", reflect.TypeFor[int64](), func(f *Field) bool { return f.AutoCreate }},
		{"autoUpdateTime", reflect.TypeFor[int64](), func(f *Field) bool { return f.AutoUpdate }},
	}
	for _, fl := range flags {
		for suffix, want := range gormFlagValues {
			tag := `gorm:"` + fl.key + suffix + `"`
			s, err := buildSchema(reflect.StructOf([]reflect.StructField{
				{Name: "ID", Type: reflect.TypeFor[int64]()},
				{Name: "T", Type: fl.typ, Tag: reflect.StructTag(tag)},
			}))
			if err != nil {
				t.Errorf("%s (%s): %v", tag, fl.typ, err)
			} else if got := fl.on(s.Fields[1]); got != want {
				t.Errorf("%s (%s): on = %v, want %v", tag, fl.typ, got, want)
			}
		}
	}
	for suffix, want := range gormFlagValues {
		tag := `gorm:"primaryKey;autoIncrement` + suffix + `"`
		s, err := buildSchema(reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64](), Tag: reflect.StructTag(tag)},
			{Name: "T", Type: reflect.TypeFor[string]()},
		}))
		if err != nil || !s.Fields[0].PrimaryKey {
			t.Errorf("%s: %v, want a primary key", tag, err)
		} else if f := s.Fields[0]; f.AutoIncrement != want || f.dialField.AutoIncrement != want {
			t.Errorf("%s: AutoIncrement = %v, want %v", tag, f.AutoIncrement, want)
		}
	}
}

// TestGormIndexEntryValues: GORM declares the index entries of a gorm tag only
// when its last index or last uniqueIndex entry is bare or has a value, and
// reads an index's unique option as set for any value but an empty one. An
// index the tag leaves unnamed is listed with the name "".
func TestGormIndexEntryValues(t *testing.T) {
	type idx struct {
		name   string
		unique bool
	}
	for tag, want := range map[string][]idx{
		`gorm:"index"`:                    {{"", false}},
		`gorm:"index:"`:                   nil,
		`gorm:"index:false"`:              {{"false", false}},
		`gorm:"index:0"`:                  {{"0", false}},
		`gorm:"uniqueIndex"`:              {{"", true}},
		`gorm:"uniqueIndex:"`:             nil,
		`gorm:"index:idx_a;index:"`:       nil,
		`gorm:"index:;index:idx_a"`:       {{"", false}, {"idx_a", false}},
		`gorm:"index:idx_a;uniqueIndex:"`: {{"", true}}, // the plain idx_a is redundant beside it
		`gorm:"index:,unique"`:            {{"", true}},
		`gorm:"index:,unique:"`:           {{"", false}},
		`gorm:"index:,unique:false"`:      {{"", true}},
		`gorm:"index:,unique:0"`:          {{"", true}},
	} {
		typ := reflect.StructOf([]reflect.StructField{
			{Name: "ID", Type: reflect.TypeFor[int64]()},
			{Name: "T", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)},
		})
		s, err := buildSchema(typ)
		if err != nil {
			t.Errorf("%s: %v", tag, err)
			continue
		}
		var got []idx
		for _, ix := range s.Indexes {
			name := ix.Name
			if !strings.Contains(tag, name) {
				name = "" // the default name
			}
			got = append(got, idx{name, ix.Unique})
		}
		byName := func(a, b idx) int { return strings.Compare(a.name, b.name) }
		slices.SortFunc(got, byName)
		slices.SortFunc(want, byName)
		if !slices.Equal(got, want) {
			t.Errorf("%s: indexes %v, want %v", tag, got, want)
		}
	}
}
