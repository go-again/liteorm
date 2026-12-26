package scan

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

type csvList []string

func (csvList) Value() (driver.Value, error) { return "", nil }

type scanSet map[string]bool

// valuedID is a fixed-size array that converts itself, as UUID types do.
type valuedID [16]byte

func (valuedID) Value() (driver.Value, error) { return "", nil }

type plainID [16]byte

func (*scanSet) Scan(any) error { return nil }

type unstorableChild struct{ ID int64 }

// TestUnstorableFields: a slice, array or map field is a column only through a
// codec or its own Scanner or Valuer. A byte slice is storable, a byte array is not, a slice of structs is an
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
		Array    [3]int
		ArrTyped [2]string `orm:"arr_typed,type:text[]"`
		ArrBytes [16]byte
		ArrNamed plainID
		PtrArray *[3]int

		Bytes    []byte
		RawJSON  json.RawMessage
		PtrBytes *[]byte
		Valuer   csvList
		Scanner  scanSet
		PtrScan  *scanSet
		ArrValue valuedID
		PtrValue *valuedID
		Codec    []string       `orm:"codec,codec:json"`
		ArrCodec [3]int         `orm:"arr_codec,codec:json"`
		ArrSkip  [3]int         `orm:"-"`
		GormCod  map[string]any `gorm:"serializer:json"`
		Skipped  []string       `orm:"-"`
		GormSkip map[string]int `gorm:"-"`
		Children []unstorableChild
		PtrKids  []*unstorableChild
		KidSlice *[]unstorableChild
	}
	refused := map[string]bool{"Strings": true, "Named": true, "Typed": true, "Times": true, "Nested": true, "Map": true, "PtrSlice": true, "PtrMap": true,
		"Array": true, "ArrTyped": true, "ArrBytes": true, "ArrNamed": true, "PtrArray": true}
	relations := map[string]bool{"Children": true, "PtrKids": true, "KidSlice": true}
	mt := reflect.TypeFor[model]()
	for sf := range mt.Fields() {
		if got := IsRelationField(sf); got != relations[sf.Name] {
			t.Errorf("%s: relation = %v", sf.Name, got)
		}
		if relations[sf.Name] {
			continue
		}
		_, err := ResolveModelColumn(mt, sf, "")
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
	got, err := All[result](rows, Mode{})
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], result{ID: 1, Tags: []string{"a", "b"}}) {
		t.Errorf("All = %+v, %v; want the row the driver scanned", got, err)
	}
}

// TestNativeArrayFields: a slice or a fixed-size array is stored as it is by a
// backend with native array columns; a map is not, through a pointer or otherwise.
func TestNativeArrayFields(t *testing.T) {
	for typ, want := range map[reflect.Type]bool{
		reflect.TypeFor[[]string]():        true,
		reflect.TypeFor[*[]int64]():        true,
		reflect.TypeFor[[][]int32]():       true,
		reflect.TypeFor[[3]int]():          true,
		reflect.TypeFor[*[2]string]():      true,
		reflect.TypeFor[[16]byte]():        true,
		reflect.TypeFor[map[string]int]():  false,
		reflect.TypeFor[*map[string]any](): false,
	} {
		ue := &UnstorableError{Field: "F", Type: typ}
		if got := ue.SomeBackend(); got != want {
			t.Errorf("%v: SomeBackend = %v, want %v", typ, got, want)
		}
		if got := ue.StoredOn(sqlgen.Postgres); got != want {
			t.Errorf("%v: StoredOn(Postgres) = %v, want %v", typ, got, want)
		}
		if ue.StoredOn(sqlgen.SQLite) || ue.StoredOn(nil) {
			t.Errorf("%v: stored without native arrays", typ)
		}
	}
}
