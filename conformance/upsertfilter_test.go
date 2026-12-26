package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ufKey is a key that a request claims, and that another may take over when it is old.
type ufKey struct {
	Key     string    `orm:"key,pk,size:50"`
	Hash    string    `orm:"request_hash,size:50"`
	Created time.Time `orm:"created_at,autocreatetime"`

	before, after int
}

func (ufKey) TableName() string { return "uf_keys" }

func (k *ufKey) BeforeCreate(context.Context, *orm.Event[ufKey]) error { k.before++; return nil }
func (k *ufKey) AfterCreate(context.Context, *orm.Event[ufKey]) error  { k.after++; return nil }

// ufDoc has a key the database assigns, codecs and a soft delete.
type ufDoc struct {
	ID      int64      `orm:"id,pk"`
	Slug    string     `orm:"slug,unique,size:50"`
	Version int64      `orm:"version"`
	Tags    []string   `orm:"tags,codec:json,size:200"`
	Seen    time.Time  `orm:"seen,codec:unixtime"`
	Deleted *time.Time `orm:"deleted_at,softdelete"`
}

func (ufDoc) TableName() string { return "uf_docs" }

type ufHold struct {
	ID   int64  `orm:"id,pk"`
	Slug string `orm:"slug,size:50"`
}

func (ufHold) TableName() string { return "uf_holds" }

var (
	ufCreated = query.Col[time.Time]("created_at")
	ufVersion = query.Col[int64]("version")
)

// ufUpserts are the Upsert methods of both front-ends.
func ufUpserts[T any](ctx context.Context) map[string]func(liteorm.Session, *T, query.OnConflictSpec) error {
	return map[string]func(liteorm.Session, *T, query.OnConflictSpec) error{
		"orm": func(s liteorm.Session, v *T, oc query.OnConflictSpec) error {
			return orm.NewRepo[T](s).Upsert(ctx, v, oc)
		},
		"query": func(s liteorm.Session, v *T, oc query.OnConflictSpec) error {
			return query.NewRepo[T](s).Upsert(ctx, v, oc)
		},
	}
}

// ufOlder is the upsert that takes a key over when it is older than a day at now.
func ufOlder(now time.Time) query.OnConflictSpec {
	return query.OnConflict("key").DoUpdate("request_hash", "created_at").Filter(ufCreated.Lt(now.Add(-24 * time.Hour)))
}

func hasConflictFilter(db *liteorm.DB) bool {
	return !db.Dialect().Features().Has(dialect.FeatOnDuplicateKey)
}

// TestUpsertFilter: an upsert updates the existing row when that meets the conditions, and
// else leaves it alone and says so with ErrNoRows, whether the row is read back or not and
// whatever the triggers of the table write.
func TestUpsertFilter(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "uf_keys", "uf_docs", "uf_holds", "cia_log")
			t.Cleanup(func() { dropTables(t, db, "uf_keys", "uf_docs", "uf_holds", "cia_log") })
			if err := orm.AutoMigrateAll(ctx, db, []any{ufKey{}, ufDoc{}, ufHold{}, ciaLog{}}); err != nil {
				t.Fatal(err)
			}
			if !hasConflictFilter(db) {
				for form, upsert := range ufUpserts[ufKey](ctx) {
					k := ufKey{Key: "a", Created: now}
					if err := upsert(db, &k, ufOlder(now)); !errors.Is(err, liteorm.ErrUnsupported) || k.before != 0 {
						t.Errorf("%s: %v after %d hooks; want ErrUnsupported and none", form, err, k.before)
					}
				}
				if n, err := query.Select[ufKey](db).Count(ctx); err != nil || n != 0 {
					t.Errorf("%d rows, %v; want none", n, err)
				}
				return
			}
			for _, triggers := range []bool{false, true} {
				if triggers {
					execAll(t, db, append(ciaTriggers(b.id, "uf_keys"), ciaTriggers(b.id, "uf_docs")...)...)
				}
				for form, upsert := range ufUpserts[ufKey](ctx) {
					ufKeys(t, db, form, upsert, now)
				}
				for form, upsert := range ufUpserts[ufDoc](ctx) {
					ufDocs(t, db, form, upsert, now)
				}
			}
		})
	}
}

