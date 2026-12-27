package mysql

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func answer(v bool) func() (bool, error) { return func() (bool, error) { return v, nil } }

func refuse(err error) func() (bool, error) { return func() (bool, error) { return false, err } }

// servers are the answers of the servers the package supports.
var servers = map[string]probes{
	"MySQL 8.0.13+": {functionalIndexes: answer(true), noBackslashEscapes: answer(false), md5: answer(true), forShare: refuse(errNotAsked), jsonType: refuse(errNotAsked), mariaDBComments: refuse(errNotAsked), sqlDefaults: refuse(errNotAsked), skipLocked: refuse(errNotAsked), descendingIndexes: refuse(errNotAsked), fullBinaryDefaults: refuse(errNotAsked)},
	"MySQL 8.0.12":  {functionalIndexes: answer(false), noBackslashEscapes: answer(false), md5: answer(true), forShare: answer(true), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false), skipLocked: answer(true), descendingIndexes: refuse(errNotAsked), fullBinaryDefaults: refuse(errNotAsked)},
	"MySQL 5.7":     {functionalIndexes: answer(false), noBackslashEscapes: answer(false), md5: answer(true), forShare: answer(false), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false), skipLocked: answer(false), descendingIndexes: answer(false), fullBinaryDefaults: refuse(errNotAsked)},
	"MariaDB":       {functionalIndexes: answer(false), noBackslashEscapes: answer(false), md5: answer(true), forShare: answer(false), jsonType: answer(false), mariaDBComments: answer(true), sqlDefaults: answer(true), skipLocked: answer(true), descendingIndexes: answer(true), fullBinaryDefaults: answer(true)},
	"MariaDB 10.5":  {functionalIndexes: answer(false), noBackslashEscapes: answer(false), md5: answer(true), forShare: answer(false), jsonType: answer(false), mariaDBComments: answer(true), sqlDefaults: answer(true), skipLocked: answer(false), descendingIndexes: answer(false), fullBinaryDefaults: answer(false)},
	// MD5 is in a component that is not installed by default.
	"MySQL 9.6+": {functionalIndexes: answer(true), noBackslashEscapes: answer(false), md5: answer(false), forShare: refuse(errNotAsked), jsonType: refuse(errNotAsked), mariaDBComments: refuse(errNotAsked), sqlDefaults: refuse(errNotAsked), skipLocked: refuse(errNotAsked), descendingIndexes: refuse(errNotAsked), fullBinaryDefaults: refuse(errNotAsked)},
	// A session whose sql_mode has NO_BACKSLASH_ESCAPES.
	"MySQL 8.0.13+ NO_BACKSLASH_ESCAPES": {functionalIndexes: answer(true), noBackslashEscapes: answer(true), md5: answer(true), forShare: refuse(errNotAsked), jsonType: refuse(errNotAsked), mariaDBComments: refuse(errNotAsked), sqlDefaults: refuse(errNotAsked), skipLocked: refuse(errNotAsked), descendingIndexes: refuse(errNotAsked), fullBinaryDefaults: refuse(errNotAsked)},
	"MariaDB NO_BACKSLASH_ESCAPES":       {functionalIndexes: answer(false), noBackslashEscapes: answer(true), md5: answer(true), forShare: answer(false), jsonType: answer(false), mariaDBComments: answer(true), sqlDefaults: answer(true), skipLocked: answer(true), descendingIndexes: answer(true), fullBinaryDefaults: answer(true)},
}

var errNotAsked = errors.New("an earlier answer settles this probe")

