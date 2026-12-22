package gen

import "testing"

func TestTypePolicyString(t *testing.T) {
	for v, want := range map[TypePolicy]string{
		CoarseTypes:  "coarse",
		PreciseTypes: "precise",
		2:            "TypePolicy(2)",
	} {
		if got := v.String(); got != want {
			t.Errorf("TypePolicy(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}
