package mssql

import (
	"crypto/x509"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	liteorm "liteorm.org"
)

const oddPassword = `%/@:?#&"é; ={}'\%41+`

// TestConfigDriver: a Config reaches the driver as it is, encrypted and verified.
func TestConfigDriver(t *testing.T) {
	roots := x509.NewCertPool()
	c, err := Config{
		Host: "db.example.com", Port: 1444, Database: "a&b", User: `DOM\us:er@x`, Password: oddPassword,
		AppName: "app; x=1", DialTimeout: 3 * time.Second, RootCAs: roots,
	}.driver()
	if err != nil {
		t.Fatal(err)
	}
	if c.Host != "db.example.com" || c.Port != 1444 || c.Instance != "" || c.Database != "a&b" ||
		c.User != `DOM\us:er@x` || c.Password != oddPassword || c.AppName != "app; x=1" || c.DialTimeout != 3*time.Second {
		t.Errorf("driver() = %+v", c)
	}
	if len(c.Protocols) != 1 || c.Protocols[0] != "tcp" {
		t.Errorf("Protocols = %v, want tcp alone", c.Protocols)
	}
	if c.Encryption != msdsn.EncryptionRequired || c.TrustServerCertificate {
		t.Errorf("Encryption = %v, TrustServerCertificate = %v; want required and false", c.Encryption, c.TrustServerCertificate)
	}
	tc := c.TLSConfig
	if tc == nil || tc.InsecureSkipVerify || tc.ServerName != "db.example.com" || !tc.DynamicRecordSizingDisabled || tc.RootCAs != roots {
		t.Errorf("TLSConfig = %+v", tc)
	}
}

// TestConfigDriver_Defaults: what a Config leaves out is the driver's default, and the
// system's authorities are trusted.
func TestConfigDriver_Defaults(t *testing.T) {
	want, err := msdsn.Parse("sqlserver://10.0.0.1?encrypt=true")
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"10.0.0.1", "::1", "2001:db8::1", "sql-1"} {
		c, err := Config{Host: host}.driver()
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		if c.Host != host || c.TLSConfig.ServerName != host || c.Port != 1433 {
			t.Errorf("%s: host %q, name %q, port %d", host, c.Host, c.TLSConfig.ServerName, c.Port)
		}
		if c.AppName != want.AppName || c.DialTimeout != want.DialTimeout || c.KeepAlive != want.KeepAlive || c.TLSConfig.RootCAs != nil {
			t.Errorf("%s: app name %q, dial timeout %v, keep-alive %v, root CAs %v", host, c.AppName, c.DialTimeout, c.KeepAlive, c.TLSConfig.RootCAs)
		}
	}
}

// TestOpenConfig_Refused: a Config that can't work is refused before anything connects, by an
// error that holds no secret.
func TestOpenConfig_Refused(t *testing.T) {
	const secret = "s3cret"
	for name, tc := range map[string]struct {
		cfg  Config
		want string
	}{
		"no host":     {Config{}, "needs a Host"},
		"port":        {Config{Host: "db:1433"}, "goes in Port"},
		"IPv6 port":   {Config{Host: "[::1]:1433"}, "goes in Port"},
		"instance":    {Config{Host: `db\SQLEXPRESS`}, "host name or an IP address alone"},
		"DSN":         {Config{Host: "sqlserver://sa:" + secret + "@db"}, "host name or an IP address alone"},
		"ADO":         {Config{Host: "db;password=" + secret}, "host name or an IP address alone"},
		"port range":  {Config{Host: "db", Port: 65536}, "65536 is not a port"},
		"port signed": {Config{Host: "db", Port: -1}, "-1 is not a port"},
	} {
		tc.cfg.Password = secret
		db, err := OpenConfig(t.Context(), tc.cfg)
		if err == nil {
			_ = db.Close()
			t.Errorf("%s: OpenConfig succeeded", name)
			continue
		}
		if !strings.HasPrefix(err.Error(), "mssql: ") || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: OpenConfig = %q, want %q and no secret", name, err, tc.want)
		}
	}
}

// TestOpenConfig_Live: OpenConfig refuses a server whose certificate nobody it trusts has
// signed, as a test server's is, and a password with every kind of special character logs in
// once that check is out of the way. An id is read as its text there.
func TestOpenConfig_Live(t *testing.T) {
	dsn := os.Getenv("LITEORM_MSSQL_DSN")
	if dsn == "" {
		t.Skip("set LITEORM_MSSQL_DSN to run the live SQL Server tests")
	}
	ctx := t.Context()
	server, err := msdsn.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Host: server.Host, Port: int(server.Port), Database: server.Database, User: server.User, Password: server.Password, RootCAs: x509.NewCertPool()}
	if db, err := OpenConfig(ctx, cfg); err == nil {
		_ = db.Close()
		t.Error("OpenConfig accepted a certificate that no trusted authority signed")
	} else if !strings.Contains(err.Error(), "x509") || strings.Contains(err.Error(), server.Password) {
		t.Errorf("OpenConfig = %v, want an x509 error without the password", err)
	}

	admin, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()
	const login = "liteorm_open_config"
	drop := "IF SUSER_ID('" + login + "') IS NOT NULL DROP LOGIN " + login
	password := "Aa1" + oddPassword
	for _, stmt := range []string{drop, "CREATE LOGIN " + login + " WITH PASSWORD = N'" + strings.ReplaceAll(password, "'", "''") + "'"} {
		if _, err := admin.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Database, cfg.User, cfg.Password, cfg.AppName = "", login, password, "open config; test"
	c, err := cfg.driver()
	if err != nil {
		t.Fatal(err)
	}
	c.TLSConfig.InsecureSkipVerify = true
	db, err := OpenConnector(ctx, mssqldriver.NewConnectorConfig(c), liteorm.WithPool(liteorm.PoolLimits{MaxOpen: 1}))
	if err != nil {
		t.Fatalf("login with the password %s: %v", url.QueryEscape(password), err)
	}
	var user, app string
	if err := db.QueryRowContext(ctx, "SELECT SUSER_SNAME(), APP_NAME()").Scan(&user, &app); err != nil || user != login || app != cfg.AppName {
		t.Errorf("logged in as %q from %q, %v", user, app, err)
	}
	const id = "b0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	var text string
	if err := db.QueryRowContext(ctx, "SELECT CAST('"+id+"' AS UNIQUEIDENTIFIER)").Scan(&text); err != nil || text != id {
		t.Errorf("an id read as a string = %q, %v; want %s", text, err, id)
	}
	_ = db.Close()
	if _, err := admin.ExecContext(ctx, drop); err != nil {
		t.Errorf("drop the login: %v", err)
	}
}
