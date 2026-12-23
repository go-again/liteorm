package mysql

import (
	"errors"
	"strings"
	"testing"

	mysqldriver "github.com/go-sql-driver/mysql"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func answer(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }

func refuse(err error) func() (bool, error) { return func() (bool, error) { return false, err } }

// servers are the answers of the servers the package supports.
var servers = map[string]probes{
	"MySQL 8.0.13+": {functionalIndexes: answer(true), forShare: refuse(errNotAsked), jsonType: refuse(errNotAsked), mariaDBComments: refuse(errNotAsked), sqlDefaults: refuse(errNotAsked)},
	"MySQL 8.0.12":  {functionalIndexes: answer(false), forShare: answer(true), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false)},
	"MySQL 5.7":     {functionalIndexes: answer(false), forShare: answer(false), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false)},
	"MariaDB":       {functionalIndexes: answer(false), forShare: answer(false), jsonType: answer(false), mariaDBComments: answer(true), sqlDefaults: answer(true)},
}

var errNotAsked = errors.New("a server with functional indexes needs no further probe")

// Each server gets a dialect with the features it has: the spelling of a shared
// lock, functional indexes, whether json and longtext are one column type, whether
// /*M! … */ is SQL, and how the catalog reports a default.
func TestProbeDialect(t *testing.T) {
	want := map[string]struct{ functional, shareMode, jsonIsText, mariaDB bool }{
		"MySQL 8.0.13+": {functional: true},
		"MySQL 8.0.12":  {},
		"MySQL 5.7":     {shareMode: true},
		"MariaDB":       {shareMode: true, jsonIsText: true, mariaDB: true},
	}
	for name, p := range servers {
		d, err := probeDialect(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		f, w := d.Features(), want[name]
		if got := f.Has(dialect.FeatFunctionalIndex); got != w.functional {
			t.Errorf("%s: functional indexes = %v, want %v", name, got, w.functional)
		}
		if got := f.Has(dialect.FeatLockInShareMode); got != w.shareMode {
			t.Errorf("%s: LOCK IN SHARE MODE = %v, want %v", name, got, w.shareMode)
		}
		if got := f.Has(dialect.FeatMariaDBExecutableComment); got != w.mariaDB {
			t.Errorf("%s: runs /*M! */ comments = %v, want %v", name, got, w.mariaDB)
		}
		if got := strings.Contains(d.(dialect.ColumnIntrospector).ColumnsFullQuery("t"), "REPLACE("); got != w.mariaDB {
			t.Errorf("%s: decodes column defaults = %v, want %v", name, got, w.mariaDB)
		}
		c := d.(dialect.ColumnTypeCanonicalizer)
		json, _ := c.CanonicalColumnType("json")
		text, _ := c.CanonicalColumnType("longtext")
		if got := json == text; got != w.jsonIsText {
			t.Errorf("%s: json is longtext = %v, want %v", name, got, w.jsonIsText)
		}
		if d.Name() != "mysql" {
			t.Errorf("%s: Name() = %q", name, d.Name())
		}
	}
	if d, _ := probeDialect(servers["MySQL 8.0.13+"]); d != sqlgen.MySQL {
		t.Error("a modern MySQL server should get the default MySQL dialect")
	}
}

// A failed probe leaves its feature out and is reported, without failing Open or
// keeping the other probes from being asked.
func TestProbeDialectFallsBack(t *testing.T) {
	refused := errors.New("SELECT command denied")
	d, err := probeDialect(probes{functionalIndexes: refuse(refused), forShare: answer(true), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false)})
	if !errors.Is(err, refused) || d != sqlgen.MySQLWithoutFunctionalIndexes {
		t.Errorf("after a failed functional-index probe = %+v, %v; want the variant without functional indexes and the error", d, err)
	}
	d, err = probeDialect(probes{functionalIndexes: answer(false), forShare: refuse(refused), jsonType: refuse(refused), mariaDBComments: refuse(refused), sqlDefaults: refuse(refused)})
	if !errors.Is(err, refused) || d != sqlgen.MySQLFor(sqlgen.MySQLServer{NoFunctionalIndexes: true, NoForShare: true, NoJSONType: true}) {
		t.Errorf("after failed lock and JSON probes = %+v, %v; want a dialect without either and the error", d, err)
	}
}

// Only the server error a probe expects says that the feature is missing.
func TestLacks(t *testing.T) {
	down := errors.New("connection refused")
	denied := &mysqldriver.MySQLError{Number: 1142}
	for _, c := range []struct{ err, want error }{{&mysqldriver.MySQLError{Number: erParseError}, nil}, {denied, denied}, {down, down}} {
		if ok, err := lacks(c.err, erParseError); ok || !errors.Is(err, c.want) {
			t.Errorf("lacks(%v) = %v, %v; want false, %v", c.err, ok, err, c.want)
		}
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