// ufKeys upserts rows whose key the caller assigns, of which the statement returns none.
func ufKeys(t *testing.T, db *liteorm.DB, form string, upsert func(liteorm.Session, *ufKey, query.OnConflictSpec) error, now time.Time) {
	t.Helper()
	ctx := t.Context()
	execAll(t, db, "DELETE FROM uf_keys")
	check := func(what, hash string, created time.Time) {
		t.Helper()
		got, err := query.NewRepo[ufKey](db).Get(ctx, "a")
		if err != nil || got.Hash != hash || !got.Created.Equal(created) {
			t.Errorf("%s, %s: the row is %+v, %v; want %s of %s", form, what, got, err, hash, created)
		}
	}
	day := 24 * time.Hour
	for _, c := range []struct {
		hash string
		at   time.Time
		won  string
		is   error
	}{
		{"1", now, "1", nil},
		{"2", now.Add(time.Hour), "1", liteorm.ErrNoRows},
		{"3", now.Add(day), "1", liteorm.ErrNoRows}, // exactly a day old
		{"4", now.Add(day + time.Second), "4", nil},
		{"5", now.Add(day + 2*time.Second), "4", liteorm.ErrNoRows},
	} {
		// The zone of the time bound doesn't matter.
		k := ufKey{Key: "a", Hash: c.hash, Created: c.at.In(time.FixedZone("", 5*3600))}
		if err := upsert(db, &k, ufOlder(k.Created)); !errors.Is(err, c.is) {
			t.Errorf("%s, %s: %v; want %v", form, c.hash, err, c.is)
		}
		if k.Hash != c.hash || !k.Created.Equal(c.at) {
			t.Errorf("%s, %s: the struct changed to %+v", form, c.hash, k)
		}
		after := 0
		if c.is == nil {
			after = 1
		}
		if form == "orm" && (k.before != 1 || k.after != after) {
			t.Errorf("%s: hooks ran %d and %d times; want 1 and %d", c.hash, k.before, k.after, after)
		}
		at := now
		if c.won == "4" {
			at = now.Add(day + time.Second)
		}
		check(c.hash, c.won, at)
	}
	// The transaction goes on after it, and keeps what else it did.
	err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error {
		if err := upsert(tx, &ufKey{Key: "b", Hash: "b", Created: now}, ufOlder(now)); err != nil {
			return err
		}
		if err := upsert(tx, &ufKey{Key: "a", Hash: "x", Created: now}, ufOlder(now)); !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("%s, in a transaction: %v; want ErrNoRows", form, err)
		}
		return upsert(tx, &ufKey{Key: "c", Hash: "c", Created: now}, ufOlder(now))
	})
	n, countErr := query.Select[ufKey](db).Count(ctx)
	if err != nil || countErr != nil || n != 3 {
		t.Errorf("%s: %d rows after the transaction, %v, %v; want 3", form, n, err, countErr)
	}
}

