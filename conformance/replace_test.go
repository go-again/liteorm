package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// RpPost links to targets with a number, a word in a case-insensitive column and a value
// stored through a codec for a key, and owns two kinds of rows.
type RpPost struct {
	ID    int64    `orm:"id,pk,noauto"`
	Nums  []RpNum  `orm:"m2m:rp_post_nums"`
	Words []RpWord `orm:"m2m:rp_post_words"`
	Paths []RpPath `orm:"m2m:rp_post_paths"`
	Parts []RpPart `orm:"fk:post_id"`
	Marks []RpMark `orm:"fk:post_id"`
}

type RpNum struct {
	ID int64 `orm:"id,pk,noauto"`
}

type RpWord struct {
	Word string `orm:"word,pk,size:40"`
}

type RpPath struct {
	Path []int `orm:"path,pk,size:60,codec:json"`
}

// RpPart can't exist without its post, and RpMark can.
type RpPart struct {
	ID     int64 `orm:"id,pk,noauto"`
	PostID int64 `orm:"post_id"`
}

type RpMark struct {
	ID     int64  `orm:"id,pk,noauto"`
	PostID *int64 `orm:"post_id"`
}

func (RpPost) TableName() string { return "rp_posts" }
func (RpNum) TableName() string  { return "rp_nums" }
func (RpWord) TableName() string { return "rp_words" }
func (RpPath) TableName() string { return "rp_paths" }
func (RpPart) TableName() string { return "rp_parts" }
func (RpMark) TableName() string { return "rp_marks" }

// rowCounter records the rows each UPDATE and DELETE on a table touched.
type rowCounter struct {
	mu   sync.Mutex
	rows map[string]int64
}

func (*rowCounter) BeforeQuery(ctx context.Context, _ *liteorm.QueryEvent) context.Context {
	return ctx
}

func (c *rowCounter) AfterQuery(_ context.Context, ev *liteorm.QueryEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if verb, _, _ := strings.Cut(ev.SQL, " "); ev.Op == liteorm.OpExec {
		c.rows[verb] += ev.Rows
	}
}

func (c *rowCounter) take() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	got := c.rows
	c.rows = map[string]int64{}
	return got
}

