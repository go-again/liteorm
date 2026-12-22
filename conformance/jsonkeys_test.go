package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type keyedDoc struct {
	ID   int64
	Data string
}

func (keyedDoc) TableName() string { return "keyed_docs" }

// TestJSONKeysAreLiteral: Key names exactly the key it is given, whatever
// characters it holds, on every backend with JSON key extraction.
func TestJSONKeysAreLiteral(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatJSONPath) {
				t.Skip("no JSON key extraction")
			}
			typ := "TEXT"
			if b.id == conformance.BackendPostgres {
				typ = "JSONB"
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS keyed_docs",
				"CREATE TABLE keyed_docs (id INTEGER NOT NULL PRIMARY KEY, data "+typ+" NOT NULL)",
				// Document 1 has the odd names as keys of their own; document 2
				// has what they would address as paths.
				`INSERT INTO keyed_docs (id, data) VALUES
					(1, '{"$.a.b": "v", "a.b": "v", "\"q\"": "v", "[0]": "v", "c:\\d": "v", "é": "v", "": "v", "0": "v", "in": {"$.x": "v"}}'),
					(2, '{"a": {"b": "v"}, "q": "v", "in": {"x": "v"}, "x": "v"}'),
					(3, '["v"]')`)
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS keyed_docs") })
			id, data := query.Col[int64]("id"), query.JSON("data")
			for name, c := range map[string]struct {
				path query.JSONPath
				want []int64
			}{
				"$.a.b":      {data.Key("$.a.b"), []int64{1}},
				"a.b":        {data.Key("a.b"), []int64{1}},
				`"q"`:        {data.Key(`"q"`), []int64{1}},
				"[0]":        {data.Key("[0]"), []int64{1}},
				`c:\d`:       {data.Key(`c:\d`), []int64{1}},
				"é":          {data.Key("é"), []int64{1}},
				"empty":      {data.Key(""), []int64{1}},
				"0":          {data.Key("0"), []int64{1}},
				"in, $.x":    {data.Key("in").Key("$.x"), []int64{1}},
				"in, x":      {data.Key("in").Key("x"), []int64{2}},
				"a, b":       {data.Key("a").Key("b"), []int64{2}},
				"$ (absent)": {data.Key("$"), nil},
			} {
				got, err := query.Pluck(ctx, query.Select[keyedDoc](b.db).Filter(c.path.Eq("v")).OrderBy(query.Asc(id)), id)
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("key %s matched %v, %v; want %v", name, got, err, c.want)
				}
			}
		})
	}
}
