package scan

import (
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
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
		goType  string
		sqlType string
	}{
		"id":       {"int64", ""},
		"name":     {"string", ""},
		"data":     {"[]byte", ""},
		"meta":     {"string", ""}, // json stores text
		"tags":     {"[]byte", ""}, // gob stores bytes
		"seen":     {"int64", ""},  // unixtime stores an integer
		"ref":      {"string", "uniqueidentifier"},
		"gorm_ref": {"string", "UNIQUEIDENTIFIER"},
		"blob":     {"[]byte", "varbinary(512)"},
	} {
		goType, sqlType, ok := StorageType[storageModel](sqlgen.SQLite, col)
		if !ok {
			t.Errorf("StorageType(%q): no such column", col)
			continue
		}
		if goType != want.goType || sqlType != want.sqlType {
			t.Errorf("StorageType(%q) = %q, %q; want %q, %q", col, goType, sqlType, want.goType, want.sqlType)
		}
	}
	if _, _, ok := StorageType[storageModel](sqlgen.SQLite, "missing"); ok {
		t.Error("StorageType of a missing column reported ok")
	}
}
