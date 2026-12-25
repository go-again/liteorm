package search

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/orm"
)

// These tests exercise loadHits directly (it is unexported), covering the paths the
// batched GetByKeys hydration must preserve but that the end-to-end search tests
// don't reach: a scored key whose row is absent, rank-order preservation across a
// gap, soft-delete scope exclusion, score correlation, and the empty short-circuit.

type hitDoc struct {
	ID   int64
	Name string
}

func (hitDoc) TableName() string { return "hit_docs" }

type hitSoftDoc struct {
	ID        int64
	Name      string
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (hitSoftDoc) TableName() string { return "hit_soft_docs" }

func TestLoadHits_SkipsMissingPreservesOrderAndScores(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "hits.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[hitDoc](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := orm.NewRepo[hitDoc](db)
	for _, d := range []*hitDoc{{Name: "a"}, {Name: "b"}, {Name: "c"}} { // → IDs 1, 2, 3
		if err := repo.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}

	// Ranked 3, 99 (no such row), 1 — the hit for 99 must drop out, and the rest
	// must keep their input order with the right scores attached.
	items := []scoredKey{
		{key: int64(3), score: 0.9},
		{key: int64(99), score: 0.8},
		{key: int64(1), score: 0.7},
	}
	got, err := loadHits[hitDoc](ctx, db, items)
	if err != nil {
		t.Fatalf("loadHits: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 hits (missing key skipped), got %d: %+v", len(got), got)
	}
	if got[0].Model.ID != 3 || got[0].Score != 0.9 {
		t.Errorf("hit[0] = ID %d score %v, want ID 3 score 0.9", got[0].Model.ID, got[0].Score)
	}
	if got[1].Model.ID != 1 || got[1].Score != 0.7 {
		t.Errorf("hit[1] = ID %d score %v, want ID 1 score 0.7", got[1].Model.ID, got[1].Score)
	}

	// Empty input short-circuits without a query.
	if h, err := loadHits[hitDoc](ctx, db, nil); err != nil || h == nil || len(h) != 0 {
		t.Errorf("loadHits(nil) = %#v, %v; want an empty slice", h, err)
	}
}

func TestLoadHits_ExcludesSoftDeleted(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "softhits.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := orm.AutoMigrate[hitSoftDoc](ctx, db); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	repo := orm.NewRepo[hitSoftDoc](db)
	live, gone := &hitSoftDoc{Name: "live"}, &hitSoftDoc{Name: "gone"}
	for _, d := range []*hitSoftDoc{live, gone} {
		if err := repo.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Delete(ctx, gone); err != nil { // soft delete: stamps deleted_at
		t.Fatalf("soft delete: %v", err)
	}

	// A sidecar can still rank a since-soft-deleted key; loadHits hydrates through
	// the repo, so the default scope excludes it and the hit is dropped.
	got, err := loadHits[hitSoftDoc](ctx, db, []scoredKey{
		{key: live.ID, score: 0.9},
		{key: gone.ID, score: 0.8},
	})
	if err != nil {
		t.Fatalf("loadHits: %v", err)
	}
	if len(got) != 1 || got[0].Model.ID != live.ID {
		t.Fatalf("want only the live row (ID %d), got %+v", live.ID, got)
	}
}
