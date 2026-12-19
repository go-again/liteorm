package scan

import (
	"reflect"
	"strings"
	"testing"
)

// TestDBTagOptions: every option the db tag takes resolves, in any accepted
// spelling, and any other option is an error naming the field and the option.
func TestDBTagOptions(t *testing.T) {
	type model struct {
		A string `db:"a,pk"`
		B int64  `db:"b,autoincrement"`
		C int64  `db:"id,noauto"`
		D string `db:"d,codec:json"`
		E string `db:"e,primaryKey"`
		F int64  `db:"f,auto"`
		G string `db:"g,serializer:json"`
		H string `db:"h,"`
		I string `db:",pk"`
	}
	want := map[string]ColumnInfo{
		"A": {Name: "a", PK: true},
		"B": {Name: "b", Auto: true},
		"C": {Name: "id", PK: true},
		"D": {Name: "d", Codec: "json"},
		"E": {Name: "e", PK: true},
		"F": {Name: "f", Auto: true},
		"G": {Name: "g", Codec: "json"},
		"H": {Name: "h"},
		"I": {Name: "i", PK: true},
	}
	rt := reflect.TypeFor[model]()
	for i := range rt.NumField() {
		sf := rt.Field(i)
		ci, err := ResolveColumn(sf)
		if err != nil {
			t.Errorf("%s: %v", sf.Name, err)
			continue
		}
		if ci != want[sf.Name] {
			t.Errorf("%s: %+v, want %+v", sf.Name, ci, want[sf.Name])
		}
	}

	type bad struct {
		Name  string `db:"name,uniq"`
		Other string `db:"other,notnull"`
	}
	bt := reflect.TypeFor[bad]()
	for i := range bt.NumField() {
		sf := bt.Field(i)
		_, err := ResolveColumn(sf)
		if err == nil {
			t.Errorf("%s: an unknown db tag option resolved", sf.Name)
			continue
		}
		opt := strings.TrimPrefix(sf.Tag.Get("db"), strings.ToLower(sf.Name)+",")
		if !strings.Contains(err.Error(), "field "+sf.Name) || !strings.Contains(err.Error(), `"`+opt+`"`) {
			t.Errorf("%s: error %q should name the field and the option %q", sf.Name, err, opt)
		}
	}
}
