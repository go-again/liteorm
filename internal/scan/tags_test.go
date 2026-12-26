package scan

import (
	"database/sql"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"liteorm.org/codec"
)

type TagInner struct {
	Line string
	City string
}

type embedCases struct {
	Plain        TagInner
	OrmPrefix    TagInner `orm:"embedded,prefix:op_"`
	OrmEmbPrefix TagInner `orm:"embedded,embeddedprefix:oe_"`
	GormEmb      TagInner `gorm:"embedded;embeddedPrefix:ge_"`
	GormEmbUpper TagInner `gorm:"EMBEDDED;EmbeddedPrefix:gu_"`
	GormEmbed    TagInner `gorm:"embed;embeddedprefix:gx_"`
	CodecJSON    TagInner `orm:",codec:json"`
	GormCodec    TagInner `gorm:"serializer:json"`
}

type anonOrmPrefix struct {
	TagInner `orm:",prefix:ap_"`
}

type anonOrmEmbPrefix struct {
	TagInner `orm:"embeddedprefix:ae_"`
}

type anonGormPrefix struct {
	TagInner `gorm:"embeddedPrefix:ag_"`
}

type anonOrmSkip struct {
	TagInner `orm:"-"`
}

type anonDBSkip struct {
	TagInner `db:"-"`
}

type anonGormSkip struct {
	TagInner `gorm:"-"`
}

type anonGormSkipAll struct {
	TagInner `gorm:"-:all"`
}

type anonCodec struct {
	TagInner `orm:"inner,codec:json"`
}

func fieldOf(t *testing.T, v any, name string) reflect.StructField {
	t.Helper()
	rt := reflect.TypeOf(v)
	if name == "" {
		return rt.Field(0)
	}
	sf, ok := rt.FieldByName(name)
	if !ok {
		t.Fatalf("%T has no field %s", v, name)
	}
	return sf
}

func TestEmbeddedInfo(t *testing.T) {
	cases := []struct {
		name       string
		model      any
		field      string // "" for the first field
		wantPrefix string
		wantEmb    bool
	}{
		{"named struct without tag", embedCases{}, "Plain", "", false},
		{"orm embedded prefix alias", embedCases{}, "OrmPrefix", "op_", true},
		{"orm embedded embeddedprefix", embedCases{}, "OrmEmbPrefix", "oe_", true},
		{"gorm embedded embeddedPrefix", embedCases{}, "GormEmb", "ge_", true},
		{"gorm keys in any case", embedCases{}, "GormEmbUpper", "gu_", true},
		{"gorm key spellings via OptionKey", embedCases{}, "GormEmbed", "gx_", true},
		{"named struct with orm codec", embedCases{}, "CodecJSON", "", false},
		{"named struct with gorm serializer", embedCases{}, "GormCodec", "", false},
		{"anonymous with orm prefix", anonOrmPrefix{}, "", "ap_", true},
		{"anonymous with orm embeddedprefix", anonOrmEmbPrefix{}, "", "ae_", true},
		{"anonymous with gorm embeddedPrefix", anonGormPrefix{}, "", "ag_", true},
		{"anonymous orm skip", anonOrmSkip{}, "", "", false},
		{"anonymous db skip", anonDBSkip{}, "", "", false},
		{"anonymous gorm skip", anonGormSkip{}, "", "", false},
		{"anonymous gorm skip all", anonGormSkipAll{}, "", "", false},
		{"anonymous with codec", anonCodec{}, "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			prefix, emb := EmbeddedInfo(fieldOf(t, c.model, c.field))
			if prefix != c.wantPrefix || emb != c.wantEmb {
				t.Fatalf("EmbeddedInfo = (%q, %v), want (%q, %v)", prefix, emb, c.wantPrefix, c.wantEmb)
			}
		})
	}
}

func planColumns(t reflect.Type) []string {
	p := buildPlan(t)
	out := make([]string, len(p.fields))
	for i, f := range p.fields {
		out[i] = f.db
	}
	return out
}

