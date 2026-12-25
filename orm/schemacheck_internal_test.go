package orm

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/codec"
)

type dupBase struct {
	Name string
}

// dupEmbeds promotes a Name from two embedded structs at one depth.
type dupEmbeds struct {
	ID int64
	dupBase
	dupPrefixInner
}

// dupNamed has a Name of its own beside that of a named embed, which Go doesn't hide.
type dupNamed struct {
	ID   int64
	Name string
	Base dupBase `orm:"embedded"`
}

// dupExplicit names one column twice through explicit tags.
type dupExplicit struct {
	ID    int64
	Title string `orm:"title"`
	Head  string `orm:"title"`
}

type dupPrefixInner struct {
	Name string
}

// dupPrefix embeds with a prefix that lands on a column it already has.
type dupPrefix struct {
	ID       int64
	AName    string         `orm:"a_name"`
	Embedded dupPrefixInner `orm:"embedded,prefix:a_"`
}

// dupCase differs from an existing column only in letter case.
type dupCase struct {
	ID    int64
	Email string `orm:"email"`
	Mail  string `orm:"EMAIL"`
}

// Two fields that resolve to one column are a schema error naming both fields,
// reported at schema resolution rather than by the database.
func TestDuplicateColumnIsSchemaError(t *testing.T) {
	cases := []struct {
		name string
		err  func() error
		want []string
	}{
		{"two embeds", func() error { _, err := SchemaOf[dupEmbeds](); return err }, []string{`"name"`, "dupBase.Name", "dupPrefixInner.Name"}},
		{"named embed", func() error { _, err := SchemaOf[dupNamed](); return err }, []string{`"name"`, "Base.Name"}},
		{"explicit tags", func() error { _, err := SchemaOf[dupExplicit](); return err }, []string{`"title"`, "Title", "Head"}},
		{"embed prefix", func() error { _, err := SchemaOf[dupPrefix](); return err }, []string{`"a_name"`, "AName", "Name"}},
		{"letter case", func() error { _, err := SchemaOf[dupCase](); return err }, []string{"Email", "Mail"}},
	}
	for _, c := range cases {
		err := c.err()
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if !strings.HasPrefix(err.Error(), "orm: ") {
			t.Errorf("%s: error %q lacks the orm prefix", c.name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q does not name %s", c.name, err, w)
			}
		}
	}
}

// lateCodecs counts the codecs TestSchemaErrorIsNotCached has registered. Both
// the codec registry and the schema cache last for the process, so each run of
// the test needs a codec name and a model type no earlier run used.
var lateCodecs int

// A schema that fails because a codec is not registered yet is not cached: once
// the codec is registered, the next resolution succeeds and types the column by
// the codec's storage.
func TestSchemaErrorIsNotCached(t *testing.T) {
	lateCodecs++
	name := fmt.Sprintf("schemacheck-late-%d", lateCodecs)
	model := reflect.StructOf([]reflect.StructField{
		{Name: "ID", Type: reflect.TypeFor[int64]()},
		{Name: "Tags", Type: reflect.TypeFor[[]string](), Tag: reflect.StructTag(`orm:"tags,codec:` + name + `"`)},
	})
	if _, err := SchemaOfType(model); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("before registration: err = %v, want a not-registered error", err)
	}
	jsonCodec, _ := codec.Get("json")
	codec.Register(name, jsonCodec)
	s, err := SchemaOfType(model)
	if err != nil {
		t.Fatalf("after registration: %v", err)
	}
	if got := s.fieldByColumn("tags").dialField.GoType; got != "string" {
		t.Errorf("tags column Go type = %q, want the codec's text storage %q", got, "string")
	}
}
