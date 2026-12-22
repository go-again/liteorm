package mysql

import (
	"errors"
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

// A failed capability probe falls back to the variant without functional
// indexes instead of failing Open.
func TestProbeDialectFallsBack(t *testing.T) {
	refused := errors.New("SELECT command denied")
	d, err := probeDialect(func(...any) error { return refused })
	if !errors.Is(err, refused) || d != sqlgen.MySQLWithoutFunctionalIndexes {
		t.Errorf("probeDialect after a failed probe = %v, %v; want the variant without functional indexes and the error", d, err)
	}
	d, err = probeDialect(func(dest ...any) error {
		*dest[0].(*int), *dest[1].(*string) = 1, "8.0.36"
		return nil
	})
	if err != nil || d != sqlgen.MySQL {
		t.Errorf("probeDialect on MySQL 8.0.36 = %v, %v; want sqlgen.MySQL", d, err)
	}
}

func TestParseDSNForcesClientFoundRowsAndParseTime(t *testing.T) {
	for _, dsn := range []string{
		"root:pw@tcp(localhost:3306)/app",
		"root:pw@tcp(localhost:3306)/app?clientFoundRows=false",
		"root:pw@tcp(localhost:3306)/app?parseTime=false",
		"root:pw@tcp(localhost:3306)/app?parseTime=true&clientFoundRows=true",
	} {
		cfg, err := parseDSN(dsn)
		if err != nil {
			t.Fatalf("parseDSN(%q): %v", dsn, err)
		}
		if !cfg.ClientFoundRows {
			t.Errorf("parseDSN(%q): ClientFoundRows = false, want true", dsn)
		}
		if !cfg.ParseTime {
			t.Errorf("parseDSN(%q): ParseTime = false, want true", dsn)
		}
	}
	if _, err := parseDSN("root:pw@tcp(localhost:3306)/app?parseTime=maybe"); err == nil {
		t.Error("parseDSN of a malformed DSN succeeded, want an error")
	}
}