// ufDocs upserts rows whose key the database assigns and the statement reads back.
func ufDocs(t *testing.T, db *liteorm.DB, form string, upsert func(liteorm.Session, *ufDoc, query.OnConflictSpec) error, now time.Time) {
	t.Helper()
	ctx := t.Context()
	execAll(t, db, "DELETE FROM uf_docs", "DELETE FROM uf_holds")
	tags, seen, slug := query.Col[[]string]("tags"), query.Col[time.Time]("seen"), query.Col[string]("slug")
	on := query.OnConflict("slug").DoUpdate("version", "tags", "seen")
	var id int64
	for _, c := range []struct {
		what    string
		version int64
		oc      query.OnConflictSpec
		takes   bool
	}{
		{"new", 1, on.Filter(ufVersion.Gt(100)), true},
		{"a newer version", 2, on.Filter(query.RawPredicate("? < ?", ufVersion, ufVersion.Proposed())), true},
		{"the same version", 2, on.Filter(query.RawPredicate("? < ?", ufVersion, ufVersion.Proposed())), false},
		{"two conditions, one false", 3, on.Filter(ufVersion.Eq(2), slug.Ne(form)), false},
		{"an or", 3, on.Filter(query.Or(ufVersion.Eq(7), slug.Eq(form))), true},
		{"codecs", 4, on.Filter(tags.Eq([]string{"v3"}), seen.Le(now)), true},
		{"codecs that differ", 5, on.Filter(tags.Eq([]string{"v3"})), false},
		{"a list of nothing", 5, on.Filter(ufVersion.In()), false},
		{"a list", 5, on.Filter(ufVersion.In(1, 4)), true},
		{"after an argument of Set", 6, query.OnConflict("slug").Set(ufVersion.Inc(1), tags.To([]string{"v6"})).Filter(ufVersion.Eq(5)), true},
		{"a subquery", 7, on.Filter(query.NotExists(query.Select[ufHold](db).Project("1").Filter(slug.EqCol(slug.Of("uf_docs"))))), true},
		{"a subquery of the table", 8, on.Filter(ufVersion.InQuery(query.Select[ufDoc](db).Project("MAX(version)").Filter(slug.Of("uf_docs").Eq(form)))), true},
	} {
		v := ufDoc{ID: 7777, Slug: form, Version: c.version, Tags: []string{fmt.Sprint("v", c.version)}, Seen: now}
		err := upsert(db, &v, c.oc)
		if c.takes && err != nil || !c.takes && !errors.Is(err, liteorm.ErrNoRows) {
			t.Errorf("%s, %s: %v; want it to take the row: %t", form, c.what, err, c.takes)
			continue
		}
		if id == 0 {
			id = v.ID
		}
		if want := map[bool]int64{true: id, false: 7777}[c.takes]; v.ID != want {
			t.Errorf("%s, %s: the key is %d, want %d", form, c.what, v.ID, want)
		}
		got, err := query.NewRepo[ufDoc](db).Get(ctx, id)
		if err != nil || (got.Version == c.version) != (c.takes || c.what == "the same version") {
			t.Errorf("%s, %s: the row is %+v, %v", form, c.what, got, err)
		}
	}
	hold := ufHold{Slug: form}
	if err := orm.NewRepo[ufHold](db).Create(ctx, &hold); err != nil {
		t.Fatal(err)
	}
	held := on.Filter(query.NotExists(query.Select[ufHold](db).Project("1").Filter(slug.EqCol(slug.Of("uf_docs")))))
	if err := upsert(db, &ufDoc{Slug: form, Version: 9, Seen: now}, held); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("%s, a subquery that finds a row: %v; want ErrNoRows", form, err)
	}

	// A soft-deleted row isn't the one it conflicts with, whatever the conditions say.
	docs := orm.NewRepo[ufDoc](db)
	if err := docs.Delete(ctx, &ufDoc{ID: id}); err != nil {
		t.Fatal(err)
	}
	v := ufDoc{Slug: form, Version: 1, Seen: now}
	if err := upsert(db, &v, on.Filter(ufVersion.Gt(100))); err != nil || v.ID == id || v.ID == 0 {
		t.Errorf("%s, over a soft-deleted row: %v, key %d; want a new row", form, err, v.ID)
	}
	if err := upsert(db, &ufDoc{Slug: form, Version: 2, Seen: now}, on.Filter(ufVersion.Gt(1))); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("%s, over the live row: %v; want ErrNoRows", form, err)
	}
	if n, err := docs.IncludeDeleted().Count(ctx); err != nil || n != 2 {
		t.Errorf("%s: %d rows, %v; want 2", form, n, err)
	}
	if err := orm.NewRepo[ufDoc](db).Where("version > ?", 0).Upsert(ctx, &v, held); err == nil || !strings.Contains(err.Error(), "conditions of its view") {
		t.Errorf("on a view with conditions: %v; want an error", err)
	}
}

// ufClaim takes the key of k over when nobody has it, or whoever had it is older than a
// day, and else returns the row of who has it.
func ufClaim(ctx context.Context, db *liteorm.DB, k ufKey) (winner ufKey, mine bool, err error) {
	retry := liteorm.RetryPolicy{Max: 20, Backoff: func(attempt int) time.Duration { return time.Duration(attempt) * time.Millisecond }}
	err = liteorm.TransactionRetry(ctx, db, retry, func(tx *liteorm.BoundTx) error {
		keys := query.NewRepo[ufKey](tx)
		winner, mine = k, true
		err := keys.Upsert(ctx, &winner, ufOlder(k.Created))
		if errors.Is(err, liteorm.ErrNoRows) {
			mine = false
			winner, err = keys.Get(ctx, k.Key)
		}
		return err
	})
	return winner, mine && err == nil, err
}

