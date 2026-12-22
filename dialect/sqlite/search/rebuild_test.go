package search_test

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"path/filepath"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

// rbPlain is rb_docs before it declares any search index.
type rbPlain struct {
	ID        int64
	Title     string
	Embedding []byte
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (rbPlain) TableName() string { return "rb_docs" }

// rbDoc is rb_docs with a full-text index and a trigger-synced vector index
// over its stored embedding column.
type rbDoc rbPlain

func (rbDoc) TableName() string { return "rb_docs" }

func (rbDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{
		orm.FullTextIndex("Title"),
		orm.VectorIndex("Embedding", 2).WithMetric(orm.L2),
	}
}

// f32blob encodes v as sqlite-vec's little-endian float32 blob.
func f32blob(v ...float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func openRB(t *testing.T) (context.Context, *liteorm.DB) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "rb.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return context.Background(), db
}

func rbIDs(hits []search.Hit[rbDoc]) []int64 {
	out := make([]int64, len(hits))
	for i, h := range hits {
		out[i] = h.Model.ID
	}
	return out
}

// TestRebuild_IndexesExistingRows: a search index added to a table that already
// has rows starts empty; Rebuild fills the full-text index and the stored-column
// vector index from the base table, drops entries whose row is gone, and can
// run again.
func TestRebuild_IndexesExistingRows(t *testing.T) {
	ctx, db := openRB(t)
	if err := orm.AutoMigrate[rbPlain](ctx, db); err != nil {
		t.Fatal(err)
	}
	for i, title := range []string{"red fox", "blue fox", "green owl"} {
		if err := orm.NewRepo[rbPlain](db).Create(ctx, &rbPlain{Title: title, Embedding: f32blob(float32(i), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := orm.NewRepo[rbPlain](db).Create(ctx, &rbPlain{Title: "no embedding fox"}); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[rbDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	s := search.For[rbDoc](db)
	if hits, err := s.FullText(ctx, search.Term("fox"), 10); err != nil || len(hits) != 0 {
		t.Fatalf("before Rebuild: full-text hits %v, err %v; want an empty index", rbIDs(hits), err)
	}
	// An entry whose row does not exist, as a dropped row leaves behind.
	if _, err := db.ExecContext(ctx, `INSERT INTO rb_docs_vec(rowid, embedding) VALUES (99, ?)`, f32blob(0, 0)); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := search.Rebuild[rbDoc](ctx, db); err != nil {
			t.Fatalf("Rebuild: %v", err)
		}
		hits, err := s.FullText(ctx, search.Term("fox"), 10)
		if err != nil || len(hits) != 3 {
			t.Fatalf("full-text hits %v, err %v; want 3", rbIDs(hits), err)
		}
		near, err := s.Vector(ctx, []float32{0, 0}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := rbIDs(near); len(got) != 3 || got[0] != 1 || got[1] != 2 || got[2] != 3 {
			t.Fatalf("vector hits %v, want [1 2 3]", got)
		}
		if n := countRows(t, db, "rb_docs_vec"); n != 3 {
			t.Fatalf("vector index holds %d entries, want 3 (one per row with an embedding)", n)
		}
	}
}

// TestRebuild_InTransaction: Rebuild joins a caller's transaction, so a
// rollback undoes it.
func TestRebuild_InTransaction(t *testing.T) {
	ctx, db := openRB(t)
	if err := orm.AutoMigrate[rbPlain](ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := orm.NewRepo[rbPlain](db).Create(ctx, &rbPlain{Title: "fox", Embedding: f32blob(1, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := orm.AutoMigrate[rbDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := search.Rebuild[rbDoc](ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if hits, err := search.For[rbDoc](db).FullText(ctx, search.Term("fox"), 10); err != nil || len(hits) != 0 {
		t.Fatalf("after a rolled-back Rebuild: hits %v, err %v; want none", rbIDs(hits), err)
	}
}

// TestRebuild_NoIndexes: a model that declares no search index is refused.
func TestRebuild_NoIndexes(t *testing.T) {
	ctx, db := openRB(t)
	if err := search.Rebuild[rbPlain](ctx, db); !errors.Is(err, search.ErrNoIndex) {
		t.Fatalf("Rebuild of a model without search indexes: %v, want ErrNoIndex", err)
	}
}

// TestSearch_ReturnsKLiveHits: soft-deleted rows stay in a trigger-synced
// index, and a search that drops them after ranking still returns k live rows
// when the index holds that many.
func TestSearch_ReturnsKLiveHits(t *testing.T) {
	ctx, db := openRB(t)
	if err := orm.AutoMigrate[rbDoc](ctx, db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[rbDoc](db)
	for i := range 12 {
		if err := repo.Create(ctx, &rbDoc{Title: "fox", Embedding: f32blob(float32(i), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	// Soft-delete the four nearest rows (ids 1–4) and every row a full-text
	// search ranks in its first page.
	s := search.For[rbDoc](db)
	first, err := s.FullText(ctx, search.Term("fox"), 4)
	if err != nil {
		t.Fatal(err)
	}
	gone := map[int64]bool{1: true, 2: true, 3: true, 4: true}
	for _, h := range first {
		gone[h.Model.ID] = true
	}
	for id := range gone {
		if err := repo.Delete(ctx, &rbDoc{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	const k = 4
	check := func(name string, hits []search.Hit[rbDoc], err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(hits) != k {
			t.Fatalf("%s: %d hits %v, want %d", name, len(hits), rbIDs(hits), k)
		}
		for _, h := range hits {
			if gone[h.Model.ID] {
				t.Fatalf("%s: soft-deleted row %d returned", name, h.Model.ID)
			}
		}
	}
	near, err := s.Vector(ctx, []float32{0, 0}, k)
	check("Vector", near, err)
	if got := rbIDs(near); got[0] <= 4 || got[0] > got[1] {
		t.Fatalf("Vector order %v, want nearest live first", got)
	}
	ft, err := s.FullText(ctx, search.Term("fox"), k)
	check("FullText", ft, err)
	hy, err := s.Hybrid(ctx, []float32{0, 0}, search.Term("fox"), k)
	check("Hybrid", hy, err)

	// Fewer live matches than k: every live one, and no error.
	all, err := s.FullText(ctx, search.Term("fox"), 100)
	if err != nil || len(all) != 12-len(gone) {
		t.Fatalf("FullText k=100: %d hits, err %v; want %d", len(all), err, 12-len(gone))
	}
}

func countRows(t *testing.T, db *liteorm.DB, table string) int64 {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "SELECT count(*) FROM "+table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var n int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	return n
}
