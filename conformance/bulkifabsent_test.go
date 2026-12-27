package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type biaBeat struct {
	ID        int64
	Hash      string     `orm:"hash,size:40,uniqueindex:bia_hash"`
	Code      string     `orm:"code,size:40,unique"`
	N         int64      `orm:"n,omitzero,default:7"`
	At        time.Time  `orm:"at,autocreatetime"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (biaBeat) TableName() string { return "bia_beats" }

// biaHooked records the elements its After hook ran for.
type biaHooked struct {
	ID   int64
	Hash string `orm:"hash,size:40,unique"`
}

func (biaHooked) TableName() string { return "bia_hooked" }

func (h *biaHooked) AfterCreate(ctx context.Context, _ *orm.Event[biaHooked]) error {
	if h.Hash == "fail" {
		return errors.New("refused")
	}
	seen, _ := ctx.Value(biaSeen{}).(*[]string)
	*seen = append(*seen, h.Hash)
	return nil
}

type biaSeen struct{}

// biaOwn has a key that the caller sets.
type biaOwn struct {
	Code string `orm:"code,pk,size:40"`
}

func (biaOwn) TableName() string { return "bia_own" }

// TestBulkIfAbsent: CreateInBatchesIfAbsent and InsertManyIfAbsent store the rows that aren't
// there and return how many those are, in one statement and in several, in a transaction, on
// a pinned connection, and beside a trigger that writes rows of its own.
func TestBulkIfAbsent(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			tables := []string{"bia_beats", "bia_hooked", "bia_own", "bia_log"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			if err := orm.AutoMigrateAll(ctx, b.db, []any{biaBeat{}, biaHooked{}, biaOwn{}}); err != nil {
				t.Fatal(err)
			}
			execAll(t, b.db, "CREATE TABLE bia_log (code VARCHAR(40))")
			const twice = "INSERT INTO bia_log (code) SELECT code FROM bia_own"
			switch b.id {
			case conformance.BackendPostgres:
				execAll(t, b.db, "CREATE OR REPLACE FUNCTION bia_trigger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN "+twice+"; RETURN NULL; END $$",
					"CREATE TRIGGER bia_after AFTER INSERT ON bia_own FOR EACH STATEMENT EXECUTE FUNCTION bia_trigger()")
			case conformance.BackendMSSQL:
				execAll(t, b.db, "CREATE TRIGGER bia_after ON bia_own AFTER INSERT AS BEGIN "+twice+" END")
			default:
				execAll(t, b.db, "CREATE TRIGGER bia_after AFTER INSERT ON bia_own FOR EACH ROW BEGIN INSERT INTO bia_log (code) VALUES ('a'), ('b'); END")
			}

			type insert = func(sess liteorm.Session, vs []biaBeat, cols ...string) (int64, error)
			for name, many := range map[string]insert{
				"orm": func(sess liteorm.Session, vs []biaBeat, cols ...string) (int64, error) {
					ps := make([]*biaBeat, len(vs))
					for i := range vs {
						ps[i] = &vs[i]
					}
					return orm.NewRepo[biaBeat](sess).CreateInBatchesIfAbsent(ctx, ps, 0, cols...)
				},
				"orm, batches of 2": func(sess liteorm.Session, vs []biaBeat, cols ...string) (int64, error) {
					ps := make([]*biaBeat, len(vs))
					for i := range vs {
						ps[i] = &vs[i]
					}
					return orm.NewRepo[biaBeat](sess).CreateInBatchesIfAbsent(ctx, ps, 2, cols...)
				},
				"query": func(sess liteorm.Session, vs []biaBeat, cols ...string) (int64, error) {
					for i := range vs {
						vs[i].At = time.Now()
					}
					return query.NewRepo[biaBeat](sess).InsertManyIfAbsent(ctx, vs, cols...)
				},
			} {
				t.Run(name, func(t *testing.T) {
					execAll(t, b.db, "DELETE FROM bia_beats")
					beats := func(from, to int) []biaBeat {
						var out []biaBeat
						for i := from; i < to; i++ {
							out = append(out, biaBeat{Hash: fmt.Sprint("h", i), Code: fmt.Sprint("c", i), N: int64(i % 3)})
						}
						return out
					}
					check := func(step string, got int64, err error, want int64, total int64) {
						t.Helper()
						if err != nil || got != want {
							t.Errorf("%s: %d, %v; want %d", step, got, err, want)
						}
						if n, err := query.Select[biaBeat](b.db).Count(ctx); err != nil || n != total {
							t.Errorf("%s: the table has %d rows, %v; want %d", step, n, err, total)
						}
					}
					n, err := many(b.db, nil, "hash")
					check("no rows", n, err, 0, 0)
					n, err = many(b.db, beats(0, 5), "hash")
					check("all new", n, err, 5, 5)
					n, err = many(b.db, beats(3, 9), "hash")
					check("some new", n, err, 4, 9)
					n, err = many(b.db, beats(0, 9), "hash")
					check("none new", n, err, 0, 9)
					err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) (err error) { n, err = many(tx, beats(8, 12), "hash"); return err })
					check("in a transaction", n, err, 3, 12)
					err = b.db.RunPinned(ctx, func(p *liteorm.DB) (err error) { n, err = many(p, beats(11, 13), "hash"); return err })
					check("pinned", n, err, 1, 13)
					n, err = many(b.db, beats(0, 3000), "hash")
					check("several statements", n, err, 2987, 3000)
					if n, err := query.Select[biaBeat](b.db).Filter(query.Col[int64]("n").Eq(7)).Count(ctx); err != nil || n != 1000 {
						t.Errorf("%d rows have the default, %v; want 1000", n, err)
					}

					// A soft-deleted row leaves its hash free where the index covers the live rows alone.
					execAll(t, b.db, "UPDATE bia_beats SET deleted_at = '2020-01-01 00:00:00', code = 'gone' WHERE hash = 'h1'")
					want := int64(1)
					if b.id == conformance.BackendMariaDB {
						want = 0
					}
					n, err = many(b.db, beats(0, 3), "hash")
					check("beside a deleted row", n, err, want, 3000+want)

					other := []biaBeat{{Hash: "new", Code: "c5"}} // conflicts on another key
					switch n, err := many(b.db, other, "hash"); b.id {
					case conformance.BackendMySQL, conformance.BackendMariaDB:
						check("another key", n, err, 0, 3000+want)
					default:
						if !errors.Is(err, liteorm.ErrUnique) || n != 0 {
							t.Errorf("another key: %d, %v; want ErrUnique", n, err)
						}
					}
					n, err = many(b.db, other)
					if b.id == conformance.BackendMSSQL {
						if err == nil {
							t.Error("SQL Server took no conflict column")
						}
						return
					}
					check("without columns", n, err, 0, 3000+want)
					n, err = many(b.db, []biaBeat{{Hash: "x", Code: "x1"}, {Hash: "x", Code: "x2"}, {Hash: "y", Code: "y"}}, "hash")
					check("a row given twice", n, err, 2, 3002+want)
				})
			}

			t.Run("trigger", func(t *testing.T) {
				for i := range 2 {
					n, err := query.NewRepo[biaOwn](b.db).InsertManyIfAbsent(ctx, []biaOwn{{"a"}, {fmt.Sprint(i)}, {fmt.Sprint("x", i)}}, "code")
					if want := int64(3 - i); err != nil || n != want {
						t.Errorf("%d, %v; want %d", n, err, want)
					}
				}
				if n, err := orm.NewRepo[biaOwn](b.db).CreateInBatchesIfAbsent(ctx, []*biaOwn{{"a"}, {"b"}}, 0, "code"); err != nil || n != 1 {
					t.Errorf("orm: %d, %v; want 1", n, err)
				}
			})

			t.Run("hooks", func(t *testing.T) {
				var seen []string
				ctx := context.WithValue(ctx, biaSeen{}, &seen)
				repo := orm.NewRepo[biaHooked](b.db)
				if n, err := repo.CreateInBatchesIfAbsent(ctx, []*biaHooked{{Hash: "a"}, {Hash: "b"}}, 0, "hash"); err != nil || n != 2 {
					t.Fatalf("%d, %v; want 2", n, err)
				}
				vs := []*biaHooked{{Hash: "b"}, {Hash: "c"}, {Hash: "c"}, {Hash: "d"}}
				if n, err := repo.CreateInBatchesIfAbsent(ctx, vs, 3, "hash"); err != nil || n != 2 {
					t.Errorf("%d, %v; want 2", n, err)
				}
				if want := []string{"a", "b", "c", "d"}; !slices.Equal(seen, want) {
					t.Errorf("the After hook ran for %v, want %v", seen, want)
				}
				if vs[0].ID != 0 || vs[1].ID == 0 || vs[2].ID != 0 || vs[3].ID == 0 {
					t.Errorf("the keys are %d, %d, %d and %d; want those of c and d alone", vs[0].ID, vs[1].ID, vs[2].ID, vs[3].ID)
				}
				vs = []*biaHooked{{Hash: "e"}, {Hash: "fail"}}
				if n, err := repo.CreateInBatchesIfAbsent(ctx, vs, 0, "hash"); err == nil || n != 0 || vs[0].ID != 0 {
					t.Errorf("a failing hook: %d, %v, key %d; want an error and neither count nor key", n, err, vs[0].ID)
				}
				if n, err := repo.Count(ctx); err != nil || n != 4 {
					t.Errorf("%d rows, %v; want 4, since the failed call left none", n, err)
				}
			})
		})
	}
}

// TestBulkIfAbsentConcurrent: of callers that insert the same rows at the same time each row
// is counted by the one that stored it.
func TestBulkIfAbsentConcurrent(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "bia_beats")
			t.Cleanup(func() { dropTables(t, b.db, "bia_beats") })
			if err := orm.AutoMigrate[biaBeat](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			const callers, rounds, size = 8, 10, 40
			for round := range rounds {
				var stored atomic.Int64
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i := range callers {
					vs, ps := make([]biaBeat, size), make([]*biaBeat, size)
					for j := range vs {
						hash := fmt.Sprint("r", round, "-", j)
						code := fmt.Sprint(hash, " ", i) // the caller's own: a conflict there is an error
						vs[j], ps[j] = biaBeat{Hash: hash, Code: code, N: 1, At: time.Now()}, &biaBeat{Hash: hash, Code: code, N: 1}
					}
					wg.Go(func() {
						<-start
						var n int64
						var err error
						if i%2 == 0 {
							n, err = orm.NewRepo[biaBeat](b.db).CreateInBatchesIfAbsent(ctx, ps, 0, "hash")
						} else {
							n, err = query.NewRepo[biaBeat](b.db).InsertManyIfAbsent(ctx, vs, "hash")
						}
						if err != nil {
							t.Errorf("caller %d: %v", i, err)
						}
						stored.Add(n)
					})
				}
				close(start)
				wg.Wait()
				if n := stored.Load(); n != size {
					t.Errorf("round %d: the callers counted %d rows, want %d", round, n, size)
				}
			}
		})
	}
}
