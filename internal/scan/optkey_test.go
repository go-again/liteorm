package scan

import (
	"maps"
	"slices"
	"testing"
)

// TestOptionAliasesKnown: every alias spelling, gorm's and the orm tag's own,
// maps onto a canonical key the orm tag accepts; no alias is itself a canonical
// spelling, and no spelling is in both alias tables.
func TestOptionAliasesKnown(t *testing.T) {
	for _, aliases := range []map[string]OptKey{optionAliases, ormAliases} {
		for alias, key := range aliases {
			if !knownOptions[key] {
				t.Errorf("alias %q maps to %q, which is not a known option", alias, key)
			}
			if knownOptions[OptKey(alias)] {
				t.Errorf("alias %q is itself a canonical key", alias)
			}
			if OptionKey(alias) != key {
				t.Errorf("OptionKey(%q) = %q, want %q", alias, OptionKey(alias), key)
			}
		}
	}
	for alias := range ormAliases {
		if _, ok := optionAliases[alias]; ok {
			t.Errorf("alias %q is in both alias tables", alias)
		}
	}
	for key := range flagOptions {
		if !knownOptions[key] {
			t.Errorf("flag option %q is not a known option", key)
		}
	}
	for key := range ormShortKeys {
		if !knownOptions[key] {
			t.Errorf("orm short key %q is not a known option", key)
		}
	}
	if knownOptions[OptIgnore] {
		t.Errorf("the gorm ignore key %q is an orm tag option", OptIgnore)
	}
}

// TestIsORMShorthand: the spellings only the orm tag accepts, in any case, and
// none GORM reads.
func TestIsORMShorthand(t *testing.T) {
	want := []string{"auto", "embed", "fk", "joinfk", "joinref", "m2m", "pk", "poly", "prefix", "ref"}
	var got []string
	for _, s := range slices.Concat(slices.Collect(maps.Keys(optionAliases)), slices.Collect(maps.Keys(ormAliases))) {
		if IsORMShorthand(s) {
			got = append(got, s)
		}
	}
	for k := range knownOptions {
		if IsORMShorthand(string(k)) {
			got = append(got, string(k))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("orm shorthands = %q, want %q", got, want)
	}
	for _, s := range []string{" PK ", "Poly", "EMBED"} {
		if !IsORMShorthand(s) {
			t.Errorf("IsORMShorthand(%q) = false", s)
		}
	}
	for _, s := range []string{"primaryKey", "foreignKey", "many2many", "embedded", "references", "polymorphic", "autoIncrement", "-", ""} {
		if IsORMShorthand(s) {
			t.Errorf("IsORMShorthand(%q) = true", s)
		}
	}
}

// TestParseGormIgnore: the values of a gorm ignore entry, in any case.
func TestParseGormIgnore(t *testing.T) {
	for _, c := range []struct {
		v    string
		want GormIgnore
		ok   bool
	}{
		{"", GormIgnoreField, false},
		{"-", GormIgnoreField, true},
		{"all", GormIgnoreField, true},
		{"ALL", GormIgnoreField, true},
		{"migration", GormIgnoreMigration, true},
		{"Migration", GormIgnoreMigration, true},
		{"read", GormIgnoreField, false},
		{"migrations", GormIgnoreField, false},
	} {
		if got, ok := ParseGormIgnore(c.v); got != c.want || ok != c.ok {
			t.Errorf("ParseGormIgnore(%q) = %v, %v; want %v, %v", c.v, got, ok, c.want, c.ok)
		}
	}
}

// TestIndexOptKeys: the gorm index options, matched in any case and with
// surrounding space; IndexOptKeys returns a copy.
func TestIndexOptKeys(t *testing.T) {
	want := []IndexOptKey{"priority", "unique", "class", "where", "sort", "length", "expression", "composite", "option", "collate", "includedeleted", "nullsfirst", "nullslast"}
	got := IndexOptKeys()
	if !slices.Equal(got, want) {
		t.Fatalf("IndexOptKeys() = %q, want %q", got, want)
	}
	got[0] = "changed"
	if IndexOptKeys()[0] != IndexOptPriority {
		t.Error("IndexOptKeys returns the shared list, not a copy")
	}
	for _, s := range []string{"priority", " Where ", "COLLATE"} {
		if !IsIndexOption(s) {
			t.Errorf("IsIndexOption(%q) = false", s)
		}
	}
	for _, s := range []string{"", "type", "comment", "name", "index"} {
		if IsIndexOption(s) {
			t.Errorf("IsIndexOption(%q) = true", s)
		}
	}
	if k := IndexOptionKey(" Sort "); k != IndexOptSort {
		t.Errorf("IndexOptionKey(%q) = %q, want %q", " Sort ", k, IndexOptSort)
	}
}

// A sort value is asc or desc in any letter case.
func TestParseIndexSort(t *testing.T) {
	for v, want := range map[string][2]bool{"asc": {false, true}, " DESC ": {true, true}, "Desc": {true, true}, "": {}, "descending": {}} {
		if desc, ok := ParseIndexSort(v); desc != want[0] || ok != want[1] {
			t.Errorf("ParseIndexSort(%q) = %v, %v; want %v", v, desc, ok, want)
		}
	}
}
