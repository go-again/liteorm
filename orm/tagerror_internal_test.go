package orm

import (
	"reflect"
	"strings"
	"testing"

	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

type teItem struct {
	ID     int64
	TagID  int64
	Amount int64
}

type teBase struct {
	ID   int64  `orm:"id,omitzero"`
	City string `orm:"city"`
}

type teSettings struct{ Theme string }

// A wrong option is the same error in both front-ends, but for the prefix. What only orm
// has a use for is an error of orm alone.
func TestTagErrorsOfBothFrontEnds(t *testing.T) {
	const both, ormOnly, none = "both", "orm", "none"
	for name, tt := range map[string]struct {
		model any
		who   string
		want  string
	}{
		"unknown": {struct {
			Name string `orm:"name,dflt:x"`
		}{}, both, `field Name: unknown orm tag option "dflt"`},
		"unknown beside a db tag": {struct {
			Name string `db:"name" orm:"name,readonyl"`
		}{}, both, `field Name: unknown orm tag option "readonyl"`},
		"a check with a comma": {struct {
			Kind string `orm:"kind,check:kind IN ('a','b')"`
		}{}, both, "splits on commas"},
		"embed": {struct {
			ID   int64
			Home teBase `orm:"embedded,prefx:home_"`
		}{}, both, `field Home: unknown orm tag option "prefx"`},
		"in an embed": {struct {
			ID   int64
			Home struct {
				City string `orm:"city,notnul"`
			} `orm:"embedded,prefix:home_"`
		}{}, both, `field City: unknown orm tag option "notnul"`},
		"a codec, misspelled": {struct {
			ID   int64
			Meta teSettings `orm:",codc:json"`
		}{}, both, `field Meta: unknown orm tag option "codc"`},
		"a map's codec, misspelled": {struct {
			ID   int64
			Meta map[string]any `orm:"meta,codc:json"`
		}{}, both, `field Meta: unknown orm tag option "codc"`},
		"omitzero": {struct {
			Name string `orm:"name,omitzero"`
		}{}, both, "field Name: omitzero needs a default: to store"},
		"omitzero with an empty default": {struct {
			Name string `orm:"name,omitzero,default:"`
		}{}, both, "field Name: omitzero needs a default: to store"},
		"omitzero on a key of the caller": {struct {
			ID int64 `orm:"id,pk,noauto,omitzero"`
		}{}, both, "field ID: omitzero needs a default: to store"},
		"omitzero on part of a key": {struct {
			A int64 `orm:"a,pk,omitzero"`
			B int64 `orm:"b,pk"`
		}{}, both, "field A: omitzero needs a default: on part of a composite key"},
		"a stamp's value": {struct {
			CreatedAt int64 `orm:"created_at,autocreatetime:mili"`
		}{}, both, "field CreatedAt: autocreatetime:mili: want on, off, milli or nano"},

		"two fields with one column": {struct {
			ID    int64
			Title string `orm:"title"`
			Head  string `orm:"TITLE"`
		}{}, both, `fields Title and Head both map to column "TITLE"`},
		"a prefix that meets a column": {struct {
			ID       int64
			HomeCity string
			Home     teBase `orm:"embedded,prefix:home_"`
		}{}, both, `fields HomeCity and Home.City both map to column "home_city"`},

		"unknown option of a relation": {struct {
			ID    int64
			Items []teItem `orm:"fk:tag_id,onDelet:cascade"`
		}{}, ormOnly, `field Items: unknown orm tag option "onDelet"`},
		"a constraint on a column": {struct {
			OwnerID int64 `orm:"owner_id,onDelete:cascade"`
		}{}, ormOnly, `the orm tag option "onDelete" belongs on the relation field`},
		"an index option on its own": {struct {
			Name string `orm:"name,index,priority:2"`
		}{}, ormOnly, "is an index sub-option"},
		"an index direction": {struct {
			Name string `orm:"name,index:desc"`
		}{}, ormOnly, "would name the index"},
		"a size": {struct {
			Name string `orm:"name,size:long"`
		}{}, ormOnly, `size "long" is not an integer or max`},
		"a stamp's field": {struct {
			CreatedAt string `orm:"created_at,autocreatetime"`
		}{}, ormOnly, "needs a time or integer field"},
		"a relation without a key": {struct {
			ID    int64
			Items []teSettings
		}{}, ormOnly, ""},

		"gorm": {struct {
			Name string `gorm:"size:64;comment:the name;precision:3;omitzero"`
		}{}, none, ""},
		"a skipped field": {struct {
			ID   int64
			Name string `orm:"-,nonsense"`
		}{}, none, ""},
		"omitzero on a key": {struct {
			ID int64 `orm:"id,omitzero"`
		}{}, none, ""},
		"omitzero on the key of an embed": {struct {
			ID   int64
			Home teBase `orm:"embedded,prefix:home_"`
		}{}, none, ""},
	} {
		t.Run(name, func(t *testing.T) {
			typ := reflect.TypeOf(tt.model)
			_, o := SchemaOfType(typ)
			q := scan.ModelErrorOf(typ, sqlgen.SQLite)
			if (o != nil) != (tt.who != none) || (q != nil) != (tt.who == both) {
				t.Fatalf("orm: %v\nquery: %v\nwant an error of: %s", o, q, tt.who)
			}
			if o != nil && !strings.Contains(o.Error(), tt.want) {
				t.Errorf("orm: %v; want %q", o, tt.want)
			}
			if q != nil && strings.TrimPrefix(o.Error(), "orm: ") != strings.TrimPrefix(q.Error(), "liteorm: ") {
				t.Errorf("two texts:\n%v\n%v", o, q)
			}
		})
	}
}
