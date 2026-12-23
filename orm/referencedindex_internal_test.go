package orm

import (
	"context"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// referenceSession answers the referenced-index query of SQLite with rows of
// (index, foreign key, table).
type referenceSession struct {
	*catalogSession
	refs [][3]string
}

func (s referenceSession) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if query == s.d.(dialect.ReferencedIndexIntrospector).ReferencedIndexesQuery("t") {
		return &referenceRows{rows: s.refs}, nil
	}
	return s.catalogSession.QueryContext(ctx, query, args...)
}

type referenceRows struct {
	nameTypeRows
	rows [][3]string
	i    int
}

func (r *referenceRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *referenceRows) Scan(dest ...any) error {
	for k, d := range dest {
		*d.(*string) = r.rows[r.i-1][k]
	}
	return nil
}

// A foreign key keeps one of the indexes that serve it: the last one is not given
// up, and an index another can stand in for is, once.
func TestReferencedIndexesDrop(t *testing.T) {
	sess := referenceSession{&catalogSession{d: sqlgen.SQLite}, [][3]string{
		{"ux_a", "(a)", "child"}, {"ux_b", "(a)", "child"},
		{"ux_b", "(b)", "other"}, {"ux_b", "(b)", "other"}, // two foreign keys on one column
		{"ux_c", "(c)", "child"}, {"ux_c", "(c)", "other"},
	}}
	refs, err := readReferencedIndexes(context.Background(), sess, "t")
	if err != nil {
		t.Fatal(err)
	}
	show := func(fks []referencingKey) string {
		var out []string
		for _, k := range fks {
			out = append(out, k.table+k.name)
		}
		return strings.Join(out, " ")
	}
	for _, step := range []struct{ index, needed string }{
		{"ux_unreferenced", ""},
		{"ux_b", "other(b)"},
		{"ux_a", ""},
		{"ux_b", "child(a) other(b)"}, // ux_a is gone, so child needs it too
		{"ux_c", "child(c) other(c)"},
	} {
		if got := show(refs.drop(step.index)); got != step.needed {
			t.Errorf("drop %s: needed by %q, want %q", step.index, got, step.needed)
		}
	}
}

// A dialect without the capability names no foreign key, so nothing is refused.
func TestReferencedIndexesWithoutCapability(t *testing.T) {
	refs, err := readReferencedIndexes(context.Background(), &catalogSession{d: bareDialect{sqlgen.SQLite}}, "t")
	if err != nil || refs.drop("ux") != nil {
		t.Errorf("readReferencedIndexes = %+v, %v; want none", refs, err)
	}
}
