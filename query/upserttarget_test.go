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
