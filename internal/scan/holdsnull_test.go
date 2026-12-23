package scan

import (
	"database/sql"
	"testing"
	"time"
)

type nullKinds struct {
	ID     int64
	Name   string
	Age    int
	At     time.Time
	Nick   *string
	Email  sql.NullString
	Score  sql.Null[float64]
	Blob   []byte
	Active bool
	Tags   []string `orm:"tags,codec:json"`
	Secret string   `orm:"secret,writeonly"`
}

func TestHoldsNull(t *testing.T) {
	for col, want := range map[string]bool{
		"id": false, "name": false, "age": false, "at": false,
		"nick": true, "email": true, "score": true, "blob": true, "active": false,
		"tags": true, "secret": true, "no_such_column": true,
	} {
		if got := HoldsNull[nullKinds](col); got != want {
			t.Errorf("HoldsNull(%q) = %v, want %v", col, got, want)
		}
	}
}
