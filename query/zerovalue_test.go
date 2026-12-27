package query

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// panicOf returns what run panics with, and "" if it doesn't.
func panicOf(run func()) (msg string) {
	defer func() {
		if p := recover(); p != nil {
			msg = fmt.Sprint(p)
		}
	}()
	run()
	return ""
}

// The zero value of a builder and of a Repo, declared or as a composite literal, takes
// clauses and copies like one bound to a session, and panics when it runs.
func TestZeroValues(t *testing.T) {
	ctx := t.Context()
	name := Col[string]("name")
	var sel SelectBuilder[tuser]
	sel.Where("id = ?", 1).Filter(name.Eq("x")).Distinct().DistinctOn(Name("id")).Having("1 = 1").
		Join("JOIN x ON true").Project("id").OrderBy(Asc(name)).GroupBy(Name("id")).Limit(1).Offset(1).
		ForUpdate().SkipLocked()
	var up UpdateBuilder[tuser]
	up.Set(name.To("x")).Where("id = ?", 1).Filter(name.Eq("x")).From("x")
	var del DeleteBuilder[tuser]
	del.Where("id = ?", 1).Filter(name.Eq("x"))
	var repo Repo[tuser]
	if err := repo.InsertMany(ctx, nil); err != nil {
		t.Errorf("InsertMany of nothing: %v", err)
	}
	if err := repo.UpsertMany(ctx, nil, OnConflict("id")); err != nil {
		t.Errorf("UpsertMany of nothing: %v", err)
	}
	if err := repo.Insert(ctx, nil); err == nil || err.Error() != "query: Insert: nil *query.tuser" {
		t.Errorf("Insert(nil): %v", err)
	}
	if repo != (Repo[tuser]{}) {
		t.Error("two zero Repos differ")
	}
	if runtime.GOOS == "windows" {
		return // go.dev/issue/81238: recovering from a nil dereference can end the process
	}
	for what, run := range map[string]func(){
		"All":              func() { _, _ = sel.All(ctx) },
		"All of a literal": func() { _, _ = (&SelectBuilder[tuser]{}).All(ctx) },
		"First":            func() { _, _ = sel.First(ctx) },
		"Count":            func() { _, _ = sel.Count(ctx) },
		"Iter":             func() { sel.Iter(ctx) },
		"Update":           func() { _, _ = up.Exec(ctx) },
		"Returning":        func() { _, _ = up.Returning(ctx) },
		"Delete":           func() { _, _ = del.Exec(ctx) },
		"Repo.Insert":      func() { _ = repo.Insert(ctx, &tuser{}) },
		"Repo.InsertMany":  func() { _ = repo.InsertMany(ctx, []tuser{{}}) },
		"Repo.Get":         func() { _, _ = repo.Get(ctx, 1) },
		"Repo.Find":        func() { _, _ = (&Repo[tuser]{}).Find(ctx) },
	} {
		if panicOf(run) == "" {
			t.Errorf("%s on a zero value didn't panic", what)
		}
	}
}

// A copy of a builder has the clauses it was made with, and those added to it are its own.
func TestBuilderValueCopy(t *testing.T) {
	b := Select[tuser](mockSession{d: sqlgen.SQLite}).Where("id > ?", 1)
	c := *b
	c.Where("id < ?", 9).Limit(3)
	b.OrderBy(Desc(Col[int64]("id")))
	want := `SELECT "users"."id", "users"."name", "users"."age", "users"."email" FROM "users" WHERE id > ?`
	if q, _, err := b.buildSQL(); err != nil || q != want+` ORDER BY "id" DESC` {
		t.Errorf("original: %q, %v", q, err)
	}
	if q, _, err := c.buildSQL(); err != nil || q != strings.Replace(want, "id > ?", "(id > ?) AND (id < ?)", 1)+" LIMIT 3" {
		t.Errorf("copy: %q, %v", q, err)
	}
}

// The generic types of two models convert to each other, as they have one underlying type,
// but a read or a write through the result would be of the wrong model.
func TestConvertedToAnotherModel(t *testing.T) {
	ctx := t.Context()
	fs := &fakeSession{d: sqlgen.Postgres}
	sel := (*SelectBuilder[pkOne])(Select[tuser](fs))
	del := (*DeleteBuilder[pkOne])(Delete[tuser](fs).Where("1 = 1"))
	up := (*UpdateBuilder[pkOne])(Update[tuser](&fakeSession{d: sqlgen.MSSQL}).Set(Col[string]("name").To("x")).Where("1 = 1"))
	repo := (*Repo[pkOne])(NewRepo[tuser](fs))
	for what, run := range map[string]func(){
		"All":   func() { _, _ = sel.All(ctx) },
		"First": func() { _, _ = sel.First(ctx) },
		"Iter": func() {
			for range sel.Iter(ctx) {
				break
			}
		},
		"Returning":        func() { _, _ = del.Returning(ctx) },
		"ReturningChanges": func() { _, _ = up.ReturningChanges(ctx) },
		"Repo.Insert":      func() { _ = repo.Insert(ctx, &pkOne{}) },
		"Repo.InsertMany":  func() { _ = repo.InsertMany(ctx, []pkOne{{}}) },
		"Repo.Upsert":      func() { _ = repo.Upsert(ctx, &pkOne{}, OnConflict("id")) },
		"Repo.UpsertMany":  func() { _ = repo.UpsertMany(ctx, []pkOne{{}}, OnConflict("id")) },
		"Repo.Update":      func() { _ = repo.Update(ctx, &pkOne{}) },
		"Repo.Get":         func() { _, _ = repo.Get(ctx, 1) },
	} {
		msg := panicOf(run)
		if !strings.Contains(msg, "a value of type query.pkOne where the model is query.tuser") {
			t.Errorf("%s panicked with %q", what, msg)
		}
	}
	if len(fs.queries) > 0 {
		t.Errorf("ran %q", fs.queries)
	}
}

// TestZeroPredicate: the zero value of a Predicate is an error of the statement that gets
// it, alone or inside another one, and no condition that is left out.
func TestZeroPredicate(t *testing.T) {
	var none Predicate
	name := Col[string]("name").Eq("x")
	for what, p := range map[string]Predicate{"alone": none, "And": And(name, none), "Or": Or(none, name), "Not": Not(none), "And of one": And(none)} {
		sess := &fakeSession{d: sqlgen.SQLite}
		_, err := Delete[tuser](sess).Filter(name, p).Exec(t.Context())
		if err == nil || !strings.HasPrefix(err.Error(), "query: a Predicate without a condition") {
			t.Errorf("Delete, %s: %v", what, err)
		}
		if _, err := Select[tuser](sess).Filter(p).All(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "query: a Predicate without a condition") {
			t.Errorf("Select, %s: %v", what, err)
		}
		if len(sess.queries) != 0 {
			t.Errorf("%s: ran %q", what, sess.queries)
		}
	}
}
