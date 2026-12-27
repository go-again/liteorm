package codec_test

import (
	"testing"

	"liteorm.org/codec"
)

func TestStorageKindString(t *testing.T) {
	for v, want := range map[codec.StorageKind]string{
		codec.StorageText:    "text",
		codec.StorageBlob:    "blob",
		codec.StorageInteger: "integer",
		3:                    "StorageKind(3)",
		-1:                   "StorageKind(-1)",
	} {
		if got := v.String(); got != want {
			t.Errorf("StorageKind(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}
