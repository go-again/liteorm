package dialect_test

import (
	"testing"

	"liteorm.org/dialect"
)

func TestLockModeString(t *testing.T) {
	for v, want := range map[dialect.LockMode]string{
		dialect.LockBlockWriters: "block-writers",
		dialect.LockBlockAll:     "block-all",
		2:                        "LockMode(2)",
		-1:                       "LockMode(-1)",
	} {
		if got := v.String(); got != want {
			t.Errorf("LockMode(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}
