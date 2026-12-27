package orm

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

type (
	vwDoc struct {
		ID    int64
		Name  string
		Body  string
		Notes []vwNote
	}
	vwNote struct {
		ID      int64
		VwDocID int64
	}
	vwOther struct {
		ID   int64
		Name string
	}
)

// vwBranch makes views of r with clauses that carry n, and returns what they run.
func vwBranch(ctx context.Context, r *Repo[vwDoc], n int) (string, error) {
	rec := &recordSession{d: sqlgen.SQLite}
	id := query.Col[int64]("id")
	v := r.Where(fmt.Sprintf("a%d", n)).Filter(id.Eq(int64(n))).
		Scopes(func(b *query.SelectBuilder[vwDoc]) *query.SelectBuilder[vwDoc] { return b.Where(fmt.Sprintf("s%d", n)) }).
		OrderBy(query.RawOrderTerm(fmt.Sprintf("o%d", n))).Limit(n).Offset(n)
	if n%2 == 0 {
		v = v.IncludeDeleted()
	}
	v.core.sess = rec
	if _, err := v.Find(ctx); err != nil {
		return "", err
	}
	w := r.Omit([]string{"Name", "Body"}[n%2])
	w.core.sess = rec
	if err := w.Create(ctx, &vwDoc{ID: 1}); err != nil {
		return "", err
	}
	bad := r.Preload(fmt.Sprintf("Nope%d", n))
	bad.core.sess = rec
	_, err := bad.Find(ctx)
	return fmt.Sprint(rec.stmts, rec.args, err), nil
}

// TestViewsAreIndependent: views made of one Repo, one after the other or at the same time,
// have its clauses and their own and none of each other's. Run it with -race.
func TestViewsAreIndependent(t *testing.T) {
	ctx := t.Context()
	// Three of each, so that a slice grown by append has room for one more.
	parent := NewRepo[vwDoc](&recordSession{d: sqlgen.SQLite}).
		Where("p1").Where("p2").Where("p3").
		Preload("Notes").Preload("Notes").Preload("Notes")
	const branches = 16
	want := make([]string, branches)
	for n := range want {
		var err error
		if want[n], err = vwBranch(ctx, parent, n); err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{"(p3)", fmt.Sprintf("(a%d)", n), fmt.Sprintf("(s%d)", n), fmt.Sprintf("o%d LIMIT %d OFFSET %d", n, n, n), fmt.Sprintf(`no relation "Nope%d"`, n)} {
			if !strings.Contains(want[n], part) {
				t.Fatalf("branch %d ran %s, without %q", n, want[n], part)
			}
		}
	}
	var wg sync.WaitGroup
	for n := range branches {
		for range 4 {
			wg.Go(func() {
				if got, err := vwBranch(ctx, parent, n); err != nil || got != want[n] {
					t.Errorf("branch %d ran %s, %v; alone it ran %s", n, got, err, want[n])
				}
			})
		}
	}
	wg.Wait()

	first, second := parent.Where("first"), parent.Where("second")
	for _, c := range []struct {
		view       *Repo[vwDoc]
		has, lacks string
	}{{first, "first", "second"}, {second, "second", "first"}, {parent, "p3", "first"}} {
		rec := &recordSession{d: sqlgen.SQLite}
		copied := *c.view // a copy is a view too
		copied.core.sess = rec
		if _, err := copied.Where("own").Find(ctx); err != nil {
			t.Fatal(err)
		}
		if q := rec.stmts[0]; !strings.Contains(q, c.has) || !strings.Contains(q, "own") || strings.Contains(q, c.lacks) {
			t.Errorf("a view ran %s, want %q in it and not %q", q, c.has, c.lacks)
		}
	}
}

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

// The zero value of a Repo, declared or as a composite literal, makes views and refuses
// what a bound one refuses before it needs the session, and panics when it runs.
func TestZeroRepo(t *testing.T) {
	ctx := t.Context()
	var repo Repo[vwDoc]
	view := (&Repo[vwDoc]{}).Where("x").OrderBy(query.RawOrderTerm("x")).Limit(1).Select("Name").Omit("Body").
		Preload("Notes").IncludeDeleted().Scopes()
	if err := repo.CreateInBatches(ctx, nil, 0); err != nil {
		t.Errorf("CreateInBatches of nothing: %v", err)
	}
	if err := repo.UpsertInBatches(ctx, nil, query.OnConflict("id"), 0); err != nil {
		t.Errorf("UpsertInBatches of nothing: %v", err)
	}
	for what, c := range map[string]struct {
		err  error
		want string
	}{
		"Create":          {repo.Create(ctx, nil), "orm: Create: nil *orm.vwDoc"},
		"CreateInBatches": {repo.CreateInBatches(ctx, []*vwDoc{nil}, 0), "orm: CreateInBatches: element 0 is a nil *orm.vwDoc"},
	} {
		if c.err == nil || c.err.Error() != c.want {
			t.Errorf("%s of nil: %v, want %q", what, c.err, c.want)
		}
	}
	if runtime.GOOS == "windows" {
		return // go.dev/issue/81238: recovering from a nil dereference can end the process
	}
	for what, run := range map[string]func(){
		"Create":          func() { _ = repo.Create(ctx, &vwDoc{}) },
		"CreateInBatches": func() { _ = repo.CreateInBatches(ctx, []*vwDoc{{}}, 0) },
		"Update":          func() { _ = repo.Update(ctx, &vwDoc{ID: 1}) },
		"Delete":          func() { _ = repo.Delete(ctx, &vwDoc{ID: 1}) },
		"Get":             func() { _, _ = repo.Get(ctx, 1) },
		"Find":            func() { _, _ = view.Find(ctx) },
		"Count":           func() { _, _ = repo.Count(ctx) },
	} {
		if panicOf(run) == "" {
			t.Errorf("%s on a zero Repo didn't panic", what)
		}
	}
}

