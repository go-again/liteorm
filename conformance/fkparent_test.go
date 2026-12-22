package conformance_test

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
)

// TestForeignKeyBothDirectionsAllBackends: a foreign-key violation is
// ErrForeignKey whether the statement inserts a child with no parent or deletes
// a parent that a child still references.
func TestForeignKeyBothDirectionsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS fk_children", "DROP TABLE IF EXISTS fk_parents",
				"CREATE TABLE fk_parents (id INT PRIMARY KEY)",
				"CREATE TABLE fk_children (id INT PRIMARY KEY, parent_id INT NOT NULL, FOREIGN KEY (parent_id) REFERENCES fk_parents (id))",
				"INSERT INTO fk_parents (id) VALUES (1)",
				"INSERT INTO fk_children (id, parent_id) VALUES (1, 1)")
			t.Cleanup(func() {
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS fk_children")
				_, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS fk_parents")
			})
			if _, err := b.db.ExecContext(ctx, "INSERT INTO fk_children (id, parent_id) VALUES (2, 99)"); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("orphan child insert: err = %v, want ErrForeignKey", err)
			}
			if _, err := b.db.ExecContext(ctx, "DELETE FROM fk_parents WHERE id = 1"); !errors.Is(err, liteorm.ErrForeignKey) {
				t.Errorf("referenced parent delete: err = %v, want ErrForeignKey", err)
			}
		})
	}
}
