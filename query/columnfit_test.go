package query

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

// textArray scans itself, so the model says nothing about what it holds.
type textArray struct{ vals []string }

func (*textArray) Scan(any) error { return nil }

type fitLabel string

type fitModel struct {
	ID     int64
	Text   string
	Bytes  []byte
	Raw    json.RawMessage
	Null   sql.NullString
	Any    any
	Own    textArray
	Meta   map[string]any `orm:"meta,codec:json"`
	List   []string       `orm:"list,codec:json"`
	Gob    map[string]any `orm:"gob,codec:gob"`
	Unix   time.Time      `orm:"unix,codec:unixtime"`
	Doc    int64          `orm:"doc,type:JSONB"`
	Flag   bool
	Score  *float64
	At     time.Time
	Tags   []string
	Labels []fitLabel
	Nums   []int64
	Grid   [][]int32
	Pair   [2]int64
	Times  []time.Time
	Blobs  [][]byte
	Bits   []byte         `orm:"bits,type:smallint[]"`
	Coded  []string       `orm:"coded,codec:json,type:text[]"`
	Wide   sql.Null[bool] `orm:"wide"`
}

func (fitModel) TableName() string { return "fits" }

// TestJSONAndArrayColumnsFitTheField: a JSON or Array predicate on a column whose
// field clearly holds something else fails when the query is built, wherever the
// predicate is nested, and names the column.
func TestJSONAndArrayColumnsFitTheField(t *testing.T) {
	pg := mockSession{d: sqlgen.Postgres}
	build := func(p Predicate) error {
		_, _, err := Select[fitModel](pg).Filter(p).buildSQL()
		return err
	}
	for col, why := range map[string]string{
		"text": "", "bytes": "", "raw": "", "null": "", "any": "", "own": "", "meta": "", "list": "", "doc": "",
		"id":    "its field is a int64",
		"flag":  "its field is a bool",
		"score": "its field is a *float64",
		"at":    "its field is a time.Time",
		"wide":  "its field is a sql.Null[bool]",
		"tags":  "its field is a []string",
		"gob":   "its field is stored through a codec as blob",
		"unix":  "its field is stored through a codec as integer",
	} {
		for name, p := range map[string]Predicate{
			"Eq":           JSON(col).Eq("v"),
			"Key":          JSON(col).Key("k").Ne("v"),
			"In":           JSON(col).Key("k").In("v"),
			"Like":         JSON(col).Key("k").Like("v%"),
			"ContainsJSON": JSON(col).ContainsJSON(1),
			"nested":       And(Col[int64]("id").Gt(0), Not(Or(JSON(col).Key("k").Eq("v"), Col[int64]("id").Eq(1)))),
		} {
			checkFit(t, "JSON "+name, col, build(p), "is not a JSON column: "+why, why == "")
			checkFit(t, "JSON unvalidated "+name, col, build(JSON(col).Unvalidated().Key("k").Eq("v")), "", true)
		}
	}
	for name, c := range map[string]struct {
		col string
		p   Predicate
		why string // "" when the column fits
	}{
		"strings":              {"tags", Array[string]("tags").Has("x"), ""},
		"named strings":        {"labels", Array[string]("labels").Has("x"), ""},
		"named elements":       {"tags", Array[fitLabel]("tags").Has("x"), ""},
		"another width":        {"nums", Array[int]("nums").Has(1), ""},
		"fixed size":           {"pair", Array[int64]("pair").Overlaps(1), ""},
		"nested":               {"grid", Array[int32]("grid").Has(1), ""},
		"times":                {"times", Array[time.Time]("times").Has(time.Time{}), ""},
		"bytes elements":       {"blobs", Array[[]byte]("blobs").Has(nil), ""},
		"any element":          {"nums", Array[any]("nums").Has(1), ""},
		"scans itself":         {"own", Array[string]("own").Has("x"), ""},
		"interface":            {"any", Array[string]("any").Has("x"), ""},
		"text of an array":     {"text", Array[int64]("text").Has(1), ""},
		"nullable text":        {"null", Array[string]("null").Has("x"), ""},
		"declared bytes":       {"bits", Array[int16]("bits").Has(1), ""},
		"declared and encoded": {"coded", Array[string]("coded").Has("x"), ""},
		"other elements":       {"tags", Array[int64]("tags").ContainsAll(1), "its field is a []string, whose elements a int64 does not fit"},
		"no elements":          {"tags", Array[int64]("tags").ContainedBy(), "its field is a []string, whose elements a int64 does not fit"},
		"other nested":         {"grid", Array[string]("grid").Has("x"), "its field is a [][]int32, whose elements a string does not fit"},
		"scalar":               {"flag", Array[bool]("flag").Has(true), "its field is a bool"},
		"time":                 {"at", Array[time.Time]("at").Has(time.Time{}), "its field is a time.Time"},
		"bytes":                {"bytes", Array[byte]("bytes").Has(1), "its field is a []uint8"},
		"encoded":              {"list", Array[string]("list").Has("x"), "its field is stored through a codec as text"},
		"in a combination":     {"id", Or(Array[string]("tags").Has("x"), Not(Array[int64]("id").Has(1))), "its field is a int64"},
	} {
		checkFit(t, "Array "+name, c.col, build(c.p), c.why, c.why == "")
	}
	checkFit(t, "Array unvalidated", "id", build(Array[string]("id").Unvalidated().Has("x")), "", true)

	// Unvalidated also reaches a column the model does not have.
	q, _, err := Select[fitModel](pg).Filter(JSON("other").Unvalidated().Key("k").Eq("v"), Array[string]("more").Unvalidated().Has("x")).buildSQL()
	if err != nil || !strings.HasSuffix(q, `WHERE "other" ->> $1 = $2 AND $3 = ANY("more")`) {
		t.Errorf("columns the model does not have: %q, %v", q, err)
	}
	if err := build(JSON("other").Key("k").Eq("v")); err == nil || !strings.Contains(err.Error(), `unknown column "other"`) {
		t.Errorf("JSON on an unknown column: %v", err)
	}
}

func checkFit(t *testing.T, what, col string, err error, want string, fits bool) {
	t.Helper()
	if fits {
		if err != nil {
			t.Errorf("%s on %q: %v", what, col, err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), `query: column "`+col+`" of table "fits"`) {
		t.Errorf("%s on %q: err = %v, want it to name the column and say %q", what, col, err, want)
	}
}
