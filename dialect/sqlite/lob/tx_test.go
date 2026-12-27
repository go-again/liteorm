package lob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// TestLOB_InTx_Atomic is the proof that a row write and its large-object content
// written through InTx commit or roll back together: a returned error leaves
// neither the row nor the content object behind, and success persists both.
func TestLOB_InTx_Atomic(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil { // provisions the content store
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[ovdoc](db)
	content := bytes.Repeat([]byte("atomic-content\n"), 1000)

	// 1. Error inside InTx → the row AND the content object roll back.
	boom := errors.New("boom")
	err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		d := &ovdoc{}
		if err := orm.NewRepo[ovdoc](tx.Session()).Create(ctx, d); err != nil {
			return err
		}
		w, err := lob.OpenWriterTx(ctx, tx, d, "Content")
		if err != nil {
			return err
		}
		if _, err := w.WriteAt(content, 0); err != nil {
			return err
		}
		return boom // force rollback
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if n, _ := repo.Count(ctx); n != 0 {
		t.Fatalf("rolled-back row persisted: %d rows", n)
	}
	if n := scalarInt(t, db, "SELECT count(*) FROM ovdocs_content_objects"); n != 0 {
		t.Fatalf("rolled-back content persisted: %d objects", n)
	}

	// 2. Success → the row AND the content commit and read back.
	var id int64
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		d := &ovdoc{}
		if err := orm.NewRepo[ovdoc](tx.Session()).Create(ctx, d); err != nil {
			return err
		}
		w, err := lob.OpenWriterTx(ctx, tx, d, "Content", lob.WithCompression(orm.CompressionBest))
		if err != nil {
			return err
		}
		if _, err := w.WriteAt(content, 0); err != nil {
			return err
		}
		id = d.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatalf("committed row missing: %v", err)
	}
	if !got.Content.Allocated() {
		t.Fatal("committed content id not persisted to the row")
	}
	r, err := lob.OpenReader(ctx, db, &got, "Content")
	if err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(io.NewSectionReader(r, 0, int64(len(content))))
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if !bytes.Equal(all, content) {
		t.Fatal("committed content mismatch")
	}
}

// TestLOB_InTx_DropAtomic confirms DropTx deletes a row and its content together,
// and rolls both back on error.
func TestLOB_InTx_DropAtomic(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[ovdoc](db)

	// Seed a row with content (committed, outside any InTx).
	d := &ovdoc{}
	if err := repo.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	w, err := lob.OpenWriter(ctx, db, d, "Content")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteAt([]byte("bye"), 0); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()

	// Drop the content in a rolled-back InTx → the object stays.
	boom := errors.New("boom")
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		got, err := repo.Get(ctx, d.ID)
		if err != nil {
			return err
		}
		if err := lob.DropTx(ctx, tx, &got, "Content"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if n := scalarInt(t, db, "SELECT count(*) FROM ovdocs_content_objects"); n != 1 {
		t.Fatalf("after rolled-back DropTx, objects = %d, want 1 (kept)", n)
	}

	// Drop in a committed InTx → the object is gone.
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		got, err := repo.Get(ctx, d.ID)
		if err != nil {
			return err
		}
		return lob.DropTx(ctx, tx, &got, "Content")
	}); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, db, "SELECT count(*) FROM ovdocs_content_objects"); n != 0 {
		t.Fatalf("after committed DropTx, objects = %d, want 0", n)
	}
}

