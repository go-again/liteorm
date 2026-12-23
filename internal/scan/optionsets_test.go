package scan

import (
	"slices"
	"testing"
)

// TestOptionSetsCoverEveryOption: every orm tag option either marks a column,
// marks an association, or is one that says neither.
func TestOptionSetsCoverEveryOption(t *testing.T) {
	neither := []OptKey{OptEmbedded, OptEmbeddedPrefix, OptReadOnly, OptWriteOnly, OptReadPerm, OptWritePerm, OptNoMigrate}
	for k := range knownOptions {
		n := 0
		for _, in := range []bool{columnOnlyOptions[k], relationOptions[k], slices.Contains(neither, k)} {
			if in {
				n++
			}
		}
		if n != 1 {
			t.Errorf("option %q is in %d of the sets, want 1", k, n)
		}
	}
	for _, set := range []map[OptKey]bool{columnOnlyOptions, relationOptions} {
		for k := range set {
			if !knownOptions[k] {
				t.Errorf("option %q is unknown", k)
			}
		}
	}
}
