package scan

import (
	"reflect"
	"testing"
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

// ormFlagValues are the same suffixes mapped to whether a db or orm tag reads
// the flag as set (see Option.On): a boolean false is off, anything else on.
var ormFlagValues = map[string]bool{
	"":       true,
	":":      true,
	":false": false,
	":FALSE": false,
	":0":     false,
	":no":    false,
	":off":   false,
	":true":  true,
	":1":     true,
	":junk":  true,
}

// flagOption parses the single entry key+suffix.
func flagOption(key, suffix string) Option {
	return ParseOptions([]string{key + suffix})[0]
}

func TestTagKindFlag(t *testing.T) {
	for suffix, want := range gormFlagValues {
		if got := TagGorm.Flag(flagOption("primaryKey", suffix)); got != want {
			t.Errorf("gorm primaryKey%s: Flag = %v, want %v", suffix, got, want)
		}
	}
	for _, kind := range []TagKind{TagORM, TagDB} {
		for suffix, want := range ormFlagValues {
			if got := kind.Flag(flagOption("pk", suffix)); got != want {
				t.Errorf("%s pk%s: Flag = %v, want %v", kind, suffix, got, want)
			}
		}
	}
}

// TestResolveColumnGormFlagValues: the key and auto-increment flags of a gorm
// tag read as GORM reads them, for the query front-end too.
func TestResolveColumnGormFlagValues(t *testing.T) {
	for _, key := range []string{"primaryKey", "primary_key", "PRIMARYKEY"} {
		for suffix, want := range gormFlagValues {
			tag := `gorm:"column:code;` + key + suffix + `"`
			ci, err := ResolveColumn(reflect.StructField{Name: "Code", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)})
			if err != nil || ci.PK != want {
				t.Errorf("%s: PK = %v, %v; want %v", tag, ci.PK, err, want)
			}
		}
	}
	for suffix, want := range gormFlagValues {
		tag := `gorm:"primaryKey;autoIncrement` + suffix + `"`
		ci, err := ResolveColumn(reflect.StructField{Name: "ID", Type: reflect.TypeFor[int64](), Tag: reflect.StructTag(tag)})
		if err != nil || !ci.PK || ci.Auto != want {
			t.Errorf("%s: PK, Auto = %v, %v, %v; want true, %v", tag, ci.PK, ci.Auto, err, want)
		}
	}
}

// TestEmbeddedInfoGormPresence: GORM embeds a field tagged embedded whatever
// the value.
func TestEmbeddedInfoGormPresence(t *testing.T) {
	type part struct{ A, B string }
	for suffix := range gormFlagValues {
		tag := `gorm:"embedded` + suffix + `"`
		if _, emb := EmbeddedInfo(reflect.StructField{Name: "P", Type: reflect.TypeFor[part](), Tag: reflect.StructTag(tag)}); !emb {
			t.Errorf("%s: not embedded, want embedded", tag)
		}
	}
}

func TestParseAutoTimeGormValues(t *testing.T) {
	for suffix, want := range gormFlagValues {
		on, u, unit, err := ParseAutoTime(TagGorm, flagOption("autoCreateTime", suffix))
		if err != nil || on != want || u != AutoTimeSeconds || unit {
			t.Errorf("gorm autoCreateTime%s = %v, %v, %v, %v; want %v, seconds, false, nil", suffix, on, u, unit, err, want)
		}
	}
	for suffix, want := range map[string]AutoTimeUnit{":milli": AutoTimeMillis, ":NANO": AutoTimeNanos} {
		on, u, unit, err := ParseAutoTime(TagGorm, flagOption("autoUpdateTime", suffix))
		if err != nil || !on || u != want || !unit {
			t.Errorf("gorm autoUpdateTime%s = %v, %v, %v, %v; want true, %v, true, nil", suffix, on, u, unit, err, want)
		}
	}
	if _, _, _, err := ParseAutoTime(TagORM, flagOption("autocreatetime", ":junk")); err == nil {
		t.Error("orm autocreatetime:junk: no error, want one")
	}
	if on, _, _, err := ParseAutoTime(TagORM, flagOption("autocreatetime", ":0")); err != nil || on {
		t.Errorf("orm autocreatetime:0 = %v, %v; want off", on, err)
	}
}

// TestGormIndexed: a gorm tag's index entries declare indexes unless its last
// index and last uniqueIndex entries are each empty.
func TestGormIndexed(t *testing.T) {
	for tag, want := range map[string]bool{
		"":                         false,
		"index":                    true,
		"index:":                   false,
		"index:false":              true,
		"index:0":                  true,
		"index:idx_a":              true,
		"uniqueIndex":              true,
		"uniqueIndex:":             false,
		"index:idx_a;index:":       false,
		"index:;index:idx_a":       true,
		"index:;uniqueIndex":       true,
		"uniqueIndex:;index:idx_a": true,
		"index:,unique":            true,
		"size:10;not null":         false,
	} {
		if got := GormIndexed(ParseOptions(SplitGormTag(tag))); got != want {
			t.Errorf("GormIndexed(%q) = %v, want %v", tag, got, want)
		}
	}
}
