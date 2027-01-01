package orm

import "testing"

// TestIndexUnlike: what no index of a model has is named once, and the order of NULLs, which a
// model may have, isn't among it.
func TestIndexUnlike(t *testing.T) {
	for _, c := range []struct {
		index IndexInfo
		want  string
	}{
		{IndexInfo{Columns: []string{"a", "b"}, Where: "a > 0", desc: []bool{false, true}}, ""},
		{IndexInfo{Columns: []string{"(lower(a))"}, Expression: true}, "it has an expression in its key: (lower(a))"},
		{IndexInfo{Columns: []string{"a"}, otherKind: true, properties: indexProperties{lost: "FULLTEXT"}}, "it is of another kind than a tag declares: FULLTEXT"},
		{IndexInfo{Columns: []string{"a"}, otherKind: true}, "it is of another kind than a tag declares: unnamed"},
		{IndexInfo{Columns: []string{"a", "b"}, properties: indexProperties{opts: []string{"", "varchar_pattern_ops"}, kind: "CLUSTERED", tail: "INCLUDE (c)", lost: "fill factor", rules: []string{"NULLS NOT DISTINCT"}}},
			"it has b varchar_pattern_ops, CLUSTERED, INCLUDE (c), fill factor, NULLS NOT DISTINCT"},
		{IndexInfo{Columns: []string{"a"}, properties: indexProperties{tail: "NULLS NOT DISTINCT", rules: []string{"NULLS NOT DISTINCT"}}}, "it has NULLS NOT DISTINCT"},
	} {
		if got := c.index.unlike(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.index, got, c.want)
		}
	}
}
