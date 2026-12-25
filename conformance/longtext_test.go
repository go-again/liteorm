package conformance_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"liteorm.org/conformance"
	"liteorm.org/orm"
	"liteorm.org/query"
)

// ltDoc has values that become text of any length, by a codec or by the type itself, and
// some in places where a server wants a limit.
type (
	ltDoc struct {
		Key      []string          `orm:"doc_key,pk,codec:json"`
		Meta     map[string]string `orm:"meta,codec:json"`
		Blank    []string          `orm:"blank,codec:json,notnull,default:[],omitzero"`
		Short    []string          `orm:"short,size:40,codec:json"`
		Text     []string          `orm:"txt,type:varchar(60),codec:json"`
		Tags     vtTags            // a slice whose Value returns JSON
		Raw      vtDoc             // bytes of a text
		Label    []string          `orm:"label,codec:json,index"`
		Slug     []string          `orm:"slug,codec:json,uniqueindex:ux_lt_slug"`
		Part     []string          `orm:"part,codec:json,uniqueindex:ux_lt_slug"`
		ParentID *[]string         `orm:"parent_id,codec:json"`
		Parent   *ltDoc            `orm:"fk:parent_id,constraint:fk"`
	}
)

func (ltDoc) TableName() string { return "lt_docs" }

// TestLongTextOfCodec: a codec that stores text gets a column without a limit where the
// server's text has one, unless the field gives a size or a type, or a key or an index needs
// the limit.
func TestLongTextOfCodec(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lt_docs")
			t.Cleanup(func() { dropTables(t, b.db, "lt_docs") })
			if err := orm.AutoMigrate[ltDoc](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			long := strings.Repeat("é", 30_000)
			docs := orm.NewRepo[ltDoc](b.db)
			doc := ltDoc{Key: []string{"a"}, Meta: map[string]string{"k": long}, Short: []string{"s"}, Text: []string{"t"},
				Tags: vtTags{long}, Raw: vtDoc(`"` + long + `"`), Label: []string{"l"}, Slug: []string{"s"}, Part: []string{"p"}}
			if err := docs.Create(ctx, &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Blank == nil {
				t.Error("Create didn't read the default of blank back")
			}
			parent := doc.Key
			doc.ParentID, doc.Key, doc.Part = &parent, []string{"b"}, []string{"q"}
			doc.Blank = []string{long}
			if err := docs.Upsert(ctx, &doc, query.OnConflict("doc_key")); err != nil {
				t.Fatal(err)
			}
			got, err := docs.Preload("Parent").Get(ctx, []string{"b"})
			if err != nil {
				t.Fatal(err)
			}
			if got.Meta["k"] != long || !slices.Equal(got.Tags, vtTags{long}) || string(got.Raw) != `"`+long+`"` || !slices.Equal(got.Blank, []string{long}) {
				t.Errorf("a long value reads back with %d, %d, %d and %d bytes; want %d", len(got.Meta["k"]), len(got.Tags[0]), len(got.Raw), len(got.Blank[0]), len(long))
			}
			if got.Parent == nil || len(got.Parent.Blank) != 0 {
				t.Errorf("the parent is %+v, want one with an empty blank", got.Parent)
			}
			// The long columns can be filtered and sorted.
			if n, err := query.Select[ltDoc](b.db).Where("meta = ?", mustJSON(t, doc.Meta)).Count(ctx); err != nil || n != 2 {
				t.Errorf("%d rows with the long value, %v; want 2", n, err)
			}
			if ch, err := orm.Diff[ltDoc](ctx, b.db); err != nil || !ch.Empty() {
				t.Errorf("Diff of the table just made: %+v, %v", ch, err)
			}
			cols, err := orm.IntrospectColumnsFull(ctx, b.db, "lt_docs")
			if err != nil {
				t.Fatal(err)
			}
			unlimited, limited := map[conformance.BackendID][2]string{
				conformance.BackendMySQL: {"longtext", "varchar(255)"}, conformance.BackendMariaDB: {"longtext", "varchar(255)"},
				conformance.BackendMSSQL: {"nvarchar", "nvarchar"},
			}[b.id], 0
			for _, c := range cols {
				if unlimited[0] == "" {
					continue
				}
				want := unlimited[1]
				switch c.Name {
				case "meta", "blank", "tags", "raw":
					want, limited = unlimited[0], limited+1
				case "short":
					want = strings.Replace(want, "255", "40", 1)
				case "txt":
					want = "varchar(60)"
				}
				if !strings.EqualFold(c.Type, want) {
					t.Errorf("%s is a %s, want %s", c.Name, c.Type, want)
				}
			}
			if unlimited[0] != "" && limited != 4 {
				t.Errorf("%d columns without a limit, want 4", limited)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ltOld is a table made when such columns had a limit.
type ltOld struct {
	ID   int64             `orm:"id,pk,noauto"`
	Meta map[string]string `orm:"meta,codec:json"`
	More map[string]string `orm:"more,codec:json,notnull,default:{}"`
}

func (ltOld) TableName() string { return "lt_old" }

// TestLongTextColumnAdded: a text column with a default is added to a table with rows, and
// the columns of the table are used as they are.
func TestLongTextColumnAdded(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			dropTables(t, b.db, "lt_old")
			t.Cleanup(func() { dropTables(t, b.db, "lt_old") })
			execAll(t, b.db, "CREATE TABLE lt_old (id BIGINT NOT NULL PRIMARY KEY, meta VARCHAR(255))",
				`INSERT INTO lt_old (id, meta) VALUES (1, '{"a":"b"}')`)
			if err := orm.AutoMigrate[ltOld](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			rows := orm.NewRepo[ltOld](b.db)
			if err := rows.Create(ctx, &ltOld{ID: 2, Meta: map[string]string{"a": "b"}, More: map[string]string{"c": "d"}}); err != nil {
				t.Fatal(err)
			}
			for id, more := range map[int64]string{1: "", 2: "d"} {
				got, err := rows.Get(ctx, id)
				filled := got.More != nil || b.id == conformance.BackendMSSQL && id == 1 // where a new default is for new rows only
				if err != nil || got.Meta["a"] != "b" || !filled || got.More["c"] != more {
					t.Errorf("row %d reads as %+v, %v", id, got, err)
				}
			}
		})
	}
}