// ufClaimTwo is ufClaim in two statements, for a database without conditions in an upsert.
// It calls met after the first has met a row.
func ufClaimTwo(ctx context.Context, db *liteorm.DB, k ufKey, met func()) (winner ufKey, mine bool, err error) {
	keys, key := query.NewRepo[ufKey](db), query.Col[string]("key")
	for {
		mine, err = keys.InsertIfAbsent(ctx, &k, "key")
		if err != nil || mine {
			return k, mine, err
		}
		met()
		n, err := query.Update[ufKey](db).
			Set(query.Col[string]("request_hash").To(k.Hash), ufCreated.To(k.Created)).
			Filter(key.Eq(k.Key), ufCreated.Lt(k.Created.Add(-24*time.Hour))).Exec(ctx)
		if err != nil || n == 1 {
			return k, n == 1, err
		}
		// Somebody has it, unless the row was deleted since the insert met it.
		winner, err = keys.Get(ctx, k.Key)
		if !errors.Is(err, liteorm.ErrNoRows) {
			return winner, false, err
		}
	}
}

// TestUpsertFilterClaim: of callers that claim one old key at a time exactly one gets it,
// and each of the others the row of that one, also while a cleanup deletes old keys.
func TestUpsertFilterClaim(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "uf.db")) {
		t.Run(string(b.id), func(t *testing.T) {
			db := b.db
			dropTables(t, db, "uf_keys")
			t.Cleanup(func() { dropTables(t, db, "uf_keys") })
			if err := orm.AutoMigrate[ufKey](ctx, db); err != nil {
				t.Fatal(err)
			}
			claims := map[string]func(ufKey) (string, bool, error){
				"in two statements": func(k ufKey) (string, bool, error) {
					w, mine, err := ufClaimTwo(ctx, db, k, func() {})
					return w.Hash, mine, err
				},
			}
			if hasConflictFilter(db) {
				claims["with Filter"] = func(k ufKey) (string, bool, error) {
					w, mine, err := ufClaim(ctx, db, k)
					return w.Hash, mine, err
				}
				claims["with Filter alone"] = func(k ufKey) (string, bool, error) {
					err := orm.NewRepo[ufKey](db).Upsert(ctx, &k, ufOlder(k.Created))
					if errors.Is(err, liteorm.ErrNoRows) {
						return "", false, nil
					}
					return k.Hash, err == nil, err
				}
			}
			for name, claim := range claims {
				for round := range 12 {
					cleanup := round%2 == 1
					key := fmt.Sprint(name, round)
					if err := query.NewRepo[ufKey](db).Insert(ctx, &ufKey{Key: key, Hash: "old", Created: now.Add(-25 * time.Hour)}); err != nil {
						t.Fatal(err)
					}
					var wg sync.WaitGroup
					var mine atomic.Int32
					hashes := make([]string, 40)
					start := make(chan struct{})
					for i := range hashes {
						wg.Go(func() {
							<-start
							hash, won, err := claim(ufKey{Key: key, Hash: fmt.Sprint("caller ", i), Created: now})
							if err != nil {
								t.Errorf("%s: %v", name, err)
							}
							if hashes[i] = hash; won {
								mine.Add(1)
							}
						})
					}
					for i := 0; cleanup && i < 3; i++ {
						wg.Go(func() {
							<-start
							for range 5 {
								_, err := query.Delete[ufKey](db).Filter(ufCreated.Lt(now.Add(-24 * time.Hour))).Exec(ctx)
								if err != nil && !liteorm.IsRetryable(err) {
									t.Errorf("%s, cleanup: %v", name, err)
								}
							}
						})
					}
					close(start)
					wg.Wait()
					row, err := query.NewRepo[ufKey](db).Get(ctx, key)
					if err != nil || mine.Load() != 1 || !row.Created.Equal(now) {
						t.Errorf("%s, cleanup %t: %d callers got the key, the row is %+v, %v", name, cleanup, mine.Load(), row, err)
					}
					for i, hash := range hashes {
						if hash != row.Hash && hash != "" {
							t.Errorf("%s, cleanup %t: caller %d was told that %q has the key, not %q", name, cleanup, i, hash, row.Hash)
						}
					}
				}
			}
		})
	}
}

