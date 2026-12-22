package lob_test

import (
	"bytes"
	"context"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// TestStoreCache_Evicts: the cache of opened content stores does not keep
// databases alive. After many databases are opened, used for content and closed,
// their entries are gone once the handles are collected.
func TestStoreCache_Evicts(t *testing.T) {
	ctx := context.Background()
	base := lob.StoreCacheLen()
	const rounds = 20
	dir := t.TempDir()
	for i := range rounds {
		db, err := sqlite.Open(t.Context(), filepath.Join(dir, strconv.Itoa(i)+".db"))
		if err != nil {
			t.Fatal(err)
		}
		if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
			t.Fatal(err)
		}
		d := &ovdoc{}
		if err := orm.NewRepo[ovdoc](db).Create(ctx, d); err != nil {
			t.Fatal(err)
		}
		if _, err := lob.WriteFrom(ctx, db, d, "Content", bytes.NewReader([]byte("x"))); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		runtime.GC()
		n := lob.StoreCacheLen() - base
		if n <= 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("store cache holds %d entries after %d closed databases were collected", n, rounds)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
