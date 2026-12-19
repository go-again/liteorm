package scan

import (
	"reflect"
	"testing"
	"time"
)

type storageModel struct {
	ID      int64
	Name    string
	Data    []byte
	Meta    map[string]any `orm:"meta,codec:json"`
	Tags    []string       `orm:"tags,codec:gob"`
	Seen    time.Time      `orm:"seen,codec:unixtime"`
	Ref     string         `orm:"ref,type:uniqueidentifier"`
	GormRef string         `gorm:"column:gorm_ref;type:UNIQUEIDENTIFIER"`
	Blob    []string       `orm:"blob,codec:gob,type:varbinary(512)"`
}

func TestStorageType(t *testing.T) {
	for col, want := range map[string]struct {
		goType  reflect.Type
		sqlType string
	}{
		"id":       {reflect.TypeFor[int64](), ""},
		"name":     {reflect.TypeFor[string](), ""},
		"data":     {reflect.TypeFor[[]byte](), ""},
		"meta":     {reflect.TypeFor[string](), ""}, // json stores text
		"tags":     {reflect.TypeFor[[]byte](), ""}, // gob stores bytes
		"seen":     {reflect.TypeFor[int64](), ""},  // unixtime stores an integer
		"ref":      {reflect.TypeFor[string](), "uniqueidentifier"},
		"gorm_ref": {reflect.TypeFor[string](), "UNIQUEIDENTIFIER"},
		"blob":     {reflect.TypeFor[[]byte](), "varbinary(512)"},
	} {
		goType, sqlType, ok := StorageType[storageModel](col)
		if !ok {
			t.Errorf("StorageType(%q): no such column", col)
			continue
		}
		if goType != want.goType || sqlType != want.sqlType {
			t.Errorf("StorageType(%q) = %v, %q; want %v, %q", col, goType, sqlType, want.goType, want.sqlType)
		}
	}
	if _, _, ok := StorageType[storageModel]("missing"); ok {
		t.Error("StorageType of a missing column reported ok")
	}
}
