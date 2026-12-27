package conformance_test

import (
	"encoding/json"
	"slices"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type jcDoc struct {
	ID   int64            `orm:"id,pk,noauto"`
	Doc  string           `orm:"doc,type:json"`
	Raw  *json.RawMessage `orm:"raw,type:json"`
	Tags []string         `orm:"tags,codec:json,type:json"`
}

func (jcDoc) TableName() string { return "jc_docs" }

// TestJSONColumnCompare: a filter by the value read from a JSON column finds its row, on
// every database that can compare one.
func TestJSONColumnCompare(t *testing.T) {
	ctx := t.Context()
	for _, b := range liveBackends(t) {
		if b.id == conformance.BackendPostgres || b.id == conformance.BackendMSSQL {
			continue // the type json has no = on Postgres, and SQL Server no such type before 2025
		}
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "jc_docs")
			t.Cleanup(func() { dropTables(t, b.db, "jc_docs") })
			if err := orm.AutoMigrate[jcDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			raw := json.RawMessage(`{"x": [true, null, "é?"]}`)
			docs := []jcDoc{
				{ID: 1, Doc: `{"b": 1, "aa": [1, 2.5]}`, Raw: &raw, Tags: []string{"a", "b"}},
				{ID: 2, Doc: `"text"`, Tags: []string{"?"}},
				{ID: 3, Doc: `17`},
			}
			if err := query.NewRepo[jcDoc](b.db).InsertMany(ctx, docs); err != nil {
				t.Fatal(err)
			}
			read, err := orm.NewRepo[jcDoc](b.db).OrderBy(query.Asc(query.Col[int64]("id"))).Find(ctx)
			if err != nil || len(read) != 3 {
				t.Fatal(len(read), err)
			}
			id, doc, tags := query.Col[int64]("id"), query.Col[string]("doc"), query.Col[[]string]("tags")
			for name, c := range map[string]struct {
				p    query.Predicate
				want []int64
			}{
				"an object":    {doc.Eq(read[0].Doc), []int64{1}},
				"a string":     {doc.Eq(read[1].Doc), []int64{2}},
				"a number":     {doc.Eq(read[2].Doc), []int64{3}},
				"Ne":           {doc.Ne(read[0].Doc), []int64{2, 3}},
				"In":           {doc.In(read[0].Doc, read[2].Doc), []int64{1, 3}},
				"NotIn":        {doc.NotIn(read[0].Doc, read[2].Doc), []int64{2}},
				"bytes":        {query.Col[*json.RawMessage]("raw").Eq(read[0].Raw), []int64{1}},
				"with a codec": {tags.Eq([]string{"a", "b"}), []int64{1}},
				"nested":       {query.Or(query.And(id.Gt(1), query.Not(doc.Eq(read[1].Doc))), tags.Eq([]string{"a", "b"})), []int64{1, 3}},
			} {
				got, err := query.Pluck(ctx, query.Select[jcDoc](b.db).Filter(c.p).OrderBy(query.Asc(id)), id)
				if err != nil || !slices.Equal(got, c.want) {
					t.Errorf("%s finds %v, %v; want %v", name, got, err, c.want)
				}
			}
			n, err := query.Update[jcDoc](b.db).Set(doc.To(`{"new": true}`)).Filter(doc.Eq(read[0].Doc)).Exec(ctx)
			if err != nil || n != 1 {
				t.Errorf("Update: %d rows, %v", n, err)
			}
			n, err = query.Delete[jcDoc](b.db).Filter(doc.Eq(`{"new": true}`)).Exec(ctx)
			if err != nil || n != 1 {
				t.Errorf("Delete: %d rows, %v", n, err)
			}
			if err := orm.NewRepo[jcDoc](b.db).Update(ctx, &read[1]); err != nil {
				t.Error(err)
			}
		})
	}
}
