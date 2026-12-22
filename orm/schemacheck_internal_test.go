package orm

import (
	"strings"
	"testing"

	"liteorm.org/codec"
)

type dupBase struct {
	Name string
}

// dupShadow's own Name shadows the promoted dupBase.Name; both map to "name".
type dupShadow struct {
	ID int64
	dupBase
	Name string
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
		{"shadowed embed", func() error { _, err := SchemaOf[dupShadow](); return err }, []string{`"name"`, "Name"}},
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

// lateCodecModel names a codec registered only after its schema was first
// resolved.
type lateCodecModel struct {
	ID   int64
	Tags []string `orm:"tags,codec:schemacheck-late"`
}

// A schema that fails because a codec is not registered yet is not cached: once
// the codec is registered, the next resolution succeeds and types the column by
// the codec's storage.
func TestSchemaErrorIsNotCached(t *testing.T) {
	if _, err := SchemaOf[lateCodecModel](); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("before registration: err = %v, want a not-registered error", err)
	}
	jsonCodec, _ := codec.Get("json")
	codec.Register("schemacheck-late", jsonCodec)
	s, err := SchemaOf[lateCodecModel]()
	if err != nil {
		t.Fatalf("after registration: %v", err)
	}
	if got := s.fieldByColumn("tags").dialField.GoType; got != "string" {
		t.Errorf("tags column Go type = %q, want the codec's text storage %q", got, "string")
	}
}
