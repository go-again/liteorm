package sqlite_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	liteorm "liteorm.org"
)

// TestRemote_CodesInTransaction: in a remote transaction the driver gives only the primary
// code of most errors. They come out as outside a transaction, and what a trigger raises,
// whatever number it ends in, is none of them.
func TestRemote_CodesInTransaction(t *testing.T) {
	ctx := context.Background()
	db := openRemoteFake(t)
	raise := func(when, text string) string {
		return "CREATE TRIGGER raise_" + when + " BEFORE INSERT ON raising WHEN NEW.n = " + when + " BEGIN SELECT RAISE(ABORT, '" + text + "'); END"
	}
	execAllSQLite(t, db,
		"CREATE TABLE plain (v TEXT)", "INSERT INTO plain (rowid, v) VALUES (1, 'a')",
		"CREATE TABLE parent (id INTEGER PRIMARY KEY)", "INSERT INTO parent VALUES (1)",
		"CREATE TABLE child (p INTEGER REFERENCES parent (id) ON DELETE RESTRICT)", "INSERT INTO child VALUES (1)",
		"CREATE TABLE raising (n INTEGER)",
		raise("1", "not now"),
		raise("2", "FOREIGN KEY constraint failed (787)"),
		raise("3", "FOREIGN KEY constraint failed (1811)"),
		raise("4", "UNIQUE constraint failed: plain.rowid (2579)"),
		raise("5", "UNIQUE constraint failed: plain.v (2067)"),
		raise("6", "database is locked (517)"),
		raise("7", "database is locked (517) (SQLITE_BUSY)"),
	)
	sentinels := []error{liteorm.ErrUnique, liteorm.ErrForeignKey, liteorm.ErrNotNull, liteorm.ErrCheck, liteorm.ErrSerialization, liteorm.ErrLockTimeout}
	check := func(where, stmt string, err, want error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s %s: no error", where, stmt)
		}
		for _, s := range sentinels {
			if errors.Is(err, s) != (s == want) {
				t.Errorf("%s %s: %v; matches %q: %v", where, stmt, err, s, errors.Is(err, s))
			}
		}
	}
	for stmt, want := range map[string]error{
		"INSERT INTO plain (rowid, v) VALUES (1, 'b')": liteorm.ErrUnique,
		"DELETE FROM parent":                           liteorm.ErrForeignKey,
		"INSERT INTO child VALUES (2)":                 liteorm.ErrForeignKey,
		"INSERT INTO ro (id) VALUES (1)":               liteorm.ErrNotNull,
		"INSERT INTO raising VALUES (1)":               nil,
		"INSERT INTO raising VALUES (2)":               nil,
		"INSERT INTO raising VALUES (3)":               nil,
		"INSERT INTO raising VALUES (4)":               nil,
		"INSERT INTO raising VALUES (5)":               nil,
		"INSERT INTO raising VALUES (6)":               nil,
		"INSERT INTO raising VALUES (7)":               nil,
	} {
		_, err := db.ExecContext(ctx, stmt)
		check("outside,", stmt, err, want)
		outside, _ := liteorm.ViolationOf(err)
		err = liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
			_, err := tx.ExecContext(ctx, stmt)
			return err
		})
		check("inside,", stmt, err, want)
		if inside, _ := liteorm.ViolationOf(err); inside.Table != outside.Table || !slices.Equal(inside.Columns, outside.Columns) {
			t.Errorf("%s: %+v inside a transaction, %+v outside", stmt, inside, outside)
		}
	}

	err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		if n := countRows(t, ctx, tx, "ro"); n != 0 {
			t.Errorf("%d rows", n)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO ro (n) VALUES (1)"); err != nil {
			t.Fatal(err)
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO ro (n) VALUES (2)")
		return err
	})
	check("inside,", "a write after another client's", err, liteorm.ErrSerialization)
}
