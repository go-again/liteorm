package gen

import (
	"slices"
	"strings"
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

// TestPortGormFlagValues: each gorm flag ports to the orm tag with the meaning
// GORM gives its value, so autoCreateTime:0 ports as autocreatetime and
// primaryKey: on an id column as pk:false.
func TestPortGormFlagValues(t *testing.T) {
	cases := []struct {
		field, key string // the field and the gorm key, as written
		prefix     string // gorm entries before the flag
		on, off    string // the port when the flag is set, and when it is not
	}{
		{"Code", "primaryKey", "", "code,pk", ""},
		{"Code", "primary_key", "", "code,pk", ""},
		{"ID", "primaryKey", "", "id,pk", "id,pk:false"},
		{"ID", "autoIncrement", "primaryKey;", "id,pk,autoincrement", "id,pk,noauto"},
		{"Name", "not null", "", "name,notnull", ""},
		{"Name", "notNull", "", "name,notnull", ""},
		{"Name", "unique", "", "name,unique", ""},
		{"Made", "autoCreateTime", "", "made,autocreatetime", ""},
		{"Made", "autoUpdateTime", "", "made,autoupdatetime", ""},
		{"Part", "embedded", "", "part,embedded", "part,embedded"}, // GORM embeds whatever the value
	}
	for _, c := range cases {
		for suffix, on := range gormFlagValues {
			gorm := c.prefix + c.key + suffix
			want := c.off
			if on {
				want = c.on
			}
			if got, notes := portGormContent(c.field, gorm, false); got != want || len(notes) > 0 {
				t.Errorf("%s %q: ported %q, %q; want %q", c.field, gorm, got, notes, want)
			}
		}
	}
	for suffix, want := range map[string]string{":milli": "made,autocreatetime:milli", ":NANO": "made,autocreatetime:nano"} {
		if got, _ := portGormContent("Made", "autoCreateTime"+suffix, false); got != want {
			t.Errorf("autoCreateTime%s: ported %q, want %q", suffix, got, want)
		}
	}
}

// TestPortGormIndexEntryValues: GORM declares the index entries of a gorm tag
// only when its last index or last uniqueIndex entry is bare or has a value,
// so the port drops them, with a note, when those are all empty; an index's
// unique option is set by any value but an empty one.
func TestPortGormIndexEntryValues(t *testing.T) {
	for gorm, want := range map[string]string{
		"index":                    "name,index",
		"index:false":              "name,index:false",
		"index:0":                  "name,index:0",
		"uniqueIndex":              "name,unique",
		"index:;index:idx_a":       "name,index,index:idx_a",
		"index:idx_a;uniqueIndex:": "name,index:idx_a,unique",
		"index:,unique":            "name,unique",
		"index:,unique:":           "name,index",
		"index:,unique:false":      "name,unique",
	} {
		if got, notes := portGormContent("Name", gorm, false); got != want || len(notes) > 0 {
			t.Errorf("%q: ported %q, %q; want %q", gorm, got, notes, want)
		}
	}
	for _, gorm := range []string{"index:", "uniqueIndex:", "index:idx_a;index:", "index:;uniqueIndex:"} {
		got, notes := portGormContent("Name", gorm, false)
		if got != "" || !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "GORM declares no index") }) {
			t.Errorf("%q: ported %q, %q; want no tag and a note that GORM declares no index", gorm, got, notes)
		}
	}
	if r := gormTagKept("index:ix,where:a > 0;index:"); r != "" {
		t.Errorf("an index GORM does not declare keeps the gorm tag: %s", r)
	}
}

// TestPortSourceSoftDeleteZeroValue: rows that a time other than NULL marks as live need a
// migration, which a note asks for.
func TestPortSourceSoftDeleteZeroValue(t *testing.T) {
	_, notes, err := PortSource([]byte("package m\n\nimport \"gorm.io/gorm\"\n\ntype Book struct {\n\tID        uint\n\tDeletedAt gorm.DeletedAt `gorm:\"zeroValue:'1970-01-01 00:00:01'\"`\n}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(notes, func(n Note) bool {
		return strings.Contains(n.Message, "finds none of the live rows") && strings.Contains(n.Message, "'1970-01-01 00:00:01'")
	}) {
		t.Errorf("no note about the live rows: %+v", notes)
	}
}
