package sqladapter

import (
	"context"
	"database/sql"
	"runtime"
	"testing"
	"time"

	"liteorm.org/internal/savepoint"
)

// The savepoints of a transaction are kept while something holds it, one set for all its
// adapters, and no longer.
func TestSharedSavepointsEndWithTheTransaction(t *testing.T) {
	kept := func() (n int) {
		shared.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	before := kept()
	func() {
		tx := new(sql.Tx)
		saves := new(savepoint.Stack)
		if sharedSaves(tx, saves) != saves || sharedSaves(tx, new(savepoint.Stack)) != saves {
			t.Fatal("the adapters of one transaction have savepoints of their own")
		}
		if sharedSaves(new(sql.Tx), new(savepoint.Stack)) == saves {
			t.Fatal("two transactions share their savepoints")
		}
		runtime.KeepAlive(tx)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for kept() != before {
		if ctx.Err() != nil {
			t.Fatalf("the savepoints of %d transactions are kept after they are gone", kept()-before)
		}
		runtime.GC()
		time.Sleep(time.Millisecond)
	}
}
