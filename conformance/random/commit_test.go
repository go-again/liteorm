package random_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// Receipt is what a transaction stores to be found afterward.
type Receipt struct {
	ID int64 `orm:"id,pk,noauto"`
}

func (Receipt) TableName() string { return "cm_receipts" }

// commitHunt is a database with a table of receipts, and a handle on it that goes through p.
type commitHunt struct {
	tg  *target
	own *liteorm.DB
	db  *liteorm.DB
	p   *proxy
}

func newCommitHunt(t *testing.T, tg *target) *commitHunt {
	t.Helper()
	ctx := t.Context()
	own, err := tg.open(ctx, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = own.Close() })
	h := &commitHunt{tg: tg, own: own, p: newProxy(t, serverOf(t, tg.dsn))}
	if h.db, err = tg.dial(ctx, h.p.through(t, tg.dsn)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.db.Close() })
	if err := orm.AutoMigrate[Receipt](ctx, own); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *commitHunt) stored(t *testing.T, id int64) bool {
	t.Helper()
	_, err := orm.NewRepo[Receipt](h.own).Get(t.Context(), id)
	if err != nil && !liteorm.IsNoRows(err) {
		t.Fatal(err)
	}
	return err == nil
}

// serversOnly runs f on each target that is a server.
func serversOnly(t *testing.T, f func(t *testing.T, tg *target)) {
	t.Helper()
	for _, tg := range targets(t) {
		if tg.traits.name != "sqlite" {
			t.Run(tg.traits.name, func(t *testing.T) { f(t, tg) })
		}
	}
}

// TestCommitWithoutAnswer: when the connection breaks between a COMMIT and its answer, the
// error says that the result is unknown, and nothing runs the transaction again.
func TestCommitWithoutAnswer(t *testing.T) {
	serversOnly(t, func(t *testing.T, tg *target) {
		h := newCommitHunt(t, tg)
		ctx := t.Context()
		id := int64(0)
		for name, kind := range map[string]cutKind{"request": cutRequest, "answer": cutAnswer, "middle of the answer": cutMiddle} {
			t.Run(name, func(t *testing.T) {
				id++
				tx, err := h.db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := orm.NewRepo[Receipt](tx).Create(ctx, &Receipt{ID: id}); err != nil {
					t.Fatal(err)
				}
				h.p.arm(kind, 1, nil)
				err = tx.Commit(ctx)
				if !h.p.disarm() {
					t.Fatal("the connection wasn't broken")
				}
				if !errors.Is(err, liteorm.ErrUnknownResult) || liteorm.IsRetryable(err) {
					t.Errorf("Commit: %v, want it to match ErrUnknownResult and not to be retryable", err)
				}
				if got := h.stored(t, id); got != (kind != cutRequest) {
					t.Errorf("stored: %v", got)
				}

				id++
				runs := 0
				err = liteorm.TransactionRetry(ctx, h.db, liteorm.RetryPolicy{MaxAttempts: 3}, func(tx *liteorm.Tx) error {
					runs++
					err := orm.NewRepo[Receipt](tx).Create(ctx, &Receipt{ID: id})
					h.p.arm(kind, 1, nil)
					return err
				})
				h.p.disarm()
				if !errors.Is(err, liteorm.ErrUnknownResult) || runs != 1 {
					t.Errorf("TransactionRetry: %v after %d runs, want ErrUnknownResult after one", err, runs)
				}
			})
		}

		// A statement broke the connection, so no COMMIT is sent, and nothing is stored.
		t.Run("earlier statement", func(t *testing.T) {
			id++
			tx, err := h.db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			h.p.arm(cutAnswer, 1, nil)
			if err := orm.NewRepo[Receipt](tx).Create(ctx, &Receipt{ID: id}); err == nil {
				t.Fatal("the connection wasn't broken")
			}
			if err := tx.Commit(ctx); err == nil || errors.Is(err, liteorm.ErrUnknownResult) {
				t.Errorf("Commit: %v, want an error that doesn't match ErrUnknownResult", err)
			}
			if h.stored(t, id) {
				t.Error("the row is stored")
			}
		})
	})
}

// endSession ends a session of the server, if it is there.
func endSession(ctx context.Context, admin *liteorm.DB, tr *traits, id int64) error {
	kill := "KILL %d"
	if tr.name == "postgres" {
		kill = "SELECT pg_terminate_backend(%d)"
	}
	_, err := admin.Exec(ctx, fmt.Sprintf(kill, id))
	return err
}

// TestKilledCommit ends the session of a transaction at a random moment around its COMMIT. A
// Commit that returns nil has stored the work, and one that returns an error has not, unless
// the error says that the result is unknown.
func TestKilledCommit(t *testing.T) {
	seed := envInt("LITEORM_RANDOM_SEED", int(time.Now().UnixNano()%1_000_000))
	runs := envInt("LITEORM_RANDOM_KILLS", 40)
	serversOnly(t, func(t *testing.T, tg *target) {
		h := newCommitHunt(t, tg)
		ctx := t.Context()
		db, err := tg.dial(ctx, tg.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		sessionID := map[string]string{"postgres": "SELECT pg_backend_pid()", "mssql": "SELECT @@SPID"}[tg.traits.name]
		if sessionID == "" {
			sessionID = "SELECT CONNECTION_ID()"
		}
		r := rand.New(rand.NewPCG(uint64(seed), 7))
		count := map[string]int{}
		for id := int64(1); id <= int64(runs); id++ {
			tx, err := db.Begin(ctx)
			if err != nil {
				id-- // a connection of the pool that the last round ended
				continue
			}
			if err := orm.NewRepo[Receipt](tx).Create(ctx, &Receipt{ID: id}); err != nil {
				t.Fatalf("seed %d: Create: %v", seed, err)
			}
			session, err := query.Raw[int64](ctx, tx, sessionID)
			if err != nil {
				t.Fatalf("seed %d: the session: %v", seed, err)
			}
			killed := make(chan error, 1)
			wait, before := time.Duration(r.IntN(1500))*time.Microsecond, time.Duration(r.IntN(1500))*time.Microsecond
			go func() {
				time.Sleep(wait)
				killed <- endSession(context.WithoutCancel(ctx), h.own, &tg.traits, session[0])
			}()
			time.Sleep(before)
			err = tx.Commit(ctx)
			if err := <-killed; err != nil {
				t.Fatalf("seed %d: ending the sessions: %v", seed, err)
			}
			stored := h.stored(t, id)
			switch {
			case err == nil && !stored:
				t.Errorf("seed %d, run %d: Commit returned nil, and the row is not stored", seed, id)
			case err != nil && stored && !errors.Is(err, liteorm.ErrUnknownResult):
				t.Errorf("seed %d, run %d: Commit returned %v, and the row is stored", seed, id, err)
			}
			switch {
			case err == nil:
				count["committed"]++
			case !errors.Is(err, liteorm.ErrUnknownResult):
				count["refused: "+err.Error()]++
			case stored:
				count["unknown, stored"]++
			default:
				count["unknown, not stored"]++
			}
		}
		t.Logf("seed %d: %v", seed, count)
	})
}