// Each server gets a dialect with the features it has: the spelling of a shared
// lock, functional indexes, whether json and longtext are one column type, whether
// /*M! … */ is SQL, how the catalog reports a default, SKIP LOCKED, descending
// index columns, whether a backslash escapes in a string literal, whether a binary
// string default is read from the table, and whether the names of locks use MD5.
func TestProbeDialect(t *testing.T) {
	want := map[string]struct{ functional, shareMode, jsonIsText, mariaDB, noSkip, noDesc, noBackslash, fullBinary, noMD5 bool }{
		"MySQL 8.0.13+":                      {functional: true},
		"MySQL 9.6+":                         {functional: true, noMD5: true},
		"MySQL 8.0.12":                       {},
		"MySQL 5.7":                          {shareMode: true, noSkip: true, noDesc: true},
		"MariaDB":                            {shareMode: true, jsonIsText: true, mariaDB: true, fullBinary: true},
		"MariaDB 10.5":                       {shareMode: true, jsonIsText: true, mariaDB: true, noSkip: true, noDesc: true},
		"MySQL 8.0.13+ NO_BACKSLASH_ESCAPES": {functional: true, noBackslash: true},
		"MariaDB NO_BACKSLASH_ESCAPES":       {shareMode: true, jsonIsText: true, mariaDB: true, noBackslash: true, fullBinary: true},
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
		if got := !f.Has(dialect.FeatSkipLocked); got != w.noSkip {
			t.Errorf("%s: no SKIP LOCKED = %v, want %v", name, got, w.noSkip)
		}
		if got := !f.Has(dialect.FeatDescendingIndex); got != w.noDesc {
			t.Errorf("%s: no descending index columns = %v, want %v", name, got, w.noDesc)
		}
		if got := !f.Has(dialect.FeatBackslashEscapes); got != w.noBackslash {
			t.Errorf("%s: no backslash escapes = %v, want %v", name, got, w.noBackslash)
		}
		if got := !d.(dialect.ColumnDefaultReader).CatalogDefaultLossy("varbinary(4)", "0xAB"); got != w.fullBinary {
			t.Errorf("%s: binary defaults in full = %v, want %v", name, got, w.fullBinary)
		}
		if got := !strings.Contains(d.(dialect.SchemaChangeLocker).LockSchemaChangesSQL(), "MD5("); got != w.noMD5 {
			t.Errorf("%s: names its locks without MD5 = %v, want %v", name, got, w.noMD5)
		}
		if !f.Has(dialect.FeatRowLocking) {
			t.Errorf("%s: no row locks", name)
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
// keeping the other probes from being asked. A sql_mode that can't be read is
// the server's default, in which a backslash escapes.
func TestProbeDialectFallsBack(t *testing.T) {
	refused := errors.New("SELECT command denied")
	d, err := probeDialect(probes{functionalIndexes: refuse(refused), noBackslashEscapes: answer(false), md5: answer(true), forShare: answer(true), jsonType: answer(true), mariaDBComments: answer(false), sqlDefaults: answer(false), skipLocked: answer(true)})
	if !errors.Is(err, refused) || d != sqlgen.MySQLWithoutFunctionalIndexes {
		t.Errorf("after a failed functional-index probe = %+v, %v; want the variant without functional indexes and the error", d, err)
	}
	d, err = probeDialect(probes{functionalIndexes: answer(false), noBackslashEscapes: refuse(refused), md5: answer(true), forShare: refuse(refused), jsonType: refuse(refused), mariaDBComments: refuse(refused), sqlDefaults: refuse(refused), skipLocked: refuse(refused), descendingIndexes: refuse(refused)})
	if !errors.Is(err, refused) || d != sqlgen.MySQLFor(sqlgen.MySQLServer{NoFunctionalIndexes: true, NoForShare: true, NoJSONType: true, NoSkipLocked: true, NoDescendingIndexes: true}) {
		t.Errorf("after failed probes = %+v, %v; want a dialect without any of them and the error", d, err)
	}
	modern := servers["MySQL 8.0.13+"]
	modern.md5 = refuse(refused)
	d, err = probeDialect(modern)
	if !errors.Is(err, refused) || d != sqlgen.MySQLFor(sqlgen.MySQLServer{NoMD5: true}) {
		t.Errorf("after a failed MD5 probe = %+v, %v; want a dialect without MD5 and the error", d, err)
	}
	mariaDB := servers["MariaDB"]
	mariaDB.fullBinaryDefaults = refuse(refused)
	d, err = probeDialect(mariaDB)
	if !errors.Is(err, refused) || !d.(dialect.ColumnDefaultReader).CatalogDefaultLossy("varbinary(4)", "0xAB") {
		t.Errorf("after a failed binary-default probe = %+v, %v; want binary defaults read from the table and the error", d, err)
	}
}

// A sql_mode is a comma-separated list of mode names.
func TestHasSQLMode(t *testing.T) {
	for mode, want := range map[string]bool{
		"":                     false,
		"NO_BACKSLASH_ESCAPES": true,
		"STRICT_TRANS_TABLES,NO_BACKSLASH_ESCAPES":   true,
		"ANSI_QUOTES,no_backslash_escapes,STRICT":    true,
		"STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION": false,
		"NO_BACKSLASH_ESCAPES_X":                     false,
	} {
		if got := hasSQLMode(mode, "NO_BACKSLASH_ESCAPES"); got != want {
			t.Errorf("hasSQLMode(%q) = %v, want %v", mode, got, want)
		}
	}
}

// Only the server error a probe expects says that the feature is missing.
func TestLacks(t *testing.T) {
	down := errors.New("connection refused")
	denied := &mysqldriver.MySQLError{Number: 1142}
	for _, c := range []struct{ err, want error }{{&mysqldriver.MySQLError{Number: erParseError}, nil}, {&mysqldriver.MySQLError{Number: erNoDatabase}, nil}, {denied, denied}, {down, down}} {
		if ok, err := lacks(c.err, erParseError, erNoDatabase); ok || !errors.Is(err, c.want) {
			t.Errorf("lacks(%v) = %v, %v; want false, %v", c.err, ok, err, c.want)
		}
	}
}

// Whatever a configuration says, the one a database is opened with counts matched
// rows, parses times and has a zone for them, and the caller's is not changed.
func TestRequiredConfig(t *testing.T) {
	for _, dsn := range []string{
		"root:pw@tcp(localhost:3306)/app",
		"root:pw@tcp(localhost:3306)/app?clientFoundRows=false",
		"root:pw@tcp(localhost:3306)/app?parseTime=false",
		"root:pw@tcp(localhost:3306)/app?parseTime=true&clientFoundRows=true",
	} {
		given, err := mysqldriver.ParseDSN(dsn)
		if err != nil {
			t.Fatalf("ParseDSN(%q): %v", dsn, err)
		}
		before := given.FormatDSN()
		cfg := requiredConfig(given)
		if !cfg.ClientFoundRows {
			t.Errorf("%q: ClientFoundRows = false, want true", dsn)
		}
		if !cfg.ParseTime {
			t.Errorf("%q: ParseTime = false, want true", dsn)
		}
		if after := given.FormatDSN(); after != before {
			t.Errorf("%q: the caller's configuration changed to %q", dsn, after)
		}
	}
	if cfg := requiredConfig(&mysqldriver.Config{}); cfg.Loc != time.UTC {
		t.Errorf("Loc of a configuration without one = %v, want UTC", cfg.Loc)
	}
	ny := time.FixedZone("ny", -5*3600)
	if cfg := requiredConfig(&mysqldriver.Config{Loc: ny}); cfg.Loc != ny {
		t.Errorf("Loc = %v, want the configuration's", cfg.Loc)
	}
}

// OpenConfig connects with the settings of the configuration, and refuses none.
func TestOpenConfig(t *testing.T) {
	dialed := errors.New("dialed")
	cfg := mysqldriver.NewConfig()
	cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return nil, dialed }
	if _, err := OpenConfig(t.Context(), cfg); !errors.Is(err, dialed) {
		t.Errorf("OpenConfig = %v, want the error of the configuration's DialFunc", err)
	}
	if _, err := OpenConfig(t.Context(), nil); err == nil {
		t.Error("OpenConfig(nil) succeeded")
	}
	if _, err := Open(t.Context(), "root:pw@tcp(localhost:3306)/app?parseTime=maybe"); err == nil {
		t.Error("Open with a malformed DSN succeeded")
	}
}
