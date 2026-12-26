package orm

import (
	"strings"
	"testing"
	"time"

	"liteorm.org/codec"
)

type unixInt struct {
	ID   int64
	Seen int64 `gorm:"serializer:unixtime;type:datetime"`
}

type unixUintPtr struct {
	ID   int64
	Seen *uint32 `orm:"seen,codec:unixtime"`
}

type unixTimes struct {
	ID   int64
	Seen time.Time  `gorm:"serializer:unixtime"`
	Last *time.Time `orm:"last,codec:unixtime"`
}

type unixOwn struct {
	ID   int64
	Seen int64 `gorm:"serializer:own_unixtime"`
}

// TestUnixTimeOnInteger: the unixtime codec writes no integer field, and the schema says so
// before a statement does.
func TestUnixTimeOnInteger(t *testing.T) {
	for name, schema := range map[string]func() (*Schema, error){"int64": SchemaOf[unixInt], "*uint32": SchemaOf[unixUintPtr]} {
		_, err := schema()
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		for _, want := range []string{".Seen:", "the field is " + name, "make it a time.Time"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %q lacks %q", name, err, want)
			}
		}
	}
	if _, err := SchemaOf[unixTimes](); err != nil {
		t.Errorf("time.Time fields: %v", err)
	}
	codec.Register("own_unixtime", codec.Func(func(v int64) (int64, error) { return v, nil }, func(v int64) (int64, error) { return v, nil }))
	if _, err := SchemaOf[unixOwn](); err != nil {
		t.Errorf("a codec of the program's own: %v", err)
	}
}