// TestLOB_InTx_CanceledContextRollsBack: when the caller's context is canceled
// inside the callback, InTx still rolls the transaction back, so the connection
// it pinned goes back to the pool clean. With a single-connection pool the next
// transaction runs on that same connection: it must start normally and must not
// see the rolled-back row.
func TestLOB_InTx_CanceledContextRollsBack(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	g, _ := sqlite.Native(db)
	g.SetMaxOpenConns(1)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	err := lob.InTx(cctx, db, func(tx *lob.Tx) error {
		d := &ovdoc{}
		if err := orm.NewRepo[ovdoc](tx.Session()).Create(cctx, d); err != nil {
			return err
		}
		w, err := lob.OpenWriterTx(cctx, tx, d, "Content")
		if err != nil {
			return err
		}
		if _, err := w.WriteAt([]byte("doomed"), 0); err != nil {
			return err
		}
		cancel()
		return cctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InTx err = %v, want context.Canceled", err)
	}

	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("next transaction on the pooled connection: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if n, err := orm.NewRepo[ovdoc](tx).Count(ctx); err != nil || n != 0 {
		t.Fatalf("rolled-back rows visible: n=%d err=%v", n, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, db, "SELECT count(*) FROM ovdocs_content_objects"); n != 0 {
		t.Fatalf("rolled-back content persisted: %d objects", n)
	}
}

// TestLOB_InTx_RollbackRestoresObjectID: a rolled-back InTx puts the row's
// object id back to its value before the transaction, so a retry with the same
// struct allocates afresh instead of writing into an object id the rollback
// freed (and that another row may have taken since).
func TestLOB_InTx_RollbackRestoresObjectID(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[ovdoc](db)
	d := &ovdoc{}
	if err := repo.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	write := func(tx *lob.Tx, row *ovdoc, p string) error {
		w, err := lob.OpenWriterTx(ctx, tx, row, "Content")
		if err != nil {
			return err
		}
		_, err = w.WriteAt([]byte(p), 0)
		return err
	}

	// A failed InTx allocates an object for d, then rolls back.
	boom := errors.New("boom")
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		if err := write(tx, d, "doomed"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if d.Content.Allocated() {
		t.Fatalf("after rollback, d.Content = %v, want unallocated", d.Content)
	}

	// Another row takes the rolled-back object id.
	other := &ovdoc{}
	if err := repo.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error { return write(tx, other, "other") }); err != nil {
		t.Fatal(err)
	}

	// The retry with the same struct allocates its own object.
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error { return write(tx, d, "mine") }); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if d.Content == other.Content {
		t.Fatalf("retry reused the other row's object %v", other.Content)
	}
	for _, c := range []struct {
		row  *ovdoc
		want string
	}{{other, "other"}, {d, "mine"}} {
		got, err := repo.Get(ctx, c.row.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, err := lob.ReadAll(ctx, db, &got, "Content")
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Fatalf("row %d content = %q, want %q", c.row.ID, b, c.want)
		}
	}

	// A rolled-back DropTx puts the cleared id back.
	before := d.Content
	if err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		if err := lob.DropTx(ctx, tx, d, "Content"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if d.Content != before {
		t.Fatalf("after rolled-back DropTx, d.Content = %v, want %v", d.Content, before)
	}
}

// TestLOB_InTx_RollbackRestoresIDAfterTwoWrites: a row whose content changes
// twice in one InTx gets back the object id it had before the transaction, not
// the one between the two changes.
func TestLOB_InTx_RollbackRestoresIDAfterTwoWrites(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	fresh, stored := &ovdoc{}, &ovdoc{}
	for _, d := range []*ovdoc{fresh, stored} {
		if err := orm.NewRepo[ovdoc](db).Create(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := lob.WriteFrom(ctx, db, stored, "Content", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	before := stored.Content

	boom := errors.New("boom")
	err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		for range 2 {
			if _, err := lob.WriteFromTx(ctx, tx, fresh, "Content", strings.NewReader("x")); err != nil {
				return err
			}
		}
		if err := lob.DropTx(ctx, tx, stored, "Content"); err != nil {
			return err
		}
		if _, err := lob.WriteFromTx(ctx, tx, stored, "Content", strings.NewReader("new")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if fresh.Content.Allocated() {
		t.Errorf("after rollback, the row without content has object id %d, want none", fresh.Content.ID())
	}
	if stored.Content != before {
		t.Errorf("after rollback, the row with content has object id %d, want %d", stored.Content.ID(), before.ID())
	}
	if b, err := lob.ReadAll(ctx, db, stored, "Content"); err != nil || string(b) != "old" {
		t.Errorf("content after rollback = %q, %v; want %q", b, err, "old")
	}
}

// TestLOB_InTx_ReadThenWriteUnderContention: InTx takes the write lock when it
// begins, so concurrent transactions that read a row and then write it each
// wait their turn under the busy timeout instead of failing to upgrade a read
// snapshot.
func TestLOB_InTx_ReadThenWriteUnderContention(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	seed := &ovdoc{}
	if err := orm.NewRepo[ovdoc](db).Create(ctx, seed); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	var start, done sync.WaitGroup
	start.Add(1)
	errs := make(chan error, workers)
	for range workers {
		done.Go(func() {
			start.Wait()
			errs <- lob.InTx(ctx, db, func(tx *lob.Tx) error {
				repo := orm.NewRepo[ovdoc](tx.Session())
				if _, err := repo.Count(ctx); err != nil {
					return err
				}
				time.Sleep(time.Millisecond) // widen the read-to-write window
				return repo.Create(ctx, &ovdoc{})
			})
		})
	}
	start.Done()
	done.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("read-then-write InTx failed: %v", err)
		}
	}
	if n, _ := orm.NewRepo[ovdoc](db).Count(ctx); n != workers+1 {
		t.Fatalf("rows = %d, want %d", n, workers+1)
	}
}
