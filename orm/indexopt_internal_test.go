package orm

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"liteorm.org/internal/scan"
)

// honoredIndexOpts is a valid entry of each gorm index option a gorm tag
// honors; every other option of scan.IndexOptKeys is rejected there.
var honoredIndexOpts = map[scan.IndexOptKey]string{
	scan.IndexOptPriority: "priority:2",
	scan.IndexOptUnique:   "unique",
	scan.IndexOptClass:    "class:UNIQUE",
	scan.IndexOptWhere:    "where:a > 0",
	scan.IndexOptSort:     "sort:asc",
	scan.IndexOptLength:   "length:10",

	scan.IndexOptComposite:      "composite:x",
	scan.IndexOptIncludeDeleted: "includeDeleted",
	scan.IndexOptNullsFirst:     "nullsFirst",
	scan.IndexOptNullsLast:      "nullsLast",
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

// TestGormIndexValueOptions: a gorm index value accepts the options it honors
// and rejects every other gorm index option, and any other key, by name.
func TestGormIndexValueOptions(t *testing.T) {
	for _, k := range scan.IndexOptKeys() {
		opt, honored := honoredIndexOpts[k]
		if !honored {
			opt = string(k) + ":x"
		}
		_, err := parseGormIndexValue("F", "ix, "+strings.ToUpper(opt[:1])+opt[1:])
		switch {
		case honored && err != nil:
			t.Errorf("%s: %v", opt, err)
		case !honored && (err == nil || !strings.Contains(err.Error(), "is not supported (supported: priority, unique, class:UNIQUE, where, sort, length, composite, nullsFirst, nullsLast, includeDeleted)")):
			t.Errorf("%s: err = %v, want the unsupported-option error", opt, err)
		}
	}
	if _, err := parseGormIndexValue("F", "ix,comment:x"); err == nil {
		t.Error("comment:x: no error")
	}
}

type ixComposite struct {
	ID    int64  `gorm:"primaryKey"`
	Email string `gorm:"index:,composite:Mail_At,priority:2;index:ix_named,composite:1"`
	At    int64  `gorm:"index:,composite:Mail_At,priority:1;index:ix_named,composite:2"`
	Lone  int64  `gorm:"index:,unique,composite:lone"`
}

func (ixComposite) TableName() string { return "ix_composites" }

// TestGormCompositeIndexOption: composite: names an unnamed index, so the fields that give
// the same one share it, and means nothing beside a name.
func TestGormCompositeIndexOption(t *testing.T) {
	defer scan.SetNaming(scan.ActiveNaming())
	for naming, want := range map[scan.Naming][]string{
		scan.NativeNaming: {"ix_ix_composites_mail_at at,email", "ix_named email,at", "ux_ix_composites_lone lone"},
		scan.GormNaming:   {"idx_ix_composites_lone lone", "idx_ix_composites_mail_at at,email", "ix_named email,at"},
	} {
		scan.SetNaming(naming)
		s, err := SchemaOf[ixComposite]()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, ix := range s.Indexes {
			got = append(got, ix.Name+" "+strings.Join(ix.Columns, ","))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("naming %v: indexes %q, want %q", naming, got, want)
		}
	}
	if _, err := parseGormIndexValue("F", ",composite:"); err == nil || !strings.Contains(err.Error(), "composite:") {
		t.Errorf("an empty composite: gives %v", err)
	}
}
