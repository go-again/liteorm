package scan

import (
	"reflect"
	"slices"
	"testing"
)

type pkKeyed struct {
	Tenant int64  `db:"tenant,pk"`
	Code   string `db:"code,pk"`
	Name   string
}

type pkKeyless struct {
	Name string
}

func TestRequirePK(t *testing.T) {
	pks, err := RequirePK(reflect.TypeFor[pkKeyed](), "Get")
	if err != nil || !slices.Equal(pks, []string{"tenant", "code"}) {
		t.Errorf("RequirePK = %v, %v; want [tenant code]", pks, err)
	}
	_, err = RequirePK(reflect.TypeFor[pkKeyless](), "Delete")
	if want := "Delete: type scan.pkKeyless has no primary key"; err == nil || err.Error() != want {
		t.Errorf("RequirePK on a keyless type = %v, want %q", err, want)
	}
}