// TestReplaceAllBackends: Replace detaches the targets that aren't in the list and links
// the missing ones, and writes no row of a target that stays, for keys compared by the
// database and for more targets than one statement can bind.
func TestReplaceAllBackends(t *testing.T) {
	count := &rowCounter{rows: map[string]int64{}}
	for _, b := range liveBackendsWith(t, filepath.Join(t.TempDir(), "replace.db"), liteorm.WithObserver(count)) {
		t.Run(string(b.id), func(t *testing.T) {
			// A text column that holds "Go" and "go" equal.
			ci := "VARCHAR(40)"
			switch b.id {
			case conformance.BackendSQLite:
				ci += " COLLATE NOCASE"
			case conformance.BackendPostgres:
				execAll(t, b.db, "DROP TABLE IF EXISTS rp_post_words", "DROP COLLATION IF EXISTS rp_ci",
					"CREATE COLLATION rp_ci (provider = icu, locale = 'und-u-ks-level2', deterministic = false)")
				t.Cleanup(func() {
					execAll(t, b.db, "DROP TABLE IF EXISTS rp_post_words", "DROP COLLATION IF EXISTS rp_ci")
				})
				ci += " COLLATE rp_ci"
			}
			tables := []string{"rp_post_nums", "rp_post_words", "rp_post_paths", "rp_parts", "rp_marks"}
			dropTables(t, b.db, tables...)
			t.Cleanup(func() { dropTables(t, b.db, tables...) })
			join := func(table, target, typ string) string {
				return fmt.Sprintf("CREATE TABLE %s (rp_post_id BIGINT NOT NULL, %s %s NOT NULL, note VARCHAR(10) DEFAULT 'new' NOT NULL, PRIMARY KEY (rp_post_id, %[2]s))", table, target, typ)
			}
			execAll(t, b.db, join("rp_post_nums", "rp_num_id", "BIGINT"), join("rp_post_words", "rp_word_id", ci),
				join("rp_post_paths", "rp_path_id", "VARCHAR(60)"),
				"CREATE TABLE rp_parts (id BIGINT NOT NULL PRIMARY KEY, post_id BIGINT NOT NULL)",
				"CREATE TABLE rp_marks (id BIGINT NOT NULL PRIMARY KEY, post_id BIGINT)")
			// Association.Count joins the targets, which have no tables here.
			linksOf := func(table string, post int) (n int, err error) {
				err = b.db.QueryRow(t.Context(), fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE rp_post_id = %d", table, post)).Scan(&n)
				return n, err
			}
			t.Run("number key", func(t *testing.T) {
				replaceKeepsLinks(t, b.db, count, "Nums", "rp_post_nums", "rp_num_id",
					func(n int, _ bool) *RpNum { return &RpNum{ID: int64(n) + 1} }, func(n int) string { return fmt.Sprint(n + 1) })
			})
			t.Run("case-insensitive key", func(t *testing.T) {
				replaceKeepsLinks(t, b.db, count, "Words", "rp_post_words", "rp_word_id",
					func(n int, again bool) *RpWord {
						if again { // the same key to the database
							return &RpWord{Word: fmt.Sprintf("WORD%d", n)}
						}
						return &RpWord{Word: fmt.Sprintf("word%d", n)}
					}, func(n int) string { return fmt.Sprintf("word%d", n) })
			})
			t.Run("codec key", func(t *testing.T) {
				replaceKeepsLinks(t, b.db, count, "Paths", "rp_post_paths", "rp_path_id",
					func(n int, _ bool) *RpPath { return &RpPath{Path: []int{n, 7}} }, func(n int) string { return fmt.Sprintf("[%d,7]", n) })
			})
			t.Run("stored another way", func(t *testing.T) {
				// Another program wrote the JSON with spaces, so the key's own value doesn't
				// find the row.
				execAll(t, b.db, "INSERT INTO rp_post_paths (rp_post_id, rp_path_id) VALUES (3, '[ 5, 7 ]'), (3, '[1,7]')")
				list := make([]*RpPath, 1000)
				for i := range list {
					list[i] = &RpPath{Path: []int{i + 1000, 7}}
				}
				post, err := orm.AssociationOf[RpPost, RpPath](b.db, &RpPost{ID: 3}, "Paths")
				if err != nil {
					t.Fatal(err)
				}
				if err := post.Replace(t.Context(), list...); err != nil {
					t.Fatal(err)
				}
				if n, err := linksOf("rp_post_paths", 3); err != nil || n != 1000 {
					t.Errorf("%d links, %v; want the 1000 of the list", n, err)
				}
			})
			t.Run("join table without a unique key", func(t *testing.T) {
				if b.id != conformance.BackendMySQL && b.id != conformance.BackendMariaDB && b.id != conformance.BackendMSSQL {
					t.Skip("the insert needs the key here")
				}
				execAll(t, b.db, "DROP TABLE rp_post_nums", "CREATE TABLE rp_post_nums (rp_post_id BIGINT NOT NULL, rp_num_id BIGINT NOT NULL, note VARCHAR(10) DEFAULT 'new' NOT NULL)")
				post, err := orm.AssociationOf[RpPost, RpNum](b.db, &RpPost{ID: 1}, "Nums")
				if err != nil {
					t.Fatal(err)
				}
				if err := post.Attach(t.Context(), &RpNum{ID: 1}, &RpNum{ID: 2}); err != nil {
					t.Fatal(err)
				}
				if err := post.Replace(t.Context(), &RpNum{ID: 2}, &RpNum{ID: 3}, &RpNum{ID: 3}); err != nil {
					t.Fatal(err)
				}
				if n, err := linksOf("rp_post_nums", 1); err != nil || n != 2 {
					t.Errorf("%d links, %v; want one each to 2 and 3", n, err)
				}
				execAll(t, b.db, "DROP TABLE rp_post_nums", join("rp_post_nums", "rp_num_id", "BIGINT"))
			})
			t.Run("has-many", func(t *testing.T) { replaceKeepsChildren(t, b.db, count) })
			t.Run("concurrent", func(t *testing.T) { replaceTakesTurns(t, b.db) })
		})
	}
}

// replaceKeepsLinks links targets to a post, marks the rows of the join table and replaces
// the set. target returns the target numbered n, spelled another way when again is set and
// the database holds both equal; key is how the database shows its key.
func replaceKeepsLinks[C any](t *testing.T, db *liteorm.DB, count *rowCounter, field, table, col string, target func(n int, again bool) *C, key func(n int) string) {
	ctx := context.Background()
	links := func(post int64) map[string]string {
		t.Helper()
		type link struct{ K, Note string }
		rows, err := query.RawWithMarkers[link](ctx, db, "SELECT CAST("+col+" AS CHAR(60)) AS k, note FROM "+table+" WHERE rp_post_id = ?", post)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range rows {
			out[strings.ToLower(strings.TrimSpace(r.K))] = r.Note
		}
		return out
	}
	targets := func(from, to int, again bool) []*C {
		var out []*C
		for n := from; n < to; n++ {
			out = append(out, target(n, again))
		}
		return out
	}
	for name, c := range map[string]struct{ linked, from, to int }{
		"one statement":      {linked: 5, from: 2, to: 8},
		"several statements": {linked: 1500, from: 300, to: 2400},
		"all stay":           {linked: 4, from: 0, to: 4},
		"none stays":         {linked: 4, from: 10, to: 12},
		"most go":            {linked: 1500, from: 0, to: 3},
		"none":               {linked: 5, from: 0, to: 0},
	} {
		t.Run(name, func(t *testing.T) {
			execAll(t, db, "DELETE FROM "+table)
			post, err := orm.AssociationOf[RpPost, C](db, &RpPost{ID: 1}, field)
			if err != nil {
				t.Fatal(err)
			}
			if err := post.Attach(ctx, targets(0, c.linked, false)...); err != nil {
				t.Fatal(err)
			}
			if err := orm.Attach(ctx, db, &RpPost{ID: 2}, field, targets(0, 2, false)...); err != nil {
				t.Fatal(err)
			}
			execAll(t, db, "UPDATE "+table+" SET note = 'old'")
			count.take()
			list := targets(c.from, c.to, true)
			if len(list) > 0 {
				list = append(list, target(c.to-1, false)) // twice
			}
			if err := post.Replace(ctx, list...); err != nil {
				t.Fatal(err)
			}
			if got, want := count.take()["DELETE"], int64(c.linked-max(0, min(c.to, c.linked)-min(c.from, c.linked))); got != want {
				t.Errorf("Replace deleted %d links, want %d", got, want)
			}
			want := map[string]string{}
			for n := c.from; n < c.to; n++ {
				want[key(n)] = "new"
				if n < c.linked {
					want[key(n)] = "old"
				}
			}
			if got := links(1); !maps.Equal(got, want) {
				t.Errorf("%d links, want %d\ngot  %.300v\nwant %.300v", len(got), len(want), got, want)
			}
			if got, want := links(2), map[string]string{key(0): "old", key(1): "old"}; !maps.Equal(got, want) {
				t.Errorf("another post's links = %v, want %v", got, want)
			}
		})
	}
}

// replaceKeepsChildren replaces the rows a post has, by a foreign key that is NOT NULL and
// by one that isn't.
func replaceKeepsChildren(t *testing.T, db *liteorm.DB, count *rowCounter) {
	ctx := context.Background()
	owners := func(table string) map[int64]int64 {
		t.Helper()
		type row struct {
			ID     int64
			PostID int64
		}
		rows, err := query.Raw[row](ctx, db, "SELECT id, COALESCE(post_id, 0) AS post_id FROM "+table)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int64]int64{}
		for _, r := range rows {
			out[r.ID] = r.PostID
		}
		return out
	}
	t.Run("NOT NULL key", func(t *testing.T) {
		execAll(t, db, "INSERT INTO rp_parts (id, post_id) VALUES (1, 1), (2, 1), (3, 2)")
		parts, err := orm.AssociationOf[RpPost, RpPart](db, &RpPost{ID: 1}, "Parts")
		if err != nil {
			t.Fatal(err)
		}
		count.take()
		third := &RpPart{ID: 3}
		if err := parts.Replace(ctx, &RpPart{ID: 1}, &RpPart{ID: 2}, third); err != nil {
			t.Fatalf("Replace that detaches nothing: %v", err)
		}
		if got, want := owners("rp_parts"), map[int64]int64{1: 1, 2: 1, 3: 1}; !maps.Equal(got, want) || third.PostID != 1 {
			t.Errorf("owners = %v and the struct's %d, want %v", got, third.PostID, want)
		}
		if n := count.take()["UPDATE"]; n != 1 {
			t.Errorf("Replace updated %d rows, want the one that was missing", n)
		}
		if err := parts.Replace(ctx, &RpPart{ID: 1}); !liteorm.IsNotNullViolation(err) {
			t.Errorf("Replace that detaches a part = %v, want a NOT NULL violation", err)
		}
		if got, want := owners("rp_parts"), map[int64]int64{1: 1, 2: 1, 3: 1}; !maps.Equal(got, want) {
			t.Errorf("owners after the failure = %v, want %v", got, want)
		}
	})
	t.Run("several statements", func(t *testing.T) {
		all := make([]*RpMark, 2400)
		for i := range all {
			all[i] = &RpMark{ID: int64(i + 1)}
		}
		if err := orm.NewRepo[RpMark](db).CreateMany(ctx, all, 0); err != nil {
			t.Fatal(err)
		}
		marks, err := orm.AssociationOf[RpPost, RpMark](db, &RpPost{ID: 1}, "Marks")
		if err != nil {
			t.Fatal(err)
		}
		if err := marks.Attach(ctx, all[:1500]...); err != nil {
			t.Fatal(err)
		}
		count.take()
		if err := marks.Replace(ctx, all[300:]...); err != nil {
			t.Fatal(err)
		}
		if n := count.take()["UPDATE"]; n != 300+900 {
			t.Errorf("Replace updated %d rows, want 300 detached and 900 attached", n)
		}
		for id, post := range owners("rp_marks") {
			want := int64(1)
			if id <= 300 {
				want = 0
			}
			if post != want {
				t.Fatalf("mark %d has post %d, want %d", id, post, want)
			}
		}
	})
}

