package sqlite_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	_ "gosqlite.org/ext/regexp/auto" // global: registers the RE2 REGEXP operator on every connection
	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

type account struct {
	ID    int64
	Email string
}

func (account) TableName() string { return "accounts" }

// gosqlite registers scalar functions globally (via a connect hook), so a
// function like REGEXP works in a raw fragment with no further wiring.
func TestRegexp_WorksInQueryPredicate(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "rx.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.ExecContext(ctx, `CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"a@example.com", "b@example.org", "c@example.com"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO accounts(email) VALUES (?)`, e); err != nil {
			t.Fatal(err)
		}
	}

	got, err := query.Select[account](db).
		Where("email REGEXP ?", `^.*@example\.com$`).
		All(ctx)
	if err != nil {
		t.Fatalf("REGEXP query: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("REGEXP matched %d rows, want 2 (the .com addresses)", len(got))
	}
	for _, a := range got {
		if a.Email[len(a.Email)-4:] != ".com" {
			t.Errorf("unexpected match %q", a.Email)
		}
	}
}

// TestRegexp_Predicate: an anchored pattern filters through a GLOB prefix and
// REGEXP, an unanchored one through REGEXP alone, both select the matching rows,
// and the predicate composes with other column predicates.
func TestRegexp_Predicate(t *testing.T) {
	ctx := context.Background()
	rec := &sqlRecorder{}
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "rx2.db"), liteorm.WithObserver(rec))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT)`); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"a@example.com", "ab@example.com", "b@example.com", "a@example.org"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO accounts(email) VALUES (?)`, e); err != nil {
			t.Fatal(err)
		}
	}
	email := query.Col[string]("email")
	cases := []struct {
		pred query.Predicate
		glob bool
		want []string
	}{
		{sqlite.Regexp(email, `^a@`), true, []string{"a@example.com", "a@example.org"}},
		{sqlite.Regexp(email, `example\.org$`), false, []string{"a@example.org"}},
		{query.And(sqlite.Regexp(email, `^a@`), email.HasSuffix(".com")), true, []string{"a@example.com"}},
		{query.Not(sqlite.Regexp(email, `^a`)), true, []string{"b@example.com"}},
	}
	for _, c := range cases {
		rec.sql = nil
		got, err := query.Select[account](db).Filter(c.pred).OrderBy(query.Asc(query.Col[int64]("id"))).All(ctx)
		if err != nil {
			t.Fatalf("Regexp query: %v", err)
		}
		var emails []string
		for _, a := range got {
			emails = append(emails, a.Email)
		}
		if !slices.Equal(emails, c.want) {
			t.Errorf("matched %v, want %v", emails, c.want)
		}
		last := rec.sql[len(rec.sql)-1]
		if !strings.Contains(last, `"email" REGEXP ?`) || strings.Contains(last, "GLOB") != c.glob {
			t.Errorf("SQL %q: want REGEXP, GLOB=%v", last, c.glob)
		}
	}
}

// TestRegexp_RequiresFeature: on a dialect without FeatRegexp the query fails
// when it is built, before any SQL reaches the database.
func TestRegexp_RequiresFeature(t *testing.T) {
	db := openMemory(t)
	pg := liteorm.New(db.Querier(), sqlgen.Postgres)
	_, err := query.Select[account](pg).Filter(sqlite.Regexp(query.Col[string]("email"), "x")).All(context.Background())
	if err == nil {
		t.Fatal("Regexp built on a dialect without FeatRegexp")
	}
}
