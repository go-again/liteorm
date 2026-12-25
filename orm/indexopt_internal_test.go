package orm

import (
	"fmt"
	"strings"
	"testing"

	"liteorm.org/internal/scan"
)

// honouredIndexOpts is a valid entry of each gorm index option a gorm tag
// honours; every other option of scan.IndexOptKeys is rejected there.
var honouredIndexOpts = map[scan.IndexOptKey]string{
	scan.IndexOptPriority: "priority:2",
	scan.IndexOptUnique:   "unique",
	scan.IndexOptClass:    "class:UNIQUE",
	scan.IndexOptWhere:    "where:a > 0",
	scan.IndexOptSort:     "sort:asc",
	scan.IndexOptLength:   "length:10",

	scan.IndexOptIncludeDeleted: "includeDeleted",
}

// TestOrmTagRejectsIndexSubOptions: every gorm index option standing alone in
// an orm tag is an error naming it, apart from unique, which the orm tag reads
// as its own unique flag. A key that is no index option is not rejected as one.
func TestOrmTagRejectsIndexSubOptions(t *testing.T) {
	for _, k := range scan.IndexOptKeys() {
		opt := strings.ToUpper(string(k)) + ":x"
		_, err := ormIndexDecls("F", "c,index:ix,"+opt)
		want := fmt.Sprintf("orm: field F: %q is an index sub-option", opt)
		if k == scan.IndexOptUnique {
			want = `orm: field F: unique takes no value (got "x")`
		}
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: err = %v, want prefix %s", opt, err, want)
		}
	}
	if _, err := ormIndexDecls("F", "c,index:ix,comment:x"); err != nil {
		t.Errorf("comment:x: %v", err)
	}
}

// TestGormIndexValueOptions: a gorm index value accepts the options it honours
// and rejects every other gorm index option, and any other key, by name.
func TestGormIndexValueOptions(t *testing.T) {
	for _, k := range scan.IndexOptKeys() {
		opt, honoured := honouredIndexOpts[k]
		if !honoured {
			opt = string(k) + ":x"
		}
		_, err := parseGormIndexValue("F", "ix, "+strings.ToUpper(opt[:1])+opt[1:])
		switch {
		case honoured && err != nil:
			t.Errorf("%s: %v", opt, err)
		case !honoured && (err == nil || !strings.Contains(err.Error(), "is not supported (supported: priority, unique, class:UNIQUE, where, sort, length, includeDeleted)")):
			t.Errorf("%s: err = %v, want the unsupported-option error", opt, err)
		}
	}
	if _, err := parseGormIndexValue("F", "ix,comment:x"); err == nil {
		t.Error("comment:x: no error")
	}
}