func TestPlanEmbeds(t *testing.T) {
	cases := []struct {
		model any
		want  []string
	}{
		{anonOrmPrefix{}, []string{"ap_line", "ap_city"}},
		{anonOrmEmbPrefix{}, []string{"ae_line", "ae_city"}},
		{anonGormPrefix{}, []string{"ag_line", "ag_city"}},
		{anonOrmSkip{}, []string{}},
		{anonDBSkip{}, []string{}},
		{anonGormSkip{}, []string{}},
		{anonGormSkipAll{}, []string{}},
		{anonCodec{}, []string{"inner"}},
	}
	for _, c := range cases {
		t.Run(reflect.TypeOf(c.model).Name(), func(t *testing.T) {
			if got := planColumns(reflect.TypeOf(c.model)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("columns = %v, want %v", got, c.want)
			}
		})
	}
}

type codecShapes struct {
	ID       int64
	Struct   TagInner   `orm:"struct_col,codec:json"`
	Ptr      *TagInner  `orm:"ptr_col,codec:json"`
	Slice    []TagInner `orm:"slice_col,codec:json"`
	GormS    TagInner   `gorm:"column:gorm_struct;serializer:json"`
	GormP    *TagInner  `gorm:"column:gorm_ptr;serializer:json"`
	GormL    []TagInner `gorm:"column:gorm_slice;serializer:json"`
	DBCodec  []TagInner `db:"db_slice,codec:json"`
	Relation []TagInner // no codec: an association, not a column
	Owner    *TagInner  `orm:"fk:owner_id"`
	Skipped  []TagInner `orm:"-"`
	GormSkip *TagInner  `gorm:"-"`
	When     time.Time  // a struct type that is a scalar
	Null     sql.NullInt64
}

func TestPlanCodecFieldsAreColumns(t *testing.T) {
	want := []string{"id", "struct_col", "ptr_col", "slice_col", "gorm_struct", "gorm_ptr", "gorm_slice", "db_slice", "when", "null"}
	if got := planColumns(reflect.TypeFor[codecShapes]()); !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
}

func TestIsRelationField(t *testing.T) {
	rt := reflect.TypeFor[codecShapes]()
	for name, want := range map[string]bool{
		"Struct": false, "Ptr": false, "Slice": false, "GormS": false, "GormP": false, "GormL": false, "DBCodec": false,
		"Relation": true, "Owner": true, "Skipped": false, "GormSkip": false, "When": false, "Null": false, "ID": false,
	} {
		sf, _ := rt.FieldByName(name)
		if got := IsRelationField(sf); got != want {
			t.Errorf("IsRelationField(%s) = %v, want %v", name, got, want)
		}
	}
}

type gormSkips struct {
	ID       int64
	MigOnly  string `gorm:"-:migration"`
	MigOnly2 string `gorm:"column:mig_col;-:migration"`
	All      string `gorm:"-:all"`
	Bare     string `gorm:"-"`
	Unknown  string `gorm:"-:read"` // a value GORM doesn't define leaves the field alone
	Empty    string `gorm:"-:"`     // so does an empty value
	EmptyCol string `gorm:"column:empty_col;-:"`
}

func TestGormMigrationOnlySkipIsAColumn(t *testing.T) {
	want := []string{"id", "mig_only", "mig_col", "unknown", "empty", "empty_col"}
	if got := planColumns(reflect.TypeFor[gormSkips]()); !reflect.DeepEqual(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
}

type myID int64

func TestGoTypeNameGenericNull(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[sql.Null[int64]](), "int64"},
		{reflect.TypeFor[sql.Null[int32]](), "int32"},
		{reflect.TypeFor[sql.Null[string]](), "string"},
		{reflect.TypeFor[sql.Null[time.Time]](), "time.Time"},
		{reflect.TypeFor[sql.Null[float64]](), "float64"},
		{reflect.TypeFor[sql.Null[bool]](), "bool"},
		{reflect.TypeFor[sql.Null[[]byte]](), "[]byte"},
		{reflect.TypeFor[*sql.Null[int64]](), "int64"},
		{reflect.TypeFor[sql.Null[myID]](), "int64"},
		{reflect.TypeFor[sql.NullInt64](), "int64"},
		{reflect.TypeFor[sql.NullByte](), "int64"},
	}
	for _, c := range cases {
		if got := GoTypeName(c.typ); got != c.want {
			t.Errorf("GoTypeName(%v) = %q, want %q", c.typ, got, c.want)
		}
	}
}

