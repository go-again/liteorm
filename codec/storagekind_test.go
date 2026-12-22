package codec_test

import (
	"testing"

	"liteorm.org/codec"
)

func TestStorageKindString(t *testing.T) {
	for v, want := range map[codec.StorageKind]string{
		codec.StoreText:    "text",
		codec.StoreBlob:    "blob",
		codec.StoreInteger: "integer",
		3:                  "StorageKind(3)",
		-1:                 "StorageKind(-1)",
	} {
		if got := v.String(); got != want {
			t.Errorf("StorageKind(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}
