package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type ctxRow struct {
	ID   int64
	Name string `orm:"name,size:40"`
}

func (ctxRow) TableName() string { return "ctx_rows" }

// slowScan is a destination that takes its time once it has said that it has begun.
type slowScan struct {
	begun chan struct{}
	time  time.Duration
}

func (s slowScan) Scan(any) error {
	close(s.begun)
	time.Sleep(s.time)
	return nil
}

func seedCtxRows(t *testing.T, db *liteorm.DB) *orm.Repo[ctxRow] {
	t.Helper()
	dropTables(t, db, "ctx_rows")
	t.Cleanup(func() { dropTables(t, db, "ctx_rows") })
	if err := orm.AutoMigrate[ctxRow](t.Context(), db); err != nil {
		t.Fatal(err)
	}
	repo := orm.NewRepo[ctxRow](db)
	var rows []*ctxRow
	for range 1500 {
		rows = append(rows, &ctxRow{Name: "seed"})
	}
	if err := repo.CreateInBatches(t.Context(), rows, 0); err != nil {
		t.Fatal(err)
	}
	return repo
}

// TestWriteAfterCancelledTransaction: once Rollback or Commit of a transaction whose context
// ended has returned, a write on the same pinned connection is not part of it.
func TestWriteAfterCancelledTransaction(t *testing.T) {
	ends := map[string]func(ctx context.Context, tx *liteorm.BoundTx) error{
		"rollback": func(ctx context.Context, tx *liteorm.BoundTx) error { return tx.Rollback(ctx) },
		"commit":   func(ctx context.Context, tx *liteorm.BoundTx) error { return tx.Commit(ctx) },
	}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			repo := seedCtxRows(t, b.db)
			// after runs a transaction that among leaves in some state, ends its context and
			// then the transaction, and writes on the handle.
			after := func(t *testing.T, end func(context.Context, *liteorm.BoundTx) error, among func(p *liteorm.DB, tx *liteorm.BoundTx) (undo func())) {
				t.Helper()
				var stored error
				if err := b.db.RunPinned(ctx, func(p *liteorm.DB) error {
					late, cancel := context.WithCancel(ctx)
					defer cancel()
					tx, err := p.Begin(late)
					if err != nil {
						return err
					}
					if err := orm.NewRepo[ctxRow](tx).Create(ctx, &ctxRow{Name: "cancelled"}); err != nil {
						return err
					}
					defer among(p, tx)()
					cancel()
					time.Sleep(time.Millisecond)
					_ = end(late, tx)
					stored = orm.NewRepo[ctxRow](p).Create(ctx, &ctxRow{Name: "next"})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				var want int64
				if stored == nil {
					want = 1
				}
				if n, err := repo.Where("name = ?", "next").Count(ctx); err != nil || n != want {
					t.Errorf("%d rows of the write after the transaction, %v; the write returned %v", n, err, stored)
				}
				if n, err := repo.Where("name = ?", "cancelled").Count(ctx); err != nil || n != 0 {
					t.Errorf("%d rows of the cancelled transaction, %v", n, err)
				}
				if _, err := query.Delete[ctxRow](b.db).Where("name <> ?", "seed").Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for name, end := range ends {
				t.Run(name+" while a row is scanned", func(t *testing.T) {
					after(t, end, func(_ *liteorm.DB, tx *liteorm.BoundTx) func() {
						rows, err := tx.QueryContext(ctx, "SELECT id FROM ctx_rows")
						if err != nil || !rows.Next() {
							t.Fatal(err)
						}
						s, scanned := slowScan{begun: make(chan struct{}), time: 100 * time.Millisecond}, make(chan struct{})
						go func() { defer close(scanned); _ = rows.Scan(s) }()
						<-s.begun
						return func() { <-scanned; _ = rows.Close() }
					})
				})
				t.Run(name+" among rows of the handle", func(t *testing.T) {
					for range 40 {
						after(t, end, func(p *liteorm.DB, _ *liteorm.BoundTx) func() {
							rows, err := p.QueryContext(ctx, "SELECT id FROM ctx_rows")
							if err != nil {
								return func() {} // the transaction has rows open
							}
							rows.Next()
							return func() { _ = rows.Close() }
						})
						if t.Failed() {
							break
						}
					}
				})
			}
			usable(t, b.db, "ctx_rows")
		})
	}
}

// TestErrorsAfterTransactionContext: when the context of a transaction has ended, the errors
// of its rows and its Commit are the context's, cancelled or past its deadline.
func TestErrorsAfterTransactionContext(t *testing.T) {
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			ctx := t.Context()
			seedCtxRows(t, b.db)
			for name, opts := range map[string]liteorm.TxOptions{"default": {}, "serializable": {IsoLevel: liteorm.IsoSerializable}, "read-only": {ReadOnly: true}} {
				for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
					t.Run(name+" "+want.Error(), func(t *testing.T) {
						late, cancel := context.WithCancel(ctx)
						if want == context.DeadlineExceeded {
							late, cancel = context.WithTimeout(ctx, 300*time.Millisecond)
						}
						defer cancel()
						tx, err := b.db.BeginTx(late, opts)
						if errors.Is(err, liteorm.ErrUnsupported) {
							t.Skip(err)
						}
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = tx.Rollback(ctx) }()
						rows, err := tx.QueryContext(ctx, "SELECT id FROM ctx_rows")
						if err != nil || !rows.Next() {
							t.Fatal(err)
						}
						defer func() { _ = rows.Close() }()
						if want == context.Canceled {
							cancel()
						}
						<-late.Done()
						time.Sleep(20 * time.Millisecond)
						// pgx ends nothing by itself, so there the rows may go on.
						ok := func(err error) bool {
							return errors.Is(err, want) || err == nil && b.db.Dialect().Name() == "postgres"
						}
						var id int64
						if err := rows.Scan(&id); !ok(err) {
							t.Errorf("Scan: %v", err)
						}
						rows.Next()
						if err := rows.Err(); !ok(err) {
							t.Errorf("Err: %v", err)
						}
						_ = rows.Close()
						if _, err := tx.ExecContext(ctx, "SELECT 1"); !ok(err) && !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("a statement: %v", err)
						}
						if _, err := tx.Begin(ctx); !ok(err) && !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("a nested transaction: %v", err)
						}
						if err := tx.Commit(late); !errors.Is(err, want) {
							t.Errorf("Commit: %v", err)
						}
					})
				}
			}
			usable(t, b.db, "ctx_rows")
		})
	}
}
