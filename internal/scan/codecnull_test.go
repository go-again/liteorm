package scan

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type codecNulls struct {
	Point   wallClock      `orm:"point,codec:json"`
	Count   int            `orm:"count,codec:json"`
	Pair    [2]int         `orm:"pair,codec:gob"`
	Seen    time.Time      `orm:"seen_at,codec:unixtime"`
	Late    wallClock      `orm:"late,codec:registered-later"`
	Ptr     *wallClock     `orm:"ptr,codec:json"`
	SeenPtr *time.Time     `orm:"seen_ptr,codec:unixtime"`
	Attrs   map[string]any `orm:"attrs,codec:json"`
	Tags    []string       `orm:"tags,codec:gob"`
	Any     any            `orm:"any,codec:json"`
	Wrapped sql.NullString `orm:"wrapped,codec:json"`
}

// TestNullIntoCodecField: NULL into a field with a codec is an error naming the
// column and the field when the field's type cannot hold it, and clears a field
// that can.
func TestNullIntoCodecField(t *testing.T) {
	null := func(col string) *valueRows { return &valueRows{cols: []string{col}, vals: [][]any{{nil}}} }
	for col, field := range map[string]string{"point": "Point", "count": "Count", "pair": "Pair", "seen_at": "Seen", "late": "Late"} {
		_, allErr := All[codecNulls](null(col), Mode{})
		_, reflectErr := AllReflect(null(col), reflect.TypeFor[codecNulls](), Mode{})
		for name, err := range map[string]error{"All": allErr, "AllReflect": reflectErr} {
			if err == nil || !strings.Contains(err.Error(), "NULL") || !strings.Contains(err.Error(), `"`+col+`"`) || !strings.Contains(err.Error(), "field "+field+",") {
				t.Errorf("%s of NULL into %s: %v; want an error naming NULL, the column and the field", name, field, err)
			}
		}
	}
	for _, col := range []string{"ptr", "seen_ptr", "attrs", "tags", "any", "wrapped"} {
		v := codecNulls{
			Ptr: &wallClock{Hour: 1}, SeenPtr: &time.Time{}, Attrs: map[string]any{"a": 1}, Tags: []string{"a"}, Any: 1,
			Wrapped: sql.NullString{String: "a", Valid: true},
		}
		rows := null(col)
		rows.Next()
		if err := Into(rows, reflect.ValueOf(&v).Elem()); err != nil {
			t.Errorf("NULL into %s: %v", col, err)
			continue
		}
		p := planFor[codecNulls]()
		if fv := reflect.ValueOf(v).FieldByIndex(p.fields[p.byDB[col]].index); !fv.IsZero() {
			t.Errorf("NULL into %s left %v", col, fv)
		}
	}
}

// orElse reads NULL as a value of its own, or fails.
type orElse struct {
	val wallClock
	err error
}

func (orElse) Encode(any) (any, error) { return nil, nil }
func (orElse) Decode(any, any) error   { return errors.New("Decode called for NULL") }
func (c orElse) DecodeNull(dst any) error {
	if p, ok := dst.(*wallClock); ok {
		*p = c.val
	}
	return c.err
}