// The cores of a Repo and an Association don't read or write through a pointer to another
// model.
func TestCoreOfAnotherModel(t *testing.T) {
	ctx, rec := t.Context(), &recordSession{d: sqlgen.SQLite}
	repo := &Repo[vwOther]{core: NewRepo[vwDoc](rec).core}
	v := &vwOther{ID: 1}
	for what, run := range map[string]func(){
		"Create":              func() { _ = repo.Create(ctx, v) },
		"CreateWithRelations": func() { _ = repo.CreateWithRelations(ctx, v) },
		"CreateIfAbsent":      func() { _, _ = repo.CreateIfAbsent(ctx, v, "id") },
		"CreateInBatches":     func() { _ = repo.CreateInBatches(ctx, []*vwOther{v}, 0) },
		"UpsertInBatches":     func() { _ = repo.UpsertInBatches(ctx, []*vwOther{v}, query.OnConflict("id"), 0) },
		"Upsert":              func() { _ = repo.Upsert(ctx, v, query.OnConflict("id")) },
		"Save":                func() { _ = repo.Save(ctx, v) },
		"Update":              func() { _ = repo.Update(ctx, v) },
		"Updates":             func() { _ = repo.Updates(ctx, v, "name") },
		"Delete":              func() { _ = repo.Delete(ctx, v) },
		"ForceDelete":         func() { _ = repo.ForceDelete(ctx, v) },
		"Restore":             func() { _ = repo.Restore(ctx, v) },
		"Get":                 func() { _, _ = repo.Get(ctx, 1) },
		"GetByKeys":           func() { _, _ = repo.GetByKeys(ctx, 1) },
		"First":               func() { _, _ = repo.First(ctx) },
		"Find":                func() { _, _ = repo.Find(ctx) },
	} {
		if msg := panicOf(run); !strings.Contains(msg, "a value of type orm.vwOther where the model is orm.vwDoc") {
			t.Errorf("%s panicked with %q", what, msg)
		}
	}
	notes, err := Assoc[vwDoc, vwNote](rec, "Notes", &vwDoc{ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if msg := panicOf(func() { _ = (*Association[vwDoc, vwOther])(notes).Append(ctx, v) }); !strings.Contains(msg, "a value of type orm.vwOther where the model is orm.vwNote") {
		t.Errorf("Append panicked with %q", msg)
	}
	if len(rec.stmts) > 0 {
		t.Errorf("ran %q", rec.stmts)
	}
}

// A scope can return a builder that it converted from another model's. No read or write
// uses its conditions, which name the columns of the other table.
func TestScopeConvertedFromAnotherModel(t *testing.T) {
	ctx, rec := t.Context(), &recordSession{d: sqlgen.SQLite}
	repo := NewRepo[vwDoc](rec).Scopes(func(*query.SelectBuilder[vwDoc]) *query.SelectBuilder[vwDoc] {
		return (*query.SelectBuilder[vwDoc])(query.Select[vwOther](rec).Where("id = ?", 1))
	})
	v := &vwDoc{ID: 1}
	for what, run := range map[string]func(){
		"Find":   func() { _, _ = repo.Find(ctx) },
		"Update": func() { _ = repo.Update(ctx, v) },
		"Delete": func() { _ = repo.Delete(ctx, v) },
		"Upsert": func() { _ = repo.Upsert(ctx, v, query.OnConflict("id")) },
	} {
		if msg := panicOf(run); !strings.Contains(msg, "a value of type orm.vwDoc where the model is orm.vwOther") {
			t.Errorf("%s panicked with %q", what, msg)
		}
	}
	if len(rec.stmts) > 0 {
		t.Errorf("ran %q", rec.stmts)
	}
}

// Types of two models don't convert to each other: the result would work on the table of the
// first with values of the second.
func TestTypesOfTwoModelsDontConvert(t *testing.T) {
	type sameFields vwDoc
	repo, assoc, event := reflect.TypeFor[*Repo[vwDoc]](), reflect.TypeFor[*Association[vwDoc, vwNote]](), reflect.TypeFor[*Event[vwDoc]]()
	for _, c := range []struct{ from, to reflect.Type }{
		{repo, reflect.TypeFor[*Repo[vwOther]]()},
		{repo, reflect.TypeFor[*Repo[sameFields]]()},
		{assoc, reflect.TypeFor[*Association[vwOther, vwNote]]()},
		{assoc, reflect.TypeFor[*Association[sameFields, vwNote]]()},
		{event, reflect.TypeFor[*Event[vwOther]]()},
		{event, reflect.TypeFor[*Event[sameFields]]()},
	} {
		if c.from.ConvertibleTo(c.to) || c.from.Elem().ConvertibleTo(c.to.Elem()) {
			t.Errorf("%s converts to %s", c.from, c.to)
		}
	}
}

// A view costs the allocation of its Repo and no more.
func TestViewAllocations(t *testing.T) {
	r := NewRepo[vwDoc](&recordSession{d: sqlgen.SQLite})
	var v *Repo[vwDoc]
	if n := testing.AllocsPerRun(100, func() { v = r.IncludeDeleted() }); n != 1 || v == nil {
		t.Errorf("a view takes %v allocations, want 1", n)
	}
}
