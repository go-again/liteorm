package scan

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type csvList []string

func (csvList) Value() (driver.Value, error) { return "", nil }

type scanSet map[string]bool

func (*scanSet) Scan(any) error { return nil }

type unstorableChild struct{ ID int64 }

// TestUnstorableFields: a slice or map field is a column only through a codec or
// its own Scanner or Valuer. Bytes are storable, a slice of structs is an
// association, and a skipped field is neither.
func TestUnstorableFields(t *testing.T) {
	type model struct {
		ID       int64
		Strings  []string
		Named    []time.Duration `orm:"named,notnull"`
		Typed    []string        `orm:"typed,type:text[]"`
		Times    []time.Time
		Nested   [][]byte
		Map      map[string]int `gorm:"column:m"`
		PtrSlice *[]string      `db:"ptr_slice"`
		PtrMap   *map[string]any

		Bytes    []byte
		RawJSON  json.RawMessage
		PtrBytes *[]byte
		Valuer   csvList
		Scanner  scanSet
		PtrScan  *scanSet
		Codec    []string       `orm:"codec,codec:json"`
		GormCod  map[string]any `gorm:"serializer:json"`
		Skipped  []string       `orm:"-"`
		GormSkip map[string]int `gorm:"-"`
		Children []unstorableChild
		PtrKids  []*unstorableChild
		KidSlice *[]unstorableChild
	}
	refused := map[string]bool{"Strings": true, "Named": true, "Typed": true, "Times": true, "Nested": true, "Map": true, "PtrSlice": true, "PtrMap": true}
	relations := map[string]bool{"Children": true, "PtrKids": true, "KidSlice": true}
	mt := reflect.TypeFor[model]()
	for sf := range mt.Fields() {
		if got := IsRelationField(sf); got != relations[sf.Name] {
			t.Errorf("%s: relation = %v", sf.Name, got)
		}
		if relations[sf.Name] {
			continue
		}
		_, err := ResolveModelColumn(mt, sf)
		ue, ok := errors.AsType[*UnstorableError](err)
		if ok != refused[sf.Name] || err != nil && !ok {
			t.Errorf("%s: err = %v, want refused %v", sf.Name, err, refused[sf.Name])
		}
		if ok && (ue.Field != sf.Name || !strings.Contains(err.Error(), "codec:json")) {
			t.Errorf("%s: %v, want it to name the field and codec:json", sf.Name, err)
		}
	}
}

// TestUnstorableFieldInResultType: a type with such a field cannot be written or
// used as a model, but it is a valid shape for a result, whose driver may scan
// the value itself.
func TestUnstorableFieldInResultType(t *testing.T) {
	type result struct {
		ID   int64
		Tags []string
	}
	if err := ModelError[result](nil); err == nil || !strings.Contains(err.Error(), "liteorm: model result: field Tags:") {
		t.Errorf("ModelError = %v, want it to name the model and the field", err)
	}
	if _, err := EncodeValues(nil, &result{}, []string{"id"}); err == nil {
		t.Error("EncodeValues of an unstorable model: no error")
	}
	rows := &valueRows{cols: []string{"id", "tags"}, vals: [][]any{{int64(1), []string{"a", "b"}}}}
	got, err := All[result](rows)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], result{ID: 1, Tags: []string{"a", "b"}}) {
		t.Errorf("All = %+v, %v; want the row the driver scanned", got, err)
	}
}

// TestNativeArrayFields: only a slice is stored as it is by a backend with
// native array columns; a map is not, through a pointer or otherwise.
func TestNativeArrayFields(t *testing.T) {
	for typ, want := range map[reflect.Type]bool{
		reflect.TypeFor[[]string]():        true,
		reflect.TypeFor[*[]int64]():        true,
		reflect.TypeFor[[][]int32]():       true,
		reflect.TypeFor[map[string]int]():  false,
		reflect.TypeFor[*map[string]any](): false,
	} {
		if got := (&UnstorableError{Field: "F", Type: typ}).NativeArray(); got != want {
			t.Errorf("%v: NativeArray = %v, want %v", typ, got, want)
		}
	}
}
