package search_test

import (
	"context"
	"path/filepath"
	"testing"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/search"
	"liteorm.org/orm"
)

type int8Doc struct {
	ID        int64
	Title     string
	Embedding []float32 `orm:"-"`
}

func (int8Doc) TableName() string { return "int8_docs" }

func (int8Doc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 4).WithMetric(orm.L2).WithEncoding(orm.VectorEncodingInt8)}
}

type bitDoc struct {
	ID        int64
	Title     string
	Embedding []float32 `orm:"-"`
}

func (bitDoc) TableName() string { return "bit_docs" }

func (bitDoc) SearchIndexes() []orm.SearchIndex {
	return []orm.SearchIndex{orm.VectorIndex("Embedding", 8).WithEncoding(orm.VectorEncodingBit)}
}

// TestVector_Encodings: a local vector search queries an int8 or bit index with
// the index's own encoding and returns the expected nearest neighbour.
func TestVector_Encodings(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "enc.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	t.Run("int8", func(t *testing.T) {
		if err := orm.AutoMigrate[int8Doc](ctx, db); err != nil {
			t.Fatal(err)
		}
		repo := orm.NewRepo[int8Doc](db)
		for _, e := range [][]float32{{1, 0, 0, 0}, {0, 1, 0, 0}, {0, 0, -1, 0}} {
			if err := repo.Create(ctx, &int8Doc{Embedding: e}); err != nil {
				t.Fatal(err)
			}
		}
		hits, err := search.For[int8Doc](db).Vector(ctx, []float32{0, 0.9, 0.1, 0}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 1 || hits[0].Model.ID != 2 {
			t.Fatalf("nearest = %+v, want id 2", hits)
		}
	})
	t.Run("bit", func(t *testing.T) {
		if err := orm.AutoMigrate[bitDoc](ctx, db); err != nil {
			t.Fatal(err)
		}
		repo := orm.NewRepo[bitDoc](db)
		for _, e := range [][]float32{
			{1, 1, 1, 1, -1, -1, -1, -1},
			{-1, -1, -1, -1, 1, 1, 1, 1},
			{1, -1, 1, -1, 1, -1, 1, -1},
		} {
			if err := repo.Create(ctx, &bitDoc{Embedding: e}); err != nil {
				t.Fatal(err)
			}
		}
		hits, err := search.For[bitDoc](db).Vector(ctx, []float32{-1, -1, -1, 1, 1, 1, 1, 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) != 1 || hits[0].Model.ID != 2 {
			t.Fatalf("nearest = %+v, want id 2", hits)
		}
	})
}
