package mssql

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	mssqldriver "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	liteorm "liteorm.org"
)

// Config is what most programs need to reach a SQL Server, for OpenConfig. The connection
// is always encrypted, and the server's certificate and name are always verified.
type Config struct {
	Host     string // a host name or an IP address, without a port; required
	Port     int    // 0 is 1433
	Database string // empty is the login's default database
	// User and Password are taken as they are, with nothing to escape. A User of the form
	// DOMAIN\name is a Windows account. On Windows an empty User is the account the program
	// runs as.
	User, Password string
	AppName        string // what the server lists the program as; empty is the driver's name
	// DialTimeout limits the dialing of each connection. 0 is the driver's default, 15
	// seconds, and a negative one leaves only the context's limit.
	DialTimeout time.Duration
	// RootCAs are the authorities that may have signed the server's certificate, such as a
	// private one embedded in the program. They replace the system's, which nil stands for.
	RootCAs *x509.CertPool
}

// OpenConfig is Open for a Config, so that a program needs neither a DSN, whose password has
// to be escaped, nor the driver's packages. Everything Open does holds. For a setting that
// Config doesn't have, use Open or OpenConnector: for a login by access token, session
// settings, a named instance, or a test server whose certificate can't be verified.
func OpenConfig(ctx context.Context, cfg Config, opts ...liteorm.Option) (*liteorm.DB, error) {
	c, err := cfg.driver()
	if err != nil {
		return nil, err
	}
	return OpenConnector(ctx, mssqldriver.NewConnectorConfig(c), opts...)
}

// driverDefaults is a DSN with what every Config has in common. The settings of a Config are
// not written into it, so that no error of the parser can quote them. TCP is named because
// a program can register other protocols with the driver, which would be tried too.
const driverDefaults = "sqlserver://?protocol=tcp&encrypt=true&trustservercertificate=false"

// driver returns the driver's configuration for cfg.
func (cfg Config) driver() (msdsn.Config, error) {
	if cfg.Host == "" {
		return msdsn.Config{}, errors.New("mssql: OpenConfig needs a Host")
	}
	// The host is not quoted: a DSN given by mistake holds a password.
	if net.ParseIP(cfg.Host) == nil && strings.ContainsAny(cfg.Host, ":/\\@,;[]() \t\r\n") {
		return msdsn.Config{}, errors.New("mssql: OpenConfig: Host must be a host name or an IP address alone; a port goes in Port")
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		return msdsn.Config{}, fmt.Errorf("mssql: OpenConfig: %d is not a port", cfg.Port)
	}
	c, err := msdsn.Parse(driverDefaults)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("mssql: OpenConfig: %w", err)
	}
	c.Host, c.Port = cfg.Host, uint64(cfg.Port)
	if c.Port == 0 {
		c.Port = 1433
	}
	c.Database, c.User, c.Password = cfg.Database, cfg.User, cfg.Password
	if cfg.AppName != "" {
		c.AppName = cfg.AppName
	}
	if cfg.DialTimeout != 0 {
		c.DialTimeout = cfg.DialTimeout
	}
	// The driver's tls.Config stays: it turns off dynamic record sizes, which SQL Server
	// can't read.
	c.TLSConfig.ServerName = cfg.Host
	c.TLSConfig.RootCAs = cfg.RootCAs
	return c, nil
}
