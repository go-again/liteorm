package lob_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"liteorm.org/dialect/sqlite/lob"
	"liteorm.org/orm"
)

// commitFault fails COMMIT with context.Canceled, after running it when landed.
func commitFault(landed bool) func(string) (error, bool) {
	return func(q string) (error, bool) {
		if q == "COMMIT" {
			return context.Canceled, landed
		}
		return nil, false
	}
}

// TestInTx_CommitErrorAfterItLanded: a COMMIT that took effect but reported an
// error leaves the struct's object ids as the committed rows hold them, for an
// allocation and for a drop, with a single-connection pool too.
func TestInTx_CommitErrorAfterItLanded(t *testing.T) {
	ctx := context.Background()
	db, faults := openFaulty(t)
	d := createDoc(t, db)
	dropped := &doc{Name: "dropped"}
	if err := orm.NewRepo[doc](db).Create(ctx, dropped); err != nil {
		t.Fatal(err)
	}
	if _, err := lob.WriteFrom(ctx, db, dropped, "Content", strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}

	faults.set(commitFault(true))
	fresh := &doc{Name: "fresh"}
	err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		if err := orm.NewRepo[doc](tx.Session()).Create(ctx, fresh); err != nil {
			return err
		}
		for _, row := range []*doc{d, fresh} {
			if _, err := lob.WriteFromTx(ctx, tx, row, "Content", strings.NewReader("hello")); err != nil {
				return err
			}
		}
		return lob.DropTx(ctx, tx, dropped, "Content")
	})
	faults.set(nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InTx err = %v, want COMMIT's error", err)
	}
	for _, row := range []*doc{d, fresh} {
		if !row.Content.Allocated() || persistedID(t, db, row) != row.Content.ID() {
			t.Errorf("%s: struct id %d, row id %d; want the committed id in both", row.Name, row.Content.ID(), persistedID(t, db, row))
			continue
		}
		if got, err := lob.ReadAll(ctx, db, row, "Content"); err != nil || string(got) != "hello" {
			t.Errorf("%s: ReadAll = %q, %v", row.Name, got, err)
		}
	}
	if dropped.Content.Allocated() || persistedID(t, db, dropped) != 0 {
		t.Errorf("dropped: struct id %d, row id %d; want none", dropped.Content.ID(), persistedID(t, db, dropped))
	}
}

// TestInTx_CommitErrorBeforeItLanded: a COMMIT that failed without taking
// effect restores the ids, whether it left the transaction open or SQLite had
// already rolled it back (as it does on a full disk).
func TestInTx_CommitErrorBeforeItLanded(t *testing.T) {
	for name, selfRolledBack := range map[string]bool{"transaction open": false, "transaction rolled back": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			db, faults := openFaulty(t)
			d := createDoc(t, db)
			kept := &doc{Name: "kept"}
			if err := orm.NewRepo[doc](db).Create(ctx, kept); err != nil {
				t.Fatal(err)
			}
			if _, err := lob.WriteFrom(ctx, db, kept, "Content", strings.NewReader("old")); err != nil {
				t.Fatal(err)
			}
			keptID := kept.Content.ID()

			faults.set(commitFault(false))
			fresh := &doc{Name: "fresh"}
			err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
				if err := orm.NewRepo[doc](tx.Session()).Create(ctx, fresh); err != nil {
					return err
				}
				for _, row := range []*doc{fresh, d} {
					if _, err := lob.WriteFromTx(ctx, tx, row, "Content", strings.NewReader("doomed")); err != nil {
						return err
					}
				}
				if err := lob.DropTx(ctx, tx, kept, "Content"); err != nil {
					return err
				}
				if selfRolledBack {
					_, err := tx.Session().ExecContext(ctx, "ROLLBACK")
					return err
				}
				return nil
			})
			faults.set(nil)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("InTx err = %v, want COMMIT's error", err)
			}
			if d.Content.Allocated() || fresh.Content.Allocated() || kept.Content.ID() != keptID {
				t.Errorf("ids after a failed COMMIT = %d, %d, %d; want 0, 0, %d", d.Content.ID(), fresh.Content.ID(), kept.Content.ID(), keptID)
			}
			if n := scalarInt(t, db, countDocObjects); n != 1 {
				t.Errorf("%d objects, want 1", n)
			}
		})
	}
}

// TestInTx_CommitErrorWithUnchangedField: a content field whose id the
// transaction did not change says nothing about whether the commit landed, so a
// field that did change decides, whether it was written first or last.
func TestInTx_CommitErrorWithUnchangedField(t *testing.T) {
	for name, landed := range map[string]bool{"landed": true, "not landed": false} {
		for order, unchangedFirst := range map[string]bool{"unchanged first": true, "unchanged last": false} {
			t.Run(name+"/"+order, func(t *testing.T) {
				ctx := context.Background()
				db, faults := openFaulty(t)
				fresh := createDoc(t, db)
				kept := &doc{Name: "kept"}
				if err := orm.NewRepo[doc](db).Create(ctx, kept); err != nil {
					t.Fatal(err)
				}
				if _, err := lob.WriteFrom(ctx, db, kept, "Content", strings.NewReader("old")); err != nil {
					t.Fatal(err)
				}
				rows := []*doc{fresh, kept}
				if unchangedFirst {
					rows = []*doc{kept, fresh}
				}

				faults.set(commitFault(landed))
				err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
					for _, row := range rows {
						if _, err := lob.WriteFromTx(ctx, tx, row, "Content", strings.NewReader("new")); err != nil {
							return err
						}
					}
					if !landed { // SQLite ended the transaction itself, so there is nothing to roll back
						_, err := tx.Session().ExecContext(ctx, "ROLLBACK")
						return err
					}
					return nil
				})
				faults.set(nil)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("InTx err = %v, want COMMIT's error", err)
				}
				if fresh.Content.Allocated() != landed || persistedID(t, db, fresh) != fresh.Content.ID() {
					t.Errorf("struct id %d, row id %d; want the same id, allocated: %v", fresh.Content.ID(), persistedID(t, db, fresh), landed)
				}
			})
		}
	}
}

// TestInTx_FailedRollbackRestoresIDs: when the callback fails and the ROLLBACK
// fails too, no COMMIT was sent, so the ids are restored without reading the
// rows back, which a database closed meanwhile would refuse.
func TestInTx_FailedRollbackRestoresIDs(t *testing.T) {
	ctx := context.Background()
	db, faults := openFaulty(t)
	d := createDoc(t, db)
	boom := errors.New("boom")
	err := lob.InTx(ctx, db, func(tx *lob.Tx) error {
		if _, err := lob.WriteFromTx(ctx, tx, d, "Content", strings.NewReader("doomed")); err != nil {
			return err
		}
		faults.failOn("ROLLBACK")
		if err := db.Close(); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx err = %v, want boom", err)
	}
	if d.Content.Allocated() {
		t.Errorf("object id = %d, want none", d.Content.ID())
	}
}
