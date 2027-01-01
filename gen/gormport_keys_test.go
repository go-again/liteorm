package gen

import (
	"slices"
	"strings"
	"testing"

	"liteorm.org/internal/scan"
)

// TestPortGormIndexOptions: the porter carries over the gorm index options the
// orm package honors and drops every other one, by the same list.
func TestPortGormIndexOptions(t *testing.T) {
	honored := map[scan.IndexOptKey]string{
		scan.IndexOptPriority: "priority:2",
		scan.IndexOptUnique:   "unique",
		scan.IndexOptClass:    "class:UNIQUE",
		scan.IndexOptSort:     "sort:asc",

		scan.IndexOptComposite:      "composite:x",
		scan.IndexOptIncludeDeleted: "includeDeleted",
		scan.IndexOptNullsFirst:     "nullsFirst",
		scan.IndexOptNullsLast:      "nullsLast",
	}
	for _, k := range scan.IndexOptKeys() {
		opt, ok := honored[k]
		if !ok {
			opt = string(k) + ":x"
		}
		_, dropped := portGormIndex(false, "ix, "+strings.ToUpper(opt[:1])+opt[1:])
		if want := !ok; (len(dropped) > 0) != want {
			t.Errorf("%s: dropped = %q, want dropped %v", opt, dropped, want)
		}
	}
	for v, want := range map[string]string{
		"ix,priority:2":                     "index:ix:2",
		"ix,Unique":                         "uniqueindex:ix",
		"ix,class:unique,priority:1":        "uniqueindex:ix:1",
		",unique":                           "unique",
		"":                                  "index",
		"ix,sort:DESC":                      "index:ix:desc",
		"ix,priority:2,sort:desc":           "index:ix:2:desc",
		"ix,unique,sort:desc":               "uniqueindex:ix:desc",
		",sort:desc":                        "index::desc",
		",sort:desc,unique":                 "uniqueindex::desc",
		",sort:asc,priority:3":              "index",
		",sort:desc,priority:3":             "index::desc",
		"ix,length:10":                      "index:ix:length=10",
		"ix,length:0":                       "index:ix",
		",length:10":                        "index::length=10",
		",unique,length:10":                 "uniqueindex::length=10",
		"ix,length:10,priority:2,sort:desc": "index:ix:2:desc:length=10",
		"ix,unique,includeDeleted":          "uniqueindex:ix:includedeleted",
		",class:UNIQUE,includeDeleted":      "uniqueindex::includedeleted",
		"ix,includeDeleted":                 "index:ix",
	} {
		if got, dropped := portGormIndex(false, v); got != want || len(dropped) > 0 {
			t.Errorf("portGormIndex(%q) = %q, %q; want %q", v, got, dropped, want)
		}
	}
	// Only a where: predicate and a composite: name keep the gorm tag; any other dropped option
	// ports the field without it.
	if r := gormTagKept("index:ix,WHERE:a > 0"); r == "" {
		t.Error("a where: predicate does not keep the gorm tag")
	}
	if r := gormTagKept("index:,composite:mail,priority:2"); !strings.Contains(r, "composite:") {
		t.Errorf("a composite: name doesn't keep the gorm tag: %q", r)
	}
	if r := gormTagKept("index:ix,composite:2"); r != "" {
		t.Errorf("a composite: beside a name keeps the gorm tag: %s", r)
	}
	if r := gormTagKept("index:ix,where:a > 0,collate:nocase"); r != "" {
		t.Errorf("a collate option keeps the gorm tag: %s", r)
	}
}

// TestPortGormShorthandsAndIgnore: a spelling only the orm tag accepts is
// dropped from a gorm tag with a note, since GORM ignores it; the gorm ignore
// entry skips the field, keeps it out of migrations, or is dropped when its
// value is none GORM defines, an empty value included.
func TestPortGormShorthandsAndIgnore(t *testing.T) {
	got, notes := portGormContent("Name", "PK;auto;embed;prefix:p_;fk:a;ref:b;m2m:c;joinfk:d;joinref:e;poly:f;notNull", false)
	if got != "name,notnull" {
		t.Errorf("content = %q, want %q", got, "name,notnull")
	}
	for _, k := range []string{"pk", "auto", "embed", "prefix:p_", "fk:a", "ref:b", "m2m:c", "joinfk:d", "joinref:e", "poly:f"} {
		if !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, `dropped unsupported gorm tag key "`+k+`"`) }) {
			t.Errorf("no drop note for %q: %q", k, notes)
		}
	}
	for tag, want := range map[string]string{
		"-":           "-",
		"-:-":         "-",
		"-:ALL":       "-",
		"-:all;size:": "-",
		"-:Migration": "name,nomigrate",
		"-:read":      "",
		"-:":          "",
		"-:;size:8":   "name,size:8",
	} {
		got, notes := portGormContent("Name", tag, false)
		if got != want {
			t.Errorf("%s: content = %q, want %q", tag, got, want)
		}
		dropped := map[string]string{"-:read": `"-:read"`, "-:": `"-:"`, "-:;size:8": `"-:"`}[tag]
		if dropNote := len(notes) == 1 && strings.Contains(notes[0], "dropped unsupported gorm tag key "+dropped); dropNote != (dropped != "") {
			t.Errorf("%s: notes = %q", tag, notes)
		}
	}
}

// TestPortGormSoftDeleteAndNoMigrate: soft_delete and nomigrate in a gorm tag,
// which the orm package reads from either tag, port to the orm tag, once each,
// with the gorm truthiness; a value that turns one off ports to nothing.
func TestPortGormSoftDeleteAndNoMigrate(t *testing.T) {
	for _, c := range []struct {
		tag        string
		softDelete bool // the field's type is gorm.DeletedAt
		want       string
	}{
		{"softDelete", false, "name,softdelete"},
		{"soft_delete;nomigrate", false, "name,softdelete,nomigrate"},
		{"softDelete", true, "name,softdelete"},
		{"nomigrate;-:migration", false, "name,nomigrate"},
		{"softDelete:false;nomigrate:", false, ""},
		{"nomigrate:no", false, "name,nomigrate"},
	} {
		got, notes := portGormContent("Name", c.tag, c.softDelete)
		if got != c.want || len(notes) != 0 {
			t.Errorf("%s (type soft delete %v): content = %q, notes %q, want %q", c.tag, c.softDelete, got, notes, c.want)
		}
	}
}

// TestPortGormShorthandBesideCanonical: an orm-only spelling never overrides
// the canonical gorm key it shares a name with; it is dropped with a note in
// either order, and the key GORM honors is kept.
func TestPortGormShorthandBesideCanonical(t *testing.T) {
	for _, tag := range []string{"primaryKey;pk", "pk;primaryKey", "foreignKey:A;fk:B", "fk:B;foreignKey:A"} {
		got, notes := portGormContent("Name", tag, false)
		want := "name,pk"
		if strings.Contains(tag, "oreign") {
			want = "name,fk:A"
		}
		if got != want {
			t.Errorf("%s: content = %q, want %q", tag, got, want)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "dropped unsupported gorm tag key") {
			t.Errorf("%s: notes = %q", tag, notes)
		}
	}
}
