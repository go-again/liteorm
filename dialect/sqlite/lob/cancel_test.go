package lob_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// TestLOB_CanceledAtAnyTime: whenever the context of a write ends, each row has its content
// and each content its row, the struct has the id that the row has, and a transaction has
// stored all or nothing.
func TestLOB_CanceledAtAnyTime(t *testing.T) {
	ctx := context.Background()
	content := bytes.Repeat([]byte("0123456789abcdef"), 20000)
	const points = 40
	for name, op := range map[string]struct {
		tx  bool
		run func(ctx context.Context, db *liteorm.DB, d *ovdoc) error
	}{
		"WriteFrom": {run: func(ctx context.Context, db *liteorm.DB, d *ovdoc) error {
			_, err := lob.WriteFrom(ctx, db, d, "Content", bytes.NewReader(content))
			return err
		}},
		"Drop": {run: func(ctx context.Context, db *liteorm.DB, d *ovdoc) error {
			return lob.Drop(ctx, db, d, "Content")
		}},
		"InTx": {tx: true, run: func(ctx context.Context, db *liteorm.DB, d *ovdoc) error {
			return lob.InTx(ctx, db, func(tx *lob.Tx) error {
				if _, err := lob.WriteFromTx(ctx, tx, d, "Content", bytes.NewReader(content)); err != nil {
					return err
				}
				return orm.NewRepo[ovdoc](tx.Session()).Create(ctx, &ovdoc{})
			})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var took time.Duration
			failed := 0
			for i := range points {
				for _, written := range []bool{false, true} {
					db := openDB(t)
					if err := orm.AutoMigrate[ovdoc](ctx, db); err != nil {
						t.Fatal(err)
					}
					repo := orm.NewRepo[ovdoc](db)
					d := &ovdoc{}
					if err := repo.Create(ctx, d); err != nil {
						t.Fatal(err)
					}
					if written || name == "Drop" {
						if _, err := lob.WriteFrom(ctx, db, d, "Content", bytes.NewReader([]byte("old"))); err != nil {
							t.Fatal(err)
						}
					}
					short, cancel := context.WithCancel(ctx)
					if took > 0 {
						cancel()
						short, cancel = context.WithTimeout(ctx, took*time.Duration(i)*3/(2*points))
					}
					begin := time.Now()
					err := op.run(short, db, d)
					if took == 0 {
						took = time.Since(begin)
					}
					cancel()
					if err != nil {
						failed++
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Errorf("point %d: %v", i, err)
						}
					}
					rows, rerr := repo.Find(ctx)
					if rerr != nil {
						t.Fatal(rerr)
					}
					if want := 1; len(rows) != want && !(op.tx && err == nil && len(rows) == 2) {
						t.Errorf("point %d: %d rows, error %v", i, len(rows), err)
					}
					objects := scalarInt(t, db, "SELECT count(*) FROM ovdocs_content_objects")
					held := int64(0)
					if rows[0].Content.Allocated() {
						held = 1
						if _, err := lob.Stat(ctx, db, &rows[0], "Content"); err != nil {
							t.Errorf("point %d: the row's content: %v", i, err)
						}
					}
					if objects != held {
						t.Errorf("point %d, had content %v, error %v: %d contents for %d rows that have one", i, written, err, objects, held)
					}
					if d.Content != rows[0].Content {
						t.Errorf("point %d, had content %v, error %v: the struct has %+v and the row %+v", i, written, err, d.Content, rows[0].Content)
					}
					if stats, ok := db.Stats(); ok && stats.InUse != 0 {
						t.Errorf("point %d: %d connections in use", i, stats.InUse)
					}
				}
			}
			t.Logf("%d of %d calls failed", failed, 2*points)
		})
	}
}
