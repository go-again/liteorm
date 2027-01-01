package conformance_test

import (
	"context"
	"errors"
	"runtime"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type fwOwner struct {
	ID    int64
	Name  string    `orm:"name,notnull,size:40"`
	Parts []*fwPart `orm:"fk:owner_id"`
}

func (fwOwner) TableName() string { return "fw_owners" }

type fwPart struct {
	ID      int64
	Name    string `orm:"name,notnull,size:40"`
	OwnerID *int64 `orm:"owner_id"`
}

func (fwPart) TableName() string { return "fw_parts" }

var errFailedWrite = errors.New("no such part")

// AfterCreate ends the call in the way that the name says.
func (p *fwPart) AfterCreate(context.Context, *orm.Event[fwPart]) error {
	switch p.Name {
	case "error":
		return errFailedWrite
	case "panic":
		panic(errFailedWrite)
	case "exit":
		runtime.Goexit()
	}
	return nil
}

// TestStructsAfterFailedHook: a hook that fails, panics or ends its goroutine rolls the call
// back, and leaves no key of a row that isn't there in the structs.
func TestStructsAfterFailedHook(t *testing.T) {
	ctx := context.Background()
	// run ends with the call, however that ends.
	run := func(f func() error) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = recover() }()
			_ = f()
		}()
		<-done
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			fwTables(t, b.db)
			for _, how := range []string{"error", "panic", "exit"} {
				parts := []*fwPart{{Name: "a"}, {Name: how}}
				run(func() error { return orm.NewRepo[fwPart](b.db).CreateMany(ctx, parts, 1) })
				if parts[0].ID != 0 || parts[1].ID != 0 {
					t.Errorf("CreateMany, %s: the structs have the keys %d and %d", how, parts[0].ID, parts[1].ID)
				}
				owner := &fwOwner{Name: "o", Parts: []*fwPart{{Name: "a"}, {Name: how}}}
				run(func() error { return orm.NewRepo[fwOwner](b.db).CreateWithRelations(ctx, owner) })
				if p := owner.Parts[0]; owner.ID != 0 || p.ID != 0 || p.OwnerID != nil {
					t.Errorf("CreateWithRelations, %s: the structs have the keys %d, %d and %v", how, owner.ID, p.ID, p.OwnerID)
				}
				for _, table := range []string{"fw_owners", "fw_parts"} {
					if n, err := query.Raw[int](ctx, b.db, "SELECT COUNT(*) FROM "+table); err != nil || n[0] != 0 {
						t.Errorf("%s: %v rows in %s, %v; want none", how, n, table, err)
					}
				}
			}
		})
	}
}

func fwTables(t *testing.T, db *liteorm.DB) {
	t.Helper()
	tables := []string{"fw_parts", "fw_owners"}
	dropTables(t, db, tables...)
	t.Cleanup(func() { dropTables(t, db, tables...) })
	if err := orm.AutoMigrateAll(context.Background(), db, []any{fwOwner{}, fwPart{}}); err != nil {
		t.Fatal(err)
	}
}
