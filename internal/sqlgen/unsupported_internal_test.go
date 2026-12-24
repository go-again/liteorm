package sqlgen

import (
	"errors"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/unsupported"
)

// noUpsertDialect is SQLite advertising neither upsert syntax.
type noUpsertDialect struct{ dialect.Dialect }

func (d noUpsertDialect) Features() dialect.Feature {
	return d.Dialect.Features() &^ (dialect.FeatInsertOnConflict | dialect.FeatOnDuplicateKey)
}

// TestUpsertUnsupported: an upsert on a dialect with no upsert syntax is an
// error naming the dialect that matches liteorm.ErrUnsupported.
func TestUpsertUnsupported(t *testing.T) {
	n := 1
	_, _, err := Insert{OnConflict: &Conflict{Columns: []string{"id"}}}.appendUpsert(nil, noUpsertDialect{SQLite}, &n, nil)
	if want := `liteorm: dialect "sqlite" has no upsert support`; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if !errors.Is(err, unsupported.Err) {
		t.Errorf("err = %v, want it to match liteorm.ErrUnsupported", err)
	}
}