// TestClaimInTwoStatementsOfDeletedRow: a claim in two statements begins again when the old
// row that the first met is gone before the second.
func TestClaimInTwoStatementsOfDeletedRow(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "uf_keys")
			t.Cleanup(func() { dropTables(t, b.db, "uf_keys") })
			if err := orm.AutoMigrate[ufKey](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			keys := query.NewRepo[ufKey](b.db)
			if err := keys.Insert(ctx, &ufKey{Key: "a", Hash: "old", Created: now.Add(-25 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			met := 0
			winner, mine, err := ufClaimTwo(ctx, b.db, ufKey{Key: "a", Hash: "new", Created: now}, func() {
				if met++; met > 1 {
					return
				}
				if err := keys.Delete(ctx, "a"); err != nil {
					t.Fatal(err)
				}
			})
			if err != nil || !mine || winner.Hash != "new" || met != 1 {
				t.Errorf("%+v, %t, %v after meeting %d rows; want the key", winner, mine, err, met)
			}
		})
	}
}

// ufLocked reports whether another connection has to wait before it can delete the key.
func ufLocked(t *testing.T, b liveDB, key string) bool {
	t.Helper()
	ctx := t.Context()
	timeouts := map[conformance.BackendID][2]string{
		conformance.BackendSQLite:   {"PRAGMA busy_timeout = 100", "PRAGMA busy_timeout = 5000"},
		conformance.BackendPostgres: {"SET lock_timeout = '200ms'", "RESET lock_timeout"},
		conformance.BackendMySQL:    {"SET SESSION innodb_lock_wait_timeout = 1", "SET SESSION innodb_lock_wait_timeout = DEFAULT"},
		conformance.BackendMariaDB:  {"SET SESSION innodb_lock_wait_timeout = 1", "SET SESSION innodb_lock_wait_timeout = DEFAULT"},
		conformance.BackendMSSQL:    {"SET LOCK_TIMEOUT 200", "SET LOCK_TIMEOUT -1"},
	}[b.id]
	err := b.db.RunPinned(ctx, func(p *liteorm.DB) error {
		if _, err := p.ExecContext(ctx, timeouts[0]); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = p.ExecContext(ctx, timeouts[1]) }()
		return query.NewRepo[ufKey](p).Delete(ctx, key)
	})
	if err != nil && !errors.Is(err, liteorm.ErrLockTimeout) {
		t.Fatal(err)
	}
	return err != nil
}

// TestUpsertLeavesRowLocked: after an upsert whose conditions leave the row alone, nobody
// can delete the row until the transaction ends. After InsertIfAbsent has met a row that
// is so on every backend but Postgres.
func TestUpsertLeavesRowLocked(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "uf_keys")
			t.Cleanup(func() { dropTables(t, b.db, "uf_keys") })
			if err := orm.AutoMigrate[ufKey](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			for name, c := range map[string]struct {
				meet func(tx *liteorm.BoundTx, k *ufKey) (bool, error)
				held bool
			}{
				"Filter": {func(tx *liteorm.BoundTx, k *ufKey) (bool, error) {
					err := query.NewRepo[ufKey](tx).Upsert(ctx, k, ufOlder(now))
					if errors.Is(err, liteorm.ErrNoRows) {
						return false, nil
					}
					return true, err
				}, true},
				"InsertIfAbsent": {func(tx *liteorm.BoundTx, k *ufKey) (bool, error) {
					return query.NewRepo[ufKey](tx).InsertIfAbsent(ctx, k, "key")
				}, b.id != conformance.BackendPostgres},
			} {
				if name == "Filter" && !hasConflictFilter(b.db) {
					continue
				}
				// Other rows, so that the server has a reason to use the index.
				rows := make([]ufKey, 200)
				for i := range rows {
					rows[i] = ufKey{Key: fmt.Sprint(name, i), Hash: "winner", Created: now}
				}
				if err := query.NewRepo[ufKey](b.db).InsertMany(ctx, rows); err != nil {
					t.Fatal(err)
				}
				key := name + "100"
				err := liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
					if took, err := c.meet(tx, &ufKey{Key: key, Hash: "loser", Created: now}); err != nil || took {
						t.Errorf("%s: %t, %v; want it to leave the row", name, took, err)
					}
					if held := ufLocked(t, b, key); held != c.held {
						t.Errorf("%s: the row is locked: %t; want %t", name, held, c.held)
					}
					got, err := query.NewRepo[ufKey](tx).Get(ctx, key)
					if c.held && (err != nil || got.Hash != "winner") {
						t.Errorf("%s: %+v, %v; want the winner", name, got, err)
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
				if c.held && ufLocked(t, b, key) {
					t.Errorf("%s: the row is still locked after the transaction", name)
				}
			}
		})
	}
}
