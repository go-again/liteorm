package query

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

type jsonDoc struct {
	ID   int64           `orm:"id,pk"`
	Doc  string          `orm:"doc,type:json"`
	Raw  json.RawMessage `orm:"raw,type:json"`
	Tags []string        `orm:"tags,codec:json,type:json"`
	Text string          `orm:"text"`
}

// TestJSONComparison: MySQL compares a column declared JSON with JSON and not with a string,
// wherever the condition stands, and nothing else changes.
func TestJSONComparison(t *testing.T) {
	doc, raw, tags, text := Col[string]("doc"), Col[json.RawMessage]("raw"), Col[[]string]("tags"), Col[string]("text")
	for name, c := range map[string]struct {
		p     Predicate
		mysql string
		other string
		args  []any
	}{
		"Eq":          {doc.Eq(`{"a":1}`), "`doc` = CAST(? AS JSON)", "`doc` = ?", []any{`{"a":1}`}},
		"bytes":       {raw.Ne(json.RawMessage(`[1]`)), "`raw` <> CAST(? AS JSON)", "`raw` <> ?", []any{`[1]`}},
		"codec":       {tags.Eq([]string{"a?"}), "`tags` = CAST(? AS JSON)", "`tags` = ?", []any{`["a?"]`}},
		"In":          {doc.In("1", "2"), "`doc` IN (CAST(? AS JSON), CAST(? AS JSON))", "`doc` IN (?, ?)", []any{"1", "2"}},
		"nested":      {Or(text.Eq("x"), And(Not(doc.Eq("1")), RawPredicate("text <> '?' AND text <> ?", "y"), doc.Eq("2"))), "(`text` = ? OR (NOT (`doc` = CAST(? AS JSON)) AND (text <> '?' AND text <> ?) AND `doc` = CAST(? AS JSON)))", "", []any{"x", "1", "y", "2"}},
		"LIKE":        {doc.Like("%a%"), "`doc` LIKE ?", "`doc` LIKE ?", []any{"%a%"}},
		"unvalidated": {doc.Unvalidated().Eq("1"), "`doc` = ?", "`doc` = ?", []any{"1"}},
	} {
		q, args, err := Select[jsonDoc](mockSession{d: sqlgen.MySQL}).Filter(c.p).buildSQL()
		if _, where, _ := strings.Cut(q, " WHERE "); err != nil || where != c.mysql {
			t.Errorf("%s: %s, %v; want %s", name, where, err, c.mysql)
		}
		if !reflect.DeepEqual(args, c.args) {
			t.Errorf("%s: arguments %#v, want %#v", name, args, c.args)
		}
		if c.other == "" {
			continue
		}
		mariaDB := sqlgen.MySQLFor(sqlgen.MySQLServer{NoJSONType: true})
		q, _, err = Select[jsonDoc](mockSession{d: mariaDB}).Filter(c.p).buildSQL()
		if _, where, _ := strings.Cut(q, " WHERE "); err != nil || where != c.other {
			t.Errorf("%s where JSON is text: %s, %v; want %s", name, where, err, c.other)
		}
	}
}
