package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
)

// endAt ends the context of a call at its n-th statement that reads or writes, or as its
// transaction commits.
type endAt struct {
	left   int
	commit bool
	cancel context.CancelFunc
}

func (o *endAt) BeforeQuery(ctx context.Context, ev *liteorm.QueryEvent) context.Context {
	if o.cancel == nil {
		return ctx
	}
	switch ev.Op {
	case liteorm.OpQuery, liteorm.OpExec:
		if o.left--; o.left == 0 {
			o.cancel()
		}
	case liteorm.OpCommit:
		if o.commit {
			o.cancel()
		}
	}
	return ctx
}

func (*endAt) AfterQuery(context.Context, *liteorm.QueryEvent) {}

// TestFailedAssociationWrite: a Replace or Detach that fails at any of its statements, or at
// its commit, leaves the links and the structs as they were.
func TestFailedAssociationWrite(t *testing.T) {
	ctx := context.Background()
	o := &endAt{}
	for _, b := range liveBackendsWith(t, t.TempDir()+"/failed.db", liteorm.WithObserver(o)) {
		t.Run(string(b.id), func(t *testing.T) {
			fwTables(t, b.db)
			parts := orm.NewRepo[fwPart](b.db)
			first, second := &fwOwner{Name: "first"}, &fwOwner{Name: "second"}
			for _, v := range []*fwOwner{first, second} {
				if err := orm.NewRepo[fwOwner](b.db).Create(ctx, v); err != nil {
					t.Fatal(err)
				}
			}
			// The first owner has x, the second has y, and z has none.
			x, y, z := &fwPart{Name: "x", OwnerID: &first.ID}, &fwPart{Name: "y", OwnerID: &second.ID}, &fwPart{Name: "z"}
			for _, p := range []*fwPart{x, y, z} {
				if err := parts.Create(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			assoc, err := orm.AssociationOf[fwOwner, fwPart](b.db, first, "Parts")
			if err != nil {
				t.Fatal(err)
			}
			state := func(p *fwPart) string {
				if p.OwnerID == nil {
					return p.Name + " of none"
				}
				return fmt.Sprintf("%s of %d", p.Name, *p.OwnerID)
			}
			for _, tc := range []struct {
				name  string
				write func(ctx context.Context) error
			}{
				{"Replace", func(ctx context.Context) error { return assoc.Replace(ctx, y, z) }},
				// y isn't the first owner's, so its row is read after x's is written.
				{"Detach", func(ctx context.Context) error { return assoc.Detach(ctx, x, y) }},
			} {
				var before []string
				for _, p := range []*fwPart{x, y, z} {
					before = append(before, state(p))
				}
				for at := 1; ; at++ {
					short, cancel := context.WithCancel(ctx)
					*o = endAt{left: at, commit: true, cancel: cancel}
					err := tc.write(short)
					committing := o.left > 0
					*o = endAt{}
					cancel()
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("%s whose context ended at statement %d: %v", tc.name, at, err)
					}
					for i, p := range []*fwPart{x, y, z} {
						row, err := parts.Get(ctx, p.ID)
						if err != nil {
							t.Fatal(err)
						}
						if state(p) != before[i] || state(&row) != before[i] {
							t.Errorf("%s whose context ended at statement %d: the struct is %s and the row %s, want %s", tc.name, at, state(p), state(&row), before[i])
						}
					}
					if committing {
						break
					}
				}
			}
		})
	}
}