// replaceTakesTurns replaces one post's links from several transactions at once. With
// each keeping what the other detaches, the calls take turns, and one set remains.
func replaceTakesTurns(t *testing.T, db *liteorm.DB) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	linked := func() []int64 {
		t.Helper()
		got, err := query.Raw[int64](ctx, db, "SELECT rp_num_id FROM rp_post_nums WHERE rp_post_id = 9 ORDER BY rp_num_id")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	replace := func(sess liteorm.Session, nums ...int64) error {
		a, err := orm.AssociationOf[RpPost, RpNum](sess, &RpPost{ID: 9}, "Nums")
		if err != nil {
			return err
		}
		targets := make([]*RpNum, len(nums))
		for i, n := range nums {
			targets[i] = &RpNum{ID: n}
		}
		return a.Replace(ctx, targets...)
	}
	for range 25 {
		if err := replace(db, 1, 2, 3); err != nil {
			t.Fatal(err)
		}
		sets := [][]int64{{1, 4}, {2, 5}, {3, 6}}
		errs := make([]error, len(sets))
		var wg sync.WaitGroup
		for i, set := range sets {
			wg.Go(func() {
				// MySQL sees a deadlock where one call inserts beside a row another waits for.
				errs[i] = liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 10}, func(tx *liteorm.Tx) error {
					return replace(tx, set...)
				})
			})
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("Replace(%v) beside two others = %v", sets[i], err)
			}
		}
		if got := linked(); !slices.ContainsFunc(sets, func(set []int64) bool { return slices.Equal(set, got) }) {
			t.Fatalf("links = %v, want one of %v", got, sets)
		}
	}
	// Two calls that each keep the child the other detaches.
	marks := func(sess liteorm.Session, ids ...int64) error {
		a, err := orm.AssociationOf[RpPost, RpMark](sess, &RpPost{ID: 9}, "Marks")
		if err != nil {
			return err
		}
		targets := make([]*RpMark, len(ids))
		for i, id := range ids {
			targets[i] = &RpMark{ID: id}
		}
		return a.Replace(ctx, targets...)
	}
	execAll(t, db, "DELETE FROM rp_marks", "INSERT INTO rp_marks (id) VALUES (1), (2), (3)")
	for range 25 {
		if err := marks(db, 1, 2); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() {
				errs[i] = liteorm.TransactionRetry(ctx, db, liteorm.RetryPolicy{MaxAttempts: 10}, func(tx *liteorm.Tx) error {
					return marks(tx, int64(i+1))
				})
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("Replace of the same post's children = %v", err)
		}
		got, err := query.Raw[int64](ctx, db, "SELECT id FROM rp_marks WHERE post_id = 9")
		if err != nil || len(got) != 1 {
			t.Fatalf("children = %v, %v; want one of the two", got, err)
		}
	}
	if !db.Dialect().Features().Has(dialect.FeatRowLocking) {
		return
	}
	// The second call waits for the first one's transaction, and sees its links.
	if err := replace(db, 1, 2); err != nil {
		t.Fatal(err)
	}
	first, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if err := replace(first, 1, 7); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- replace(db, 2, 8) }()
	select {
	case err := <-done:
		t.Fatalf("a second Replace ended with %v beside an open one", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the Replace that waited = %v", err)
	}
	if got := linked(); !slices.Equal(got, []int64{2, 8}) {
		t.Errorf("links = %v, want [2 8]", got)
	}
}
