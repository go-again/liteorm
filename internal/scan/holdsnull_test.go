package scan

import (
	"database/sql"
	"encoding/json"
	"net"
	"reflect"
	"testing"
	"time"
)

type namedBlob []byte

type nullKinds struct {
	ID     int64
	Name   string
	Age    int
	At     time.Time
	Nick   *string
	Email  sql.NullString
	Score  sql.Null[float64]
	Blob   []byte
	IP     net.IP
	MAC    net.HardwareAddr
	Doc    json.RawMessage
	Named  namedBlob
	Active bool
	Tags   []string `orm:"tags,codec:json"`
	Secret string   `orm:"secret,writeonly"`

	Point    wallClock      `orm:"point,codec:json"`
	Pair     [2]int         `orm:"pair,codec:json"`
	Seen     time.Time      `orm:"seen,codec:unixtime"`
	PointPtr *wallClock     `orm:"point_ptr,codec:json"`
	Attrs    map[string]any `orm:"attrs,codec:json"`
	Any      any            `orm:"any,codec:json"`
	Wrapped  sql.NullString `orm:"wrapped,codec:json"`
	// The codec, not the Scanner, reads the column.
	Set scanSet  `orm:"set,codec:json"`
	Own valuedID `orm:"own,codec:json"`
}

// TestHoldsNull: a field with a codec holds NULL when its type has a value for it,
// as one without does; a byte slice of any type holds it as the nil slice.
func TestHoldsNull(t *testing.T) {
	for col, want := range map[string]bool{
		"id": false, "name": false, "age": false, "at": false,
		"nick": true, "email": true, "score": true, "blob": true, "active": false,
		"ip": true, "mac": true, "doc": true, "named": true,
		"tags": true, "secret": true, "no_such_column": true,
		"point": false, "pair": false, "seen": false, "own": false,
		"point_ptr": true, "attrs": true, "any": true, "wrapped": true, "set": true,
	} {
		if got := HoldsNull[nullKinds](col); got != want {
			t.Errorf("HoldsNull(%q) = %v, want %v", col, got, want)
		}
		if col == "secret" { // reads leave it out, but its type has no NULL to write
			want = false
		}
		if got := takesNull[nullKinds](col); got != want {
			t.Errorf("TakesNull(%q) = %v, want %v", col, got, want)
		}
	}
}

// TestNotNullHoldsNone: a column that is NOT NULL holds no NULL, whatever its field reads.
// A read of rows from elsewhere may still meet one. The soft-delete column is never NOT NULL.
func TestNotNullHoldsNone(t *testing.T) {
	type key struct {
		Region *string `orm:"region,pk"`
	}
	type audit struct {
		By *string `gorm:"not null"`
	}
	type model struct {
		key
		Orm     *string    `orm:"orm,notnull"`
		Gorm    *string    `gorm:"not null"`
		Off     *string    `gorm:"not null:false"`
		Made    *string    `orm:"made,notnull,generated:lower(orm)"`
		Codec   []string   `orm:"codec,notnull,codec:json"`
		Set     scanSet    `orm:"set,notnull"`
		Audit   audit      `gorm:"embedded;embeddedPrefix:audit_"`
		Deleted *time.Time `orm:"deleted,soft_delete,notnull"`
		Kept    *time.Time `orm:"kept,soft_delete:false,notnull"`
	}
	mt := reflect.TypeFor[model]()
	for col, want := range map[string]bool{
		"region": false, "orm": false, "gorm": false, "off": true, "made": false, "codec": false,
		"set": false, "audit_by": false, "deleted": true, "kept": false,
	} {
		if _, ok := FieldsOf[model]().Of(col); !ok {
			t.Fatalf("no column %s", col)
		}
		if got := HoldsNullOf(mt, col); got != want {
			t.Errorf("HoldsNullOf(%q) = %v, want %v", col, got, want)
		}
		if got, want := ReadsNullOf(mt, col), col != "region"; got != want {
			t.Errorf("ReadsNullOf(%q) = %v, want %v", col, got, want)
		}
	}
}

// takesNull reports ColumnField.TakesNull for T's column col, and true for a
// column T does not have.
func takesNull[T any](col string) bool {
	cf, ok := FieldsOf[T]().Of(col)
	return !ok || cf.TakesNull(false)
}
