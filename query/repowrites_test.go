package query

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// Every Repo write that takes a *T returns an error for a nil one, before
// running anything.
func TestRepoWritesRejectNil(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.SQLite}
	r := NewRepo[pkOne](fs)
	for verb, write := range map[string]func() error{
		"Insert": func() error { return r.Insert(ctx, nil) },
		"Update": func() error { return r.Update(ctx, nil) },
		"Upsert": func() error { return r.Upsert(ctx, nil, OnConflict("id")) },
	} {
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s(nil) panicked: %v", verb, p)
				}
			}()
			return write()
		}()
		if want := "query: " + verb + ": nil *query.pkOne"; err == nil || err.Error() != want {
			t.Errorf("%s(nil) = %v, want %s", verb, err, want)
		}
	}
	if len(fs.queries) > 0 {
		t.Errorf("a nil write ran SQL: %v", fs.queries)
	}
}

// An integer part of a composite key is caller-assigned, not auto-increment:
// Insert writes it and reads no generated key back.
func TestRepoInsertCompositeIntegerKey(t *testing.T) {
	fs := &fakeSession{d: sqlgen.SQLite}
	if err := NewRepo[pkPair](fs).Insert(context.Background(), &pkPair{Tenant: 1, Code: "c", Name: "n"}); err != nil {
		t.Fatal(err)
	}
	want := `INSERT INTO "pk_pairs" ("tenant", "code", "name") VALUES (?, ?, ?)`
	if len(fs.queries) != 1 || fs.queries[0] != want {
		t.Errorf("SQL = %q, want [%s]", fs.queries, want)
	}
}
