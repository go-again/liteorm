package lob_test

import (
	"context"
	"testing"

	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// TestLOB_List proves the storage-browser enumeration: after allocating two
// objects, List reports both in ascending id order with their logical sizes,
// independent of the rows that reference them.
func TestLOB_List(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	if err := orm.AutoMigrate[doc](ctx, db); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	repo := orm.NewRepo[doc](db)

	// An empty store lists nothing.
	if objs, err := lob.List[doc](ctx, db, "Content"); err != nil || len(objs) != 0 {
		t.Fatalf("empty List = %v (err %v); want 0 objects", objs, err)
	}

	sizes := map[int64]int64{}
	for _, payload := range [][]byte{[]byte("hello"), []byte("a-larger-body-here")} {
		d := &doc{}
		if err := repo.Create(ctx, d); err != nil {
			t.Fatal(err)
		}
		w, err := lob.OpenWriter(ctx, db, d, "Content")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.WriteAt(payload, 0); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		sizes[d.Content.ID()] = int64(len(payload))
	}

	objs, err := lob.List[doc](ctx, db, "Content")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objs) != 2 {
		t.Fatalf("List returned %d objects, want 2", len(objs))
	}
	for i, o := range objs {
		if i > 0 && o.ID <= objs[i-1].ID {
			t.Errorf("objects not in ascending id order: %+v", objs)
		}
		if want, ok := sizes[o.ID]; !ok || o.Size != want {
			t.Errorf("object id=%d size=%d, want %d", o.ID, o.Size, want)
		}
	}

	// Streaming iterator yields the same set, in order.
	var streamed []int64
	for o, err := range lob.Objects[doc](ctx, db, "Content") {
		if err != nil {
			t.Fatalf("Objects: %v", err)
		}
		streamed = append(streamed, o.ID)
	}
	if len(streamed) != 2 || streamed[0] >= streamed[1] {
		t.Errorf("Objects streamed %v, want 2 ascending ids", streamed)
	}

	// Keyset pagination: one object per page walks the whole set.
	page1, err := lob.ListAfter[doc](ctx, db, "Content", 0, 1)
	if err != nil || len(page1) != 1 {
		t.Fatalf("ListAfter page1 = %v (err %v); want 1", page1, err)
	}
	page2, err := lob.ListAfter[doc](ctx, db, "Content", page1[0].ID, 1)
	if err != nil || len(page2) != 1 {
		t.Fatalf("ListAfter page2 = %v (err %v); want 1", page2, err)
	}
	if page2[0].ID <= page1[0].ID {
		t.Errorf("second page id %d not after first %d", page2[0].ID, page1[0].ID)
	}
	if last, err := lob.ListAfter[doc](ctx, db, "Content", page2[0].ID, 1); err != nil || len(last) != 0 {
		t.Errorf("page past the end = %v (err %v); want empty", last, err)
	}
}
