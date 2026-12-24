package scan

import (
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"liteorm.org/codec"
)

type nullDecoded struct {
	Noon wallClock `orm:"noon,codec:null-noon"`
	Bad  wallClock `orm:"bad,codec:null-error"`
}

// TestNullDecoder: a codec that is a codec.NullDecoder reads NULL itself, and its
// fields hold NULL.
func TestNullDecoder(t *testing.T) {
	noon, failed := wallClock{Hour: 12}, errors.New("no NULL here")
	codec.Register("null-noon", orElse{val: noon})
	codec.Register("null-error", orElse{err: failed})
	read := func(col string) (nullDecoded, error) {
		got, err := All[nullDecoded](&valueRows{cols: []string{col}, vals: [][]any{{nil}}}, CheckNone)
		if err != nil {
			return nullDecoded{}, err
		}
		return got[0], nil
	}
	if got, err := read("noon"); err != nil || got.Noon != noon {
		t.Errorf("NULL = %+v, %v; want %+v", got.Noon, err, noon)
	}
	if _, err := read("bad"); !errors.Is(err, failed) {
		t.Errorf("err = %v, want the codec's", err)
	}
	if !HoldsNull[nullDecoded]("noon") || !TakesNull[nullDecoded]("noon") {
		t.Error("the field of a NullDecoder does not hold NULL")
	}
}

// lateNullRuns numbers the runs of TestNullDecoderRegisteredAfterFirstUse, whose
// codec stays registered for the life of the process.
var lateNullRuns atomic.Int64

// TestNullDecoderRegisteredAfterFirstUse: a codec.NullDecoder registered after its
// model was first used reads NULL from then on. Each run has a codec name, and so
// a model type, of its own.
func TestNullDecoderRegisteredAfterFirstUse(t *testing.T) {
	name := fmt.Sprintf("null-late-%d", lateNullRuns.Add(1))
	model := reflect.StructOf([]reflect.StructField{
		{Name: "Open", Type: reflect.TypeFor[wallClock](), Tag: reflect.StructTag(`db:"open,codec:` + name + `"`)},
	})
	read := func() (reflect.Value, error) {
		return AllReflect(&valueRows{cols: []string{"open"}, vals: [][]any{{nil}}}, model, CheckNone)
	}
	if _, err := read(); err == nil {
		t.Error("NULL through an unregistered codec: no error")
	}
	if HoldsNullOf(model, "open") {
		t.Error("the field of an unregistered codec holds NULL")
	}
	noon := wallClock{Hour: 12}
	codec.Register(name, orElse{val: noon})
	if got, err := read(); err != nil || got.Len() != 1 || got.Index(0).Field(0).Interface() != noon {
		t.Errorf("NULL = %v, %v; want one row holding %+v", got, err, noon)
	}
	if !HoldsNullOf(model, "open") {
		t.Error("the field of a registered NullDecoder does not hold NULL")
	}
}
