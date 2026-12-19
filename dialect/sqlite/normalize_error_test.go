package sqlite_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
)

// TestNormalizeError_DuplicateRowid: inserting an explicit rowid twice into a
// table without an INTEGER PRIMARY KEY alias violates the rowid's uniqueness and
// surfaces as ErrUniqueViolation, the same sentinel as a duplicate primary key.
func TestNormalizeError_DuplicateRowid(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if _, err := db.ExecContext(ctx, `CREATE TABLE t (x)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO t (rowid, x) VALUES (1, 'a')`); err != nil {
		t.Fatal(err)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO t (rowid, x) VALUES (1, 'b')`)
	if !errors.Is(err, liteorm.ErrUniqueViolation) {
		t.Fatalf("duplicate rowid: err = %v, want ErrUniqueViolation", err)
	}
}
