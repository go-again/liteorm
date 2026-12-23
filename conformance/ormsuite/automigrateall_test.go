package ormsuite

import (
	"context"
	"testing"

	"liteorm.org/orm"
)

// TestAutoMigrateAll covers migrating several models in
// one call (the suite's own TestMain already relies on it), and rejects a
// non-struct argument with a clear error.
func TestAutoMigrateAll(t *testing.T) {
	useDB(t)
	ctx := context.Background()

	// Re-running over the already-migrated suite models is an additive no-op.
	if err := orm.AutoMigrateAll(ctx, DB, []any{Company{}, User{}, Doc{}}); err != nil {
		t.Fatalf("AutoMigrateAll(existing) should be a no-op: %v", err)
	}
	// A pointer model is accepted too (zero value as a type carrier).
	if err := orm.AutoMigrateAll(ctx, DB, []any{&Event{}}); err != nil {
		t.Fatalf("AutoMigrateAll(pointer) failed: %v", err)
	}
	// A non-struct argument is a hard error, not a silent skip.
	if err := orm.AutoMigrateAll(ctx, DB, []any{42}); err == nil {
		t.Error("AutoMigrateAll with a non-struct argument should error")
	}
}
