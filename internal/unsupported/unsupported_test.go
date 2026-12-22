package unsupported

import (
	"errors"
	"testing"
)

func TestMark(t *testing.T) {
	base := errors.New("query: RETURNING is not supported by the mysql dialect")
	err := Mark(base)
	if err.Error() != base.Error() {
		t.Errorf("Error() = %q, want %q", err, base)
	}
	for _, target := range []error{base, Err, errors.ErrUnsupported} {
		if !errors.Is(err, target) {
			t.Errorf("errors.Is(err, %q) = false, want true", target)
		}
	}
}