type unregisteredCodec struct {
	ID   int64
	Data []string `db:"data,codec:no-such-codec"`
}

// TestUnregisteredCodecError: a field naming an unregistered codec fails on
// encode with the column and the codec named once, under one prefix, and on
// decode under the same prefix.
func TestUnregisteredCodecError(t *testing.T) {
	_, err := EncodeValues(nil, &unregisteredCodec{}, []string{"data"})
	want := `liteorm: encode column "data": codec "no-such-codec" is not registered (register it during init, before first use)`
	if err == nil || err.Error() != want {
		t.Errorf("EncodeValues = %v, want %q", err, want)
	}
	if err := codecFor("no-such-codec").Decode(nil, new([]string)); err == nil || err.Error() != `liteorm: decode: codec "no-such-codec" is not registered (register it during init, before first use)` {
		t.Errorf("Decode = %v, want the unregistered-codec error under the liteorm prefix", err)
	}
}

// TestGormIgnoreBareAndEmpty: a bare gorm ignore key reads as the value -, as
// GORM reads it, and skips the field; an ignore key with an empty value is one
// GORM doesn't define and leaves the field alone, a key included.
func TestGormIgnoreBareAndEmpty(t *testing.T) {
	if got := ParseOptions(SplitGormTag("-;-:")); len(got) != 2 ||
		got[0] != (Option{Key: OptIgnore, Raw: "-", Value: "-"}) ||
		got[1] != (Option{Key: OptIgnore, Raw: "-", Value: "", HasValue: true}) {
		t.Errorf("ParseOptions = %+v", got)
	}
	if got := ParseOptions(SplitGormTag("-")); got[0].String() != "-" {
		t.Errorf("bare - renders as %q", got[0].String())
	}
	type model struct {
		ID   int64
		Code string `gorm:"primaryKey;-:"`
		Skip string `gorm:"primaryKey;-"`
	}
	mt := reflect.TypeFor[model]()
	for name, wantPK := range map[string]bool{"ID": false, "Code": true} {
		sf, _ := mt.FieldByName(name)
		ci, err := ResolveModelColumn(mt, sf, "")
		if err != nil || ci.Skip || ci.PK != wantPK {
			t.Errorf("%s: %+v, %v; want a column with PK %v", name, ci, err, wantPK)
		}
	}
	sf, _ := mt.FieldByName("Skip")
	if ci, _ := ResolveColumn(sf); !ci.Skip {
		t.Errorf("Skip: %+v, want skipped", ci)
	}
}

// lateCodecRuns numbers the runs of TestCodecRegisteredAfterFirstUse, whose codec
// stays registered for the life of the process.
var lateCodecRuns atomic.Int64

// TestCodecRegisteredAfterFirstUse: a codec registered after its model's plan
// was first built is used from then on, so an init-order slip fails only the
// calls made before the registration. Each run has a codec name of its own, and
// so a model type of its own.
func TestCodecRegisteredAfterFirstUse(t *testing.T) {
	name := fmt.Sprintf("scan-late-codec-%d", lateCodecRuns.Add(1))
	model := reflect.StructOf([]reflect.StructField{
		{Name: "Data", Type: reflect.TypeFor[[]string](), Tag: reflect.StructTag(`db:"data,codec:` + name + `"`)},
	})
	read := func() (reflect.Value, error) {
		return AllReflect(&valueRows{cols: []string{"data"}, vals: [][]any{{`["a"]`}}}, model, Mode{})
	}
	write := func() (any, error) { return planForType(model).fields[0].codec.Encode([]string{"a"}) }

	if _, err := write(); err == nil {
		t.Fatal("encode before registration: no error")
	}
	if _, err := read(); err == nil {
		t.Fatal("read before registration: no error")
	}
	jsonCodec, _ := codec.Get("json")
	codec.Register(name, jsonCodec)
	if got, err := write(); err != nil || got != `["a"]` {
		t.Errorf("encoded = %#v, %v; want the JSON text", got, err)
	}
	got, err := read()
	if err != nil || got.Len() != 1 || !reflect.DeepEqual(got.Index(0).Field(0).Interface(), []string{"a"}) {
		t.Errorf("read = %v, %v; want one row holding [a]", got, err)
	}
}
