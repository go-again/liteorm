package dialect_test

import (
	"fmt"
	"strings"
	"testing"

	"liteorm.org/dialect"
)

// enumCase pins one constant's token and checks the parse function inverts
// String.
type enumCase struct {
	val   fmt.Stringer
	token string
	parse func(string) (fmt.Stringer, error)
}

func wrap[T fmt.Stringer](parse func(string) (T, error)) func(string) (fmt.Stringer, error) {
	return func(s string) (fmt.Stringer, error) { return parse(s) }
}

func TestSearchEnumsRoundTrip(t *testing.T) {
	sync := wrap(dialect.ParseSearchSync)
	detail := wrap(dialect.ParseFTSDetail)
	content := wrap(dialect.ParseFTSContent)
	metric := wrap(dialect.ParseVectorMetric)
	enc := wrap(dialect.ParseVectorEncoding)
	cases := []enumCase{
		{dialect.SearchSyncTriggers, "triggers", sync},
		{dialect.SearchSyncHooks, "hooks", sync},
		{dialect.FTSDetailFull, "full", detail},
		{dialect.FTSDetailColumn, "column", detail},
		{dialect.FTSDetailNone, "none", detail},
		{dialect.FTSContentExternal, "external", content},
		{dialect.FTSContentInTable, "intable", content},
		{dialect.FTSContentless, "contentless", content},
		{dialect.VectorMetricL2, "l2", metric},
		{dialect.VectorMetricCosine, "cosine", metric},
		{dialect.VectorMetricL1, "l1", metric},
		{dialect.VectorMetricHamming, "hamming", metric},
		{dialect.VectorEncodingFloat32, "float32", enc},
		{dialect.VectorEncodingInt8, "int8", enc},
		{dialect.VectorEncodingBit, "bit", enc},
	}
	for _, c := range cases {
		if got := c.val.String(); got != c.token {
			t.Errorf("%T(%v).String() = %q, want %q", c.val, c.val, got, c.token)
		}
		got, err := c.parse(c.token)
		if err != nil {
			t.Errorf("parse %q: %v", c.token, err)
			continue
		}
		if got != c.val {
			t.Errorf("parse %q = %v, want %v", c.token, got, c.val)
		}
	}
}

// The zero value of each option is its default.
func TestSearchEnumsZeroIsDefault(t *testing.T) {
	var spec dialect.SearchSpec
	if spec.Sync != dialect.SearchSyncTriggers || spec.Detail != dialect.FTSDetailFull ||
		spec.Content != dialect.FTSContentExternal || spec.Metric != dialect.VectorMetricL2 ||
		spec.Encoding != dialect.VectorEncodingFloat32 {
		t.Errorf("zero SearchSpec options = %v %v %v %v %v", spec.Sync, spec.Detail, spec.Content, spec.Metric, spec.Encoding)
	}
}

func TestSearchEnumsUnknownToken(t *testing.T) {
	for name, parse := range map[string]func(string) error{
		"sync":     func(s string) error { _, err := dialect.ParseSearchSync(s); return err },
		"detail":   func(s string) error { _, err := dialect.ParseFTSDetail(s); return err },
		"content":  func(s string) error { _, err := dialect.ParseFTSContent(s); return err },
		"metric":   func(s string) error { _, err := dialect.ParseVectorMetric(s); return err },
		"encoding": func(s string) error { _, err := dialect.ParseVectorEncoding(s); return err },
	} {
		// Parsing is exact: no empty default, no case folding, no aliases.
		for _, tok := range []string{"", "bogus", "TRIGGERS", "L2", "trigger", "euclidean"} {
			if err := parse(tok); err == nil || !strings.HasPrefix(err.Error(), "dialect: unknown ") {
				t.Errorf("%s: parse %q = %v, want a dialect: unknown ... error", name, tok, err)
			}
		}
	}
}

func TestSearchEnumsOutOfRangeString(t *testing.T) {
	if got := dialect.VectorMetric(9).String(); got != "VectorMetric(9)" {
		t.Errorf("String() = %q", got)
	}
	if got := dialect.SearchSync(2).String(); got != "SearchSync(2)" {
		t.Errorf("String() = %q", got)
	}
}

func TestSearchKindString(t *testing.T) {
	for v, want := range map[dialect.SearchKind]string{
		dialect.SearchFullText: "fulltext",
		dialect.SearchVector:   "vector",
		2:                      "SearchKind(2)",
		-1:                     "SearchKind(-1)",
	} {
		if got := v.String(); got != want {
			t.Errorf("SearchKind(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}
