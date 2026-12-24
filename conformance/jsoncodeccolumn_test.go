package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/orm"
	"liteorm.org/query"
)

type jsonAddress struct {
	City string `json:"city"`
}

// jsonCodecDoc stores a struct through the json codec in a column of the JSON type.
type jsonCodecDoc struct {
	ID      int64       `orm:"id,pk,auto"`
	Address jsonAddress `orm:"address,codec:json,type:jsonb"`
	Visits  int64       `orm:"visits"`
}

func (jsonCodecDoc) TableName() string { return "json_codec_docs" }

// TestJSONKeyOnACodecColumn: a key of a value the json codec wrote is found
// through query.JSON, and naming a column that holds no JSON fails before the
// statement is sent.
func TestJSONKeyOnACodecColumn(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			if !b.db.Dialect().Features().Has(dialect.FeatJSONPath) {
				t.Skip("no JSON key extraction")
			}
			execAll(t, b.db, "DROP TABLE IF EXISTS json_codec_docs")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS json_codec_docs") })
			if err := orm.AutoMigrate[jsonCodecDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			docs := []jsonCodecDoc{{Address: jsonAddress{"Paris"}}, {Address: jsonAddress{"Oslo"}}}
			for i := range docs {
				if err := query.NewRepo[jsonCodecDoc](b.db).Insert(ctx, &docs[i]); err != nil {
					t.Fatal(err)
				}
			}
			ids := func(p query.Predicate) ([]int64, error) {
				id := query.Col[int64]("id")
				return query.Pluck(ctx, query.Select[jsonCodecDoc](b.db).Filter(p).OrderBy(query.Asc(id)), id)
			}
			if got, err := ids(query.JSON("address").Key("city").Eq("Oslo")); err != nil || !slices.Equal(got, []int64{docs[1].ID}) {
				t.Errorf("city = Oslo: %v, %v", got, err)
			}
			if got, err := ids(query.JSON("visits").Key("city").Eq("Oslo")); err == nil || !strings.Contains(err.Error(), `column "visits" of table "json_codec_docs" is not a JSON column`) {
				t.Errorf("JSON on an integer field: %v, %v", got, err)
			}
		})
	}
}
