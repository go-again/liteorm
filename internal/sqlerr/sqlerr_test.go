package sqlerr

import (
	"errors"
	"testing"
)

type driverErr struct{ code int }

func (e *driverErr) Error() string { return "driver failure" }

func TestClassify(t *testing.T) {
	sentinel := errors.New("liteorm: sentinel")
	table := map[int]error{7: sentinel}
	drv := &driverErr{code: 7}

	got := Classify(table, 7, drv)
	if !errors.Is(got, sentinel) {
		t.Fatalf("Classify(7) = %v, want errors.Is sentinel", got)
	}
	var back *driverErr
	if !errors.As(got, &back) || back != drv {
		t.Fatal("the driver error must stay reachable through errors.As")
	}
	if want := "liteorm: sentinel: driver failure"; got.Error() != want {
		t.Fatalf("message = %q, want %q", got.Error(), want)
	}
	if got := Classify(table, 8, drv); got != drv {
		t.Fatalf("an unmapped code must return err unchanged, got %v", got)
	}
}
