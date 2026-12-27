package conformance_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type rawSession struct {
	ID        string     `orm:"id,pk"`
	Kind      string     `orm:"kind"`
	Data      string     `orm:"data"`
	Offline   bool       `orm:"offline"`
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (rawSession) TableName() string { return "raw_session" }

// sessionOf is a condition on two members of the JSON in the data column.
func sessionOf(b liveDB, user, sid string) query.Predicate {
	member := map[conformance.BackendID]string{
		conformance.BackendSQLite:   "json_extract(data, '$.%')",
		conformance.BackendPostgres: "data::jsonb ->> '%'",
		conformance.BackendMSSQL:    "JSON_VALUE(data, '$.%')",
	}[b.id]
	if member == "" {
		member = "json_unquote(json_extract(data, '$.%'))"
	}
	text := func(key string) string { return strings.Replace(member, "%", key, 1) }
	return query.RawPredicate(text("sub")+" = ? AND "+text("sid")+" = ?", user, sid)
}

func TestRawPredicate(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "raw_session")
			if err := orm.AutoMigrate[rawSession](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			repo := orm.NewRepo[rawSession](b.db)
			for _, s := range []rawSession{
				{ID: "a", Kind: "code", Data: `{"sub":"u1","sid":"s1"}`},
				{ID: "b", Kind: "refresh", Data: `{"sub":"u1","sid":"s1"}`, Offline: true},
				{ID: "c", Kind: "refresh", Data: `{"sub":"u1","sid":"s2"}`},
				{ID: "d", Kind: "other", Data: `{"sub":"u1","sid":"s1"}`},
			} {
				if err := repo.Create(ctx, &s); err != nil {
					t.Fatal(err)
				}
			}
			id := query.Col[string]("id")
			find := func(ps ...query.Predicate) string {
				t.Helper()
				rows, err := repo.Filter(ps...).OrderBy(query.Asc(id)).Find(ctx)
				if err != nil {
					t.Error(err)
				}
				var ids strings.Builder
				for _, r := range rows {
					ids.WriteString(r.ID)
				}
				return ids.String()
			}

			// One value in a select, an update and a delete.
			inSession := query.And(query.Col[string]("kind").In("code", "refresh"), sessionOf(b, "u1", "s1"))
			rows, err := query.Select[rawSession](b.db).Filter(inSession).OrderBy(query.Asc(id)).All(ctx)
			if err != nil || len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" {
				t.Fatalf("select: %v, %v", rows, err)
			}
			err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.Tx) error {
				n, err := query.Update[rawSession](tx).Set(query.Col[string]("kind").To("ended")).
					Filter(inSession, query.Col[bool]("offline").Eq(true)).Exec(ctx)
				if err != nil || n != 1 {
					t.Errorf("update: %d rows, %v", n, err)
				}
				n, err = query.Delete[rawSession](tx).Filter(inSession).Exec(ctx)
				if err != nil || n != 1 {
					t.Errorf("delete: %d rows, %v", n, err)
				}
				return errUndo
			})
			if !errors.Is(err, errUndo) {
				t.Fatal(err)
			}

			raw := query.RawPredicate
			var none []string
			for _, c := range []struct {
				name string
				got  string
				want string
			}{
				{"an OR inside stays inside", find(raw("id = ? OR id = ?", "a", "b"), id.Ne("a")), "b"},
				{"in Or, a list, a comment at the end", find(query.Or(raw("id IN ? -- some", []string{"a", "c"}), id.Eq("d"))), "acd"},
				{"in Not", find(query.Not(raw("id IN ? OR id = 'd'", []string{"a", "c"}))), "b"},
				{"numbering", find(id.Ne("a"), raw("id <> ?", "b"), query.Or(id.Eq("c"), raw("id IN (?)", []string{"a", "b"}), id.Eq("d"))), "cd"},
				{"IN of nothing", find(raw("id IN ?", none)), ""},
				{"NOT IN of nothing", find(raw("id NOT IN ?", none)), "abcd"},
				{"a ? in a literal", find(raw("id <> '?' AND id = ?", "a")), "a"},
				{"in a subquery", find(id.InSubquery(query.Select[rawSession](b.db).Project("id").Filter(raw("id > ?", "b"))), id.Ne("d")), "c"},
			} {
				if c.got != c.want {
					t.Errorf("%s: got %q, want %q", c.name, c.got, c.want)
				}
			}

			// The soft-delete scope holds for either side of the OR.
			if n, err := repo.Filter(raw("id = 'c' OR id = 'zz'")).DeleteMatching(ctx); err != nil || n != 1 {
				t.Errorf("DeleteMatching: %d rows, %v", n, err)
			}
			if got := find(raw("id = 'a' OR id = 'c'")); got != "a" {
				t.Errorf("with a deleted row: %q", got)
			}
			got := rawSession{ID: "new", Kind: "new", Data: "{}"}
			if created, err := repo.Filter(raw("id = ? OR id = ?", "zz", "d")).FirstOrCreate(ctx, &got); err != nil || created || got.ID != "d" {
				t.Errorf("FirstOrCreate: %q, created %t, %v", got.ID, created, err)
			}

			// A filter that matches every row doesn't let a write through.
			for name, p := range map[string]query.Predicate{
				"NOT IN of nothing":      raw("id NOT IN ?", none),
				"Not of IN of nothing":   query.Not(raw("id IN ?", none)),
				"And of that":            query.And(raw("id NOT IN ?", none), query.And()),
				"Or with a row's filter": query.Or(id.Eq("a"), raw("id NOT IN ?", none)),
			} {
				_, delErr := query.Delete[rawSession](b.db).Filter(p).Exec(ctx)
				_, updErr := query.Update[rawSession](b.db).Set(query.Col[string]("kind").To("x")).Filter(p).Exec(ctx)
				_, softErr := repo.Filter(p).DeleteMatching(ctx)
				if !allUnfiltered(delErr, updErr, softErr) {
					t.Errorf("%s: %v, %v, %v; want ErrUnfilteredWrite", name, delErr, updErr, softErr)
				}
			}
			if _, err := repo.Filter(query.Or(raw("id = ? OR id = ?", "a"), id.Eq("a"))).Find(ctx); err == nil || !strings.Contains(err.Error(), "RawPredicate") {
				t.Errorf("an argument short: %v", err)
			}
			if n, err := query.Delete[rawSession](b.db).Filter(raw("1 = 1")).Exec(ctx); err != nil || n != 4 {
				t.Errorf("1 = 1: %d rows, %v", n, err)
			}
		})
	}
}

var errUndo = errors.New("undo")

func allUnfiltered(errs ...error) bool {
	return !slices.ContainsFunc(errs, func(err error) bool { return !errors.Is(err, query.ErrUnfilteredWrite) })
}

// TestRawPredicateOperator: ?? writes the jsonb operator, in a subquery too.
func TestRawPredicateOperator(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if !b.db.Dialect().Features().Has(dialect.FeatJSONB) {
			continue
		}
		dropTables(t, b.db, "raw_session")
		if err := orm.AutoMigrate[rawSession](ctx, b.db); err != nil {
			t.Fatal(err)
		}
		if err := orm.NewRepo[rawSession](b.db).Create(ctx, &rawSession{ID: "a", Data: `{"sub":"u"}`}); err != nil {
			t.Fatal(err)
		}
		has := func(key string) query.Predicate { return query.RawPredicate("data::jsonb ?? ?", key) }
		sub := query.Select[rawSession](b.db).Project("id").Filter(has("sub"))
		n, err := query.Select[rawSession](b.db).Filter(query.Col[string]("id").InSubquery(sub), query.Not(has("x"))).Count(ctx)
		if err != nil || n != 1 {
			t.Errorf("%d rows, %v", n, err)
		}
	}
}
