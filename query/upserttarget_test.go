package query

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type presetKey struct {
	ID   int64 `orm:"id,pk,noauto"`
	Name string
}

// TestUpsertTargetMustBeWritten: a conflict column the insert leaves out, such as
// the key the database assigns, is an error before any SQL that names the column
// and what to do about it; a key the caller assigns is a valid target.
func TestUpsertTargetMustBeWritten(t *testing.T) {
	ctx := context.Background()
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		for name, oc := range map[string]OnConflictSpec{
			"update":  OnConflict("id").DoUpdate("name"),
			"default": OnConflict("id"),
			"nothing": OnConflict("id").DoNothing(),
			"partial": OnConflict("name", "id").DoUpdate("age"),
		} {
			f := &fakeSession{d: d, affected: 1}
			err := NewRepo[tuser](f).Upsert(ctx, &tuser{ID: 50, Name: "b"}, oc)
			if err == nil {
				t.Errorf("%s, %s: no error; ran %q", d.Name(), name, f.queries)
				continue
			}
			for _, want := range []string{`conflict column "id"`, "noauto", "natural unique key"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s, %s: %v; want it to mention %s", d.Name(), name, err, want)
				}
			}
			if len(f.queries) != 0 {
				t.Errorf("%s, %s: ran %q", d.Name(), name, f.queries)
			}
		}
		f := &fakeSession{d: d, affected: 1}
		if err := NewRepo[presetKey](f).Upsert(ctx, &presetKey{ID: 50, Name: "b"}, OnConflict("id")); err != nil || len(f.queries) != 1 {
			t.Errorf("%s, noauto key: %v; ran %q", d.Name(), err, f.queries)
		}
	}
}

type omitzeroKey struct {
	ID   int64 `orm:"id,pk,omitzero"`
	Name string
}

// TestUpsertKeepsTheAssignedKey: an upsert that would change a key the database assigns is
// an error before any SQL, whether DoUpdate names it or Set assigns it. A key the caller
// assigns may change.
func TestUpsertKeepsTheAssignedKey(t *testing.T) {
	id := Col[int64]("id")
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		for name, tt := range map[string]struct {
			oc         OnConflictSpec
			auto, zero string
		}{
			"DoUpdate":     {OnConflict("name").DoUpdate("id"), `update column "id" is not written (auto-increment)`, `update column "id" is written on create only`},
			"in any case":  {OnConflict("name").DoUpdate("ID"), `update column "ID" is not written (auto-increment)`, `update column "ID" is written on create only`},
			"with another": {OnConflict("name").DoUpdate("name", "id"), `update column "id"`, `update column "id"`},
			"Set":          {OnConflict("name").Set(id.To(9)), `cannot update column "id": it is a key the database assigns`, `cannot update column "id": it is a key the database assigns`},
			"Inc":          {OnConflict("name").Set(id.Inc(1)), `cannot update column "id": it is a key the database assigns`, `cannot update column "id": it is a key the database assigns`},
		} {
			t.Run(d.Name()+"/"+name, func(t *testing.T) {
				f := &fakeSession{d: d, affected: 1}
				ctx := context.Background()
				refused := func(call string, err error, want string) {
					t.Helper()
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("%s: %v; want an error with %q", call, err, want)
					}
				}
				refused("Upsert", NewRepo[tuser](f).Upsert(ctx, &tuser{Name: "b"}, tt.oc), tt.auto)
				refused("UpsertMany", NewRepo[tuser](f).UpsertMany(ctx, []tuser{{Name: "b"}}, tt.oc), tt.auto)
				refused("Upsert, omitzero", NewRepo[omitzeroKey](f).Upsert(ctx, &omitzeroKey{ID: 9, Name: "b"}, tt.oc), tt.zero)
				refused("UpsertMany, omitzero", NewRepo[omitzeroKey](f).UpsertMany(ctx, []omitzeroKey{{Name: "b"}}, tt.oc), tt.zero)
				if len(f.queries) != 0 {
					t.Errorf("ran %q", f.queries)
				}
			})
		}
		f := &fakeSession{d: d, affected: 1}
		if err := NewRepo[presetKey](f).Upsert(context.Background(), &presetKey{ID: 50, Name: "b"}, OnConflict("name").DoUpdate("id")); err != nil || len(f.queries) != 1 {
			t.Errorf("%s, noauto key: %v; ran %q", d.Name(), err, f.queries)
		}
	}
}
