package scan

import (
	"math"
	"reflect"
	"testing"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

// TestMarkArgs_Unsigned: a number a signed column can't hold is marked on MySQL alone, and
// for a field that declares its column BIGINT UNSIGNED alone.
func TestMarkArgs_Unsigned(t *testing.T) {
	type row struct {
		ID     uint64 `orm:"id,pk,type:bigint unsigned"`
		Plain  uint64 `orm:"plain"`
		Signed uint64 `orm:"signed,type:bigint"`
		Text   string `orm:"text,type:varchar(20)"`
		Bytes  []byte `orm:"bytes"`
	}
	const big = uint64(math.MaxUint64)
	mark := typedarg.Arg{Kind: typedarg.Unsigned, V: big}
	cols, v := []string{"id", "plain", "signed", "text", "bytes"}, row{big, big, big, "x", nil}
	got, err := EncodeValues(sqlgen.MySQL, &v, cols)
	if want := []any{mark, big, big, "x", []byte(nil)}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("MySQL gets %#v, %v; want %#v", got, err, want)
	}
	if got, err = EncodeValues(sqlgen.Postgres, &v, cols); err != nil || got[0] != any(big) {
		t.Errorf("Postgres gets %#v, %v; want no mark", got, err)
	}
	if got := MarkArgsOf(sqlgen.MySQL, reflect.TypeFor[row](), "id", []any{uint64(1), big}); !reflect.DeepEqual(got, []any{uint64(1), mark}) {
		t.Errorf("the keys are %#v", got)
	}
}
