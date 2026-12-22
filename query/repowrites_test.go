package query

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/sqlgen"
)

// Every Repo write and capture helper that takes a *T returns an error for a nil
// one, before running anything.
func TestRepoWritesRejectNil(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.SQLite}
	r := NewRepo[pkOne](fs)
	for verb, write := range map[string]func() error{
		"Insert": func() error { return r.Insert(ctx, nil) },
		"Update": func() error { return r.Update(ctx, nil) },
		"Upsert": func() error { return r.Upsert(ctx, nil, OnConflict("id")) },
		"capture.Insert": func() error {
			return capture.Insert[pkOne](ctx, fs, sqlgen.Insert{Table: "pk_ones"}, nil)
		},
		"capture.InsertMany": func() error {
			return capture.InsertMany(ctx, fs, sqlgen.Insert{Table: "pk_ones"}, []*pkOne{{}, nil})
		},
	} {
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%s(nil) panicked: %v", verb, p)
				}
			}()
			return write()
		}()
		want := "query: " + verb + ": nil *query.pkOne"
		switch verb {
		case "capture.Insert":
			want = "liteorm: insert: nil *query.pkOne"
		case "capture.InsertMany":
			want = "liteorm: insert: element 1 is a nil *query.pkOne"
		}
		if err == nil || err.Error() != want {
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

type keyOnly struct{ ID int64 }

func (keyOnly) TableName() string { return "key_onlys" }

// A model whose only column is its auto-increment key inserts a row of
// defaults and reads the key back; a batch of them inserts one row at a time.
func TestRepoInsertKeyOnlyModel(t *testing.T) {
	ctx := context.Background()
	n := int64(0)
	fs := &fakeSession{d: sqlgen.Postgres, result: func(string, []any) *fakeRows { n++; return keyRows("id", n) }}
	r := NewRepo[keyOnly](fs)
	v := &keyOnly{}
	if err := r.Insert(ctx, v); err != nil {
		t.Fatal(err)
	}
	if want := `INSERT INTO "key_onlys" DEFAULT VALUES RETURNING "id"`; len(fs.queries) != 1 || fs.queries[0] != want || v.ID != 1 {
		t.Errorf("Insert ran %q and read key %d, want [%s] and key 1", fs.queries, v.ID, want)
	}

	fs.queries = nil
	if err := r.InsertMany(ctx, make([]keyOnly, 3)); err != nil {
		t.Fatal(err)
	}
	if len(fs.queries) != 3 || fs.queries[0] != `INSERT INTO "key_onlys" DEFAULT VALUES` {
		t.Errorf("InsertMany ran %q, want three INSERT INTO \"key_onlys\" DEFAULT VALUES", fs.queries)
	}

	fs.queries = nil
	vs := []*keyOnly{{}, {}}
	ins := sqlgen.Insert{Table: "key_onlys", Rows: [][]any{{}, {}}}
	if err := capture.InsertMany(ctx, fs, ins, vs); err != nil {
		t.Fatal(err)
	}
	if len(fs.queries) != 2 || vs[0].ID != 2 || vs[1].ID != 3 {
		t.Errorf("capture.InsertMany ran %q and read keys %d, %d; want two inserts and keys 2, 3", fs.queries, vs[0].ID, vs[1].ID)
	}
}

// TestRepoKeyedWritesMissingRow: Update and Delete return liteorm.ErrNoRows when
// the statement affected no row, and nil when it affected one.
func TestRepoKeyedWritesMissingRow(t *testing.T) {
	ctx := context.Background()
	for _, affected := range []int64{0, 1} {
		fs := &fakeSession{d: sqlgen.SQLite, affected: affected}
		r := NewRepo[pkOne](fs)
		for verb, err := range map[string]error{
			"Update": r.Update(ctx, &pkOne{ID: 7, Name: "n"}),
			"Delete": r.Delete(ctx, int64(7)),
		} {
			if missing := errors.Is(err, liteorm.ErrNoRows); missing != (affected == 0) || (err != nil && !missing) {
				t.Errorf("%s with %d row(s) affected: %v", verb, affected, err)
			}
		}
	}
}
