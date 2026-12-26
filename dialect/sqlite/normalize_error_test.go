package sqlite_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
)

// TestNormalizeError_DuplicateRowid: inserting an explicit rowid twice into a
// table without an INTEGER PRIMARY KEY alias violates the rowid's uniqueness and
// surfaces as ErrUnique, the same sentinel as a duplicate primary key.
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
	if !errors.Is(err, liteorm.ErrUnique) {
		t.Fatalf("duplicate rowid: err = %v, want ErrUnique", err)
	}
}

// TestNormalizeError_Restrict: a parent held by a foreign key with RESTRICT breaks the
// foreign key, though SQLite reports a trigger. The RAISE of another trigger says nothing of
// the kind.
func TestNormalizeError_Restrict(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	for _, stmt := range []string{
		`CREATE TABLE p (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE c (pid INTEGER REFERENCES p (id) ON DELETE RESTRICT ON UPDATE RESTRICT)`,
		`INSERT INTO p VALUES (1), (2)`,
		`INSERT INTO c VALUES (1)`,
		`CREATE TRIGGER keep BEFORE DELETE ON p WHEN OLD.id = 2 BEGIN SELECT RAISE(ABORT, 'no FOREIGN KEY constraint failed'); END`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{`DELETE FROM p WHERE id = 1`, `UPDATE p SET id = 3 WHERE id = 1`} {
		if _, err := db.ExecContext(ctx, stmt); !errors.Is(err, liteorm.ErrForeignKey) {
			t.Errorf("%s: %v, want ErrForeignKey", stmt, err)
		}
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM p WHERE id = 2`); err == nil || errors.Is(err, liteorm.ErrForeignKey) {
		t.Errorf("another trigger: %v, want an error that is no ErrForeignKey", err)
	}
}
