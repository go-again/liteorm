package mysql

import (
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestDialectFor(t *testing.T) {
	cases := []struct {
		hasExpression bool
		version       string
		functional    bool
	}{
		{true, "8.0.36", true},
		{false, "8.0.12", false},
		{false, "5.7.44-log", false},
		{false, "10.11.6-MariaDB-0+deb12u1", false},
		{true, "11.4.2-MariaDB", false}, // MariaDB has no functional key parts either way
	}
	for _, c := range cases {
		d := dialectFor(c.hasExpression, c.version)
		if got := d.Features().Has(dialect.FeatFunctionalIndex); got != c.functional {
			t.Errorf("dialectFor(%v, %q): functional indexes = %v, want %v", c.hasExpression, c.version, got, c.functional)
		}
		if d.Name() != "mysql" {
			t.Errorf("dialectFor(%v, %q).Name() = %q", c.hasExpression, c.version, d.Name())
		}
	}
	if dialectFor(true, "8.0.36") != sqlgen.MySQL {
		t.Error("a modern MySQL server should get the default MySQL dialect")
	}
}
