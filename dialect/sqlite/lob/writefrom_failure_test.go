package lob_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

var errClientGone = errors.New("client went away")

// abortingReader yields a few bytes, then cancels the caller's context and
// fails, as the body of an upload does when its client disconnects.
type abortingReader struct {
	cancel context.CancelFunc
	sent   bool
}

func (r *abortingReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "abcdefgh"), nil
	}
	r.cancel()
	return 0, errClientGone
}

func createDoc(t *testing.T, db *liteorm.DB) *doc {
	t.Helper()
	if err := orm.AutoMigrate[doc](context.Background(), db); err != nil {
		t.Fatal(err)
	}
	d := &doc{Name: "a"}
	if err := orm.NewRepo[doc](db).Create(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

func persistedID(t *testing.T, db *liteorm.DB, d *doc) int64 {
	t.Helper()
	got, err := orm.NewRepo[doc](db).Get(context.Background(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got.Content.ID()
}

const countDocObjects = "SELECT count(*) FROM docs_content_objects"

// TestWriteFrom_CancelledFirstWriteCleansUp: a first write that fails because
// the caller's context ended still frees its object and clears the row's id,
// so the row, the struct and the store agree and a retry allocates one object.
func TestWriteFrom_CancelledFirstWriteCleansUp(t *testing.T) {
	db := openDB(t)
	d := createDoc(t, db)
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := lob.WriteFrom(cctx, db, d, "Content", &abortingReader{cancel: cancel}); !errors.Is(err, errClientGone) {
		t.Fatalf("WriteFrom err = %v, want the reader's error", err)
	}
	if d.Content.Allocated() || persistedID(t, db, d) != 0 {
		t.Errorf("struct id %d, row id %d; want both unallocated", d.Content.ID(), persistedID(t, db, d))
	}
	if n := scalarInt(t, db, countDocObjects); n != 0 {
		t.Errorf("%d objects left behind, want 0", n)
	}

	if _, err := lob.WriteFrom(context.Background(), db, d, "Content", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	if n := scalarInt(t, db, countDocObjects); n != 1 {
		t.Errorf("after the retry: %d objects, want 1", n)
	}
	if got := persistedID(t, db, d); got != d.Content.ID() {
		t.Errorf("after the retry: row id %d, struct id %d", got, d.Content.ID())
	}
}

// TestRemote_WriteFromCancelledCleansUp: the same over a remote session.
func TestRemote_WriteFromCancelledCleansUp(t *testing.T) {
	db, srv := openRemote(t)
	d := createDoc(t, db)
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := lob.WriteFrom(cctx, db, d, "Content", &abortingReader{cancel: cancel}); !errors.Is(err, errClientGone) {
		t.Fatalf("WriteFrom err = %v, want the reader's error", err)
	}
	if d.Content.Allocated() || persistedID(t, db, d) != 0 || srv.Blobs("docs_content") != 0 {
		t.Errorf("struct id %d, row id %d, %d objects; want none", d.Content.ID(), persistedID(t, db, d), srv.Blobs("docs_content"))
	}
}

// TestWriteFrom_FailedCleanupReported: when the cleanup itself fails, its error
// is reported next to the write's, and the row, the struct and the store still
// agree: the field keeps its empty object, which the next write uses.
func TestWriteFrom_FailedCleanupReported(t *testing.T) {
	for name, stmt := range map[string]string{
		"clearing the row's id": `UPDATE "docs"`,
		"freeing the object":    `DELETE FROM`,
	} {
		t.Run(name, func(t *testing.T) {
			db, faults := openFaulty(t)
			d := createDoc(t, db)
			// Arm the fault only once the object is allocated and persisted.
			r := io.MultiReader(strings.NewReader("abcdefgh"), readerFunc(func([]byte) (int, error) {
				faults.failOn(stmt)
				return 0, errClientGone
			}))
			_, err := lob.WriteFrom(context.Background(), db, d, "Content", r)
			faults.set(nil)
			if !errors.Is(err, errClientGone) || !errors.Is(err, errInjected) {
				t.Errorf("err = %v, want the write's and the cleanup's errors", err)
			}
			if !d.Content.Allocated() || persistedID(t, db, d) != d.Content.ID() {
				t.Errorf("struct id %d, row id %d; want both to keep the object", d.Content.ID(), persistedID(t, db, d))
			}
			if n := scalarInt(t, db, countDocObjects); n != 1 {
				t.Errorf("%d objects, want 1", n)
			}
			if _, err := lob.WriteFrom(context.Background(), db, d, "Content", strings.NewReader("hello")); err != nil {
				t.Fatal(err)
			}
			got, err := lob.ReadAll(context.Background(), db, d, "Content")
			if err != nil || string(got) != "hello" {
				t.Errorf("ReadAll after the retry = %q, %v", got, err)
			}
			if n := scalarInt(t, db, countDocObjects); n != 1 {
				t.Errorf("after the retry: %d objects, want 1", n)
			}
		})
	}
}

// TestOpenWriter_FailedIDWriteFreesObject: when the new object's id cannot be
// written into the row, because the caller's context ends or the statement
// fails, the object is freed and the field stays unallocated.
func TestOpenWriter_FailedIDWriteFreesObject(t *testing.T) {
	for name, cancelCaller := range map[string]bool{"statement fails": false, "context ends": true} {
		t.Run(name, func(t *testing.T) {
			db, faults := openFaulty(t)
			d := createDoc(t, db)
			cctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			faults.set(func(q string) (error, bool) {
				if !strings.Contains(q, `UPDATE "docs"`) {
					return nil, false
				}
				if cancelCaller {
					cancel()
				}
				return errInjected, false
			})
			_, err := lob.OpenWriter(cctx, db, d, "Content")
			faults.set(nil)
			if !errors.Is(err, errInjected) {
				t.Fatalf("err = %v, want the injected fault", err)
			}
			if d.Content.Allocated() || persistedID(t, db, d) != 0 {
				t.Errorf("struct id %d, row id %d; want both unallocated", d.Content.ID(), persistedID(t, db, d))
			}
			if n := scalarInt(t, db, countDocObjects); n != 0 {
				t.Errorf("%d objects left behind, want 0", n)
			}
		})
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }
