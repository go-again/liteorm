package mssql

import (
	"context"
	"database/sql"
	"encoding/hex"
	"reflect"
	"slices"

	mssqldriver "github.com/microsoft/go-mssqldb"
)

// guids is how the driver gives a UNIQUEIDENTIFIER of a database.
type guids struct {
	// inOrder is whether its bytes are in the order of its text, as they are under the
	// DSN's guid conversion parameter. Otherwise they are as the server stores them,
	// with the first three groups reversed.
	inOrder bool
}

// readGUIDs asks the server for a known UNIQUEIDENTIFIER: a connector doesn't tell
// how its driver is set.
func readGUIDs(ctx context.Context, db *sql.DB) (guids, error) {
	var b []byte
	if err := db.QueryRowContext(ctx, "SELECT CAST('00010203-0405-0607-0809-0A0B0C0D0E0F' AS UNIQUEIDENTIFIER)").Scan(&b); err != nil {
		return guids{}, err
	}
	return guids{inOrder: slices.IsSorted(b)}, nil
}

// readText is the sqladapter.Config.ReadText function: the text of a UNIQUEIDENTIFIER
// is its canonical form, in lower case.
func (g guids) readText(databaseType string) func([]byte) string {
	if databaseType != "UNIQUEIDENTIFIER" {
		return nil
	}
	return g.text
}

func (g guids) text(b []byte) string {
	if len(b) != 16 {
		return string(b)
	}
	if !g.inOrder {
		b = reversed(b)
	}
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// reversed returns the bytes of a UNIQUEIDENTIFIER in the other of the two orders.
func reversed(b []byte) []byte {
	b = slices.Clone(b)
	slices.Reverse(b[:4])
	slices.Reverse(b[4:6])
	slices.Reverse(b[6:8])
	return b
}

// keepBytes is the sqladapter.Config.KeepBytes function. Under guid conversion the driver's
// own types reverse an id once too often, on writing and on reading alike, so what they
// store reads back as what they showed only from the driver's bytes.
func (g guids) keepBytes(scanner reflect.Type) bool {
	return g.inOrder && (scanner == uniqueIdentifierType || scanner == nullUniqueIdentifierType)
}

var (
	uniqueIdentifierType     = reflect.TypeFor[mssqldriver.UniqueIdentifier]()
	nullUniqueIdentifierType = reflect.TypeFor[mssqldriver.NullUniqueIdentifier]()
)
