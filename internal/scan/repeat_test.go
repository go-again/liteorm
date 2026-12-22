package scan_test

import (
	"reflect"
	"testing"

	"liteorm.org/internal/scan"
	"liteorm.org/orm"
)

// colView is what both front-ends make of a column's tag.
type colView struct {
	Column      string
	PK, Auto    bool
	Codec       string
	Read, Write bool
	NotNull     bool // orm only
	Size        int  // orm only
}

// TestRepeatedOptionLastWins: an option repeated in one tag, in any accepted
// spelling, takes its last value, in the db, orm and gorm tags alike and in both
// front-ends (the scanner the query front-end uses, and the orm schema).
func TestRepeatedOptionLastWins(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		tag  string
		want colView
	}{
		{reflect.TypeFor[int64](), `orm:"c,pk:false,pk"`, colView{Column: "c", PK: true, Auto: true, Read: true, Write: true, NotNull: true}},
		{reflect.TypeFor[int64](), `orm:"c,pk,pk:false"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[int64](), `orm:"c,pk,noauto,autoincrement"`, colView{Column: "c", PK: true, Auto: true, Read: true, Write: true, NotNull: true}},
		{reflect.TypeFor[string](), `orm:",column:x,column:y"`, colView{Column: "y", Read: true, Write: true}},
		{reflect.TypeFor[[]string](), `orm:"c,codec:json,codec:gob"`, colView{Column: "c", Codec: "gob", Read: true, Write: true}},
		{reflect.TypeFor[[]string](), `orm:"c,serializer:gob,codec:json"`, colView{Column: "c", Codec: "json", Read: true, Write: true}},
		{reflect.TypeFor[string](), `orm:"c,readonly,readonly:false"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[string](), `orm:"c,writeonly:false,writeonly"`, colView{Column: "c", Write: true}},
		{reflect.TypeFor[string](), `orm:"c,notnull,notnull:false"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[string](), `orm:"c,size:10,size:20"`, colView{Column: "c", Read: true, Write: true, Size: 20}},
		{reflect.TypeFor[int64](), `db:"c,pk:false,pk"`, colView{Column: "c", PK: true, Auto: true, Read: true, Write: true, NotNull: true}},
		{reflect.TypeFor[int64](), `db:"c,pk,pk:false"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[[]string](), `db:"c,codec:json,codec:gob"`, colView{Column: "c", Codec: "gob", Read: true, Write: true}},
		{reflect.TypeFor[int64](), `gorm:"column:c;primaryKey;primaryKey:false"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[string](), `gorm:"column:a;column:c"`, colView{Column: "c", Read: true, Write: true}},
		{reflect.TypeFor[string](), `gorm:"column:c;size:10;size:20;not null;not null:false"`, colView{Column: "c", Read: true, Write: true, Size: 20}},
		{reflect.TypeFor[string](), `gorm:"column:c;->;<-"`, colView{Column: "c", Read: true, Write: true}},
	}
	for _, c := range cases {
		fields := []reflect.StructField{{Name: "F", Type: c.typ, Tag: reflect.StructTag(c.tag)}}
		if !c.want.PK {
			fields = append(fields, reflect.StructField{Name: "ID", Type: reflect.TypeFor[int64](), Tag: `orm:"id,pk"`})
		}
		st := reflect.StructOf(fields)
		sf := st.Field(0)

		ci, err := scan.ResolveColumn(sf)
		if err != nil {
			t.Errorf("%s: scan: %v", c.tag, err)
			continue
		}
		a := scan.FieldAccess(sf)
		got := colView{Column: ci.Name, PK: ci.PK, Auto: ci.Auto, Codec: ci.Codec, Read: a.Read, Write: a.Create && a.Update}
		want := c.want
		want.NotNull, want.Size = false, 0
		if got != want {
			t.Errorf("%s: scan = %+v, want %+v", c.tag, got, want)
		}

		s, err := orm.SchemaOfType(st)
		if err != nil {
			t.Errorf("%s: orm: %v", c.tag, err)
			continue
		}
		f := s.Fields[0]
		got = colView{Column: f.Column, PK: f.PrimaryKey, Auto: f.AutoIncrement, Codec: f.Codec, Read: f.Readable, Write: f.Writable, NotNull: f.NotNull, Size: f.Size}
		if want = c.want; got != want {
			t.Errorf("%s: orm = %+v, want %+v", c.tag, got, want)
		}
	}
}
