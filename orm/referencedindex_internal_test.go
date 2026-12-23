package orm

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// referenceSession answers the referenced-index query of SQLite with rows of
// (index, foreign key, table, column).
type referenceSession struct {
	*catalogSession
	refs [][4]string
	// blocks says that every foreign key of another table blocks t's changes.
	blocks bool
}

func (s referenceSession) QueryContext(ctx context.Context, query string, args ...any) (liteorm.Rows, error) {
	if query == s.d.(dialect.ReferencedIndexIntrospector).ReferencedIndexesQuery("t") {
		return &referenceRows{rows: s.refs, blocks: s.blocks}, nil
	}
	return s.catalogSession.QueryContext(ctx, query, args...)
}

type referenceRows struct {
	nameTypeRows
	rows   [][4]string
	blocks bool
	i      int
}

func (r *referenceRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *referenceRows) Scan(dest ...any) error {
	row := r.rows[r.i-1]
	for k, d := range dest {
		if n, ok := d.(*int64); ok {
			*n = 0
			if r.blocks && row[2] != "" {
				*n = 1
			}
			continue
		}
		v := row[k]
		switch d := d.(type) {
		case *string:
			*d = v
		case *sql.NullString:
			*d = sql.NullString{String: v, Valid: v != ""}
		}
	}
	return nil
}

// A foreign key keeps one of the indexes that serve it: the last one is not given
// up, and an index another can stand in for is, once. A foreign key bound to no index
// lets the new one take over: a unique one over exactly its referenced columns, or
// for one of the table itself, one its referencing columns lead.
func TestReferencedIndexesReplace(t *testing.T) {
	sess := referenceSession{&catalogSession{d: sqlgen.SQLite}, [][4]string{
		{"ux_a", "(a)", "child"}, {"ux_b", "(a)", "child"},
		{"ux_b", "(b)", "other"}, {"ux_b", "(b)", "other"}, // two foreign keys on one column
		{"ux_c", "(c)", "child"}, {"ux_c", "(c)", "other"},
		{"ix_de", "fk", "", "d"}, {"ix_de", "fk", "", "e"}, // the table's own
		{"PRIMARY", "self", "t"}, {"ix_f", "self", "", "f"}, // a table that references itself
		{"ix_g", "unbound", "child", "g"}, {"ix_g", "unbound", "child", "h"}, {"ix_gh", "unbound", "child", "g"}, {"ix_gh", "unbound", "child", "h"},
	}, false}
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
	for _, step := range []struct {
		live, columns, where string // "unique" before the columns makes the new index unique
		needed               string
	}{
		{"ux_unreferenced", "z", "", ""},
		{"ux_b", "z", "", "other(b)"},
		{"ux_a", "z", "", ""},
		{"ux_b", "z", "", "child(a) other(b)"}, // ux_a is gone, so child needs it too
		{"ux_c", "z", "", "child(c) other(c)"},
		{"ux_c", "unique c", "", "child(c) other(c)"}, // bound to the index
		{"ix_de", "d", "", "fk"},
		{"ix_de", "e d", "", "fk"},
		{"ix_de", "d e", "x IS NULL", "fk"},
		{"ix_de", "D E z", "", ""},
		{"new", "d", "", "fk"}, // the index that took over is the one it needs
		{"ix_f", "z f", "", "self"},
		{"ix_f", "f", "", ""},
		{"ix_g", "z", "", ""},
		{"ix_gh", "g h", "", "childunbound"},
		{"ix_gh", "unique g h z", "", "childunbound"},
		{"ix_gh", "unique g h", "g > 0", "childunbound"},
		{"ix_gh", "unique G H", "", ""},
		{"new", "g h", "", "fk self childunbound"}, // all three, by now
	} {
		columns, unique := strings.CutPrefix(step.columns, "unique ")
		spec := indexSpec{Name: "new", Columns: strings.Fields(columns), Unique: unique, Where: step.where}
		if got := show(refs.replace(step.live, spec)); got != step.needed {
			t.Errorf("replace %s by (%s) %s: needed by %q, want %q", step.live, step.columns, step.where, got, step.needed)
		}
	}
}

// A dialect without the capability names no foreign key, so nothing is refused.
func TestReferencedIndexesWithoutCapability(t *testing.T) {
	refs, err := readReferencedIndexes(context.Background(), &catalogSession{d: bareDialect{sqlgen.SQLite}}, "t")
	if err != nil || refs.replace("ux", indexSpec{Name: "new"}) != nil {
		t.Errorf("readReferencedIndexes = %+v, %v; want none", refs, err)
	}
}

// A foreign key that blocks a table's changes stops each one until a unique index
// over exactly its columns is there; the change that adds it goes ahead.
func TestReferencedIndexesBlocking(t *testing.T) {
	refs := [][4]string{
		{"ix_a", "fk_a", "child", "a"},
		{"ix_bc", "fk_bc", "child", "b"}, {"ix_bc", "fk_bc", "child", "c"},
		{"ix_d", "own", "", "d"},
	}
	index := func(columns string, unique bool, where string) *indexSpec {
		return &indexSpec{Name: "new", Columns: strings.Fields(columns), Unique: unique, Where: where}
	}
	for _, c := range []struct {
		name    string
		refs    [][4]string
		blocks  bool
		changes []*indexSpec // nil adds a column
		want    int          // how many foreign keys block one
	}{
		{"nothing to change", refs, true, nil, 0},
		{"a column", refs, true, []*indexSpec{nil}, 2},
		{"a column, on a server that doesn't mind", refs, false, []*indexSpec{nil}, 0},
		{"the missing index", refs[:1], true, []*indexSpec{index("A", true, "")}, 0},
		{"the missing index, then more", refs[:1], true, []*indexSpec{index("a", true, ""), index("z", false, "")}, 0},
		{"a column, then the missing index", refs[:1], true, []*indexSpec{nil, index("a", true, "")}, 1},
		{"one of two missing indexes", refs, true, []*indexSpec{index("a", true, "")}, 1},
		{"an index that is not unique", refs[:1], true, []*indexSpec{index("a", false, "")}, 1},
		{"a longer index", refs[:1], true, []*indexSpec{index("a z", true, "")}, 1},
		{"other key order", refs[1:3], true, []*indexSpec{index("c b", true, "")}, 1},
		{"some rows", refs[:1], true, []*indexSpec{index("a", true, "a > 0")}, 1},
	} {
		r, err := readReferencedIndexes(context.Background(), referenceSession{&catalogSession{d: sqlgen.SQLite}, c.refs, c.blocks}, "t")
		if err != nil {
			t.Fatal(err)
		}
		if got := r.blocking(c.changes); len(got) != c.want {
			t.Errorf("%s: blocked by %+v, want %d foreign keys", c.name, got, c.want)
		}
	}
	r, _ := readReferencedIndexes(context.Background(), referenceSession{&catalogSession{d: sqlgen.SQLite}, refs, true}, "t")
	msg := blockedBy(r.blocking([]*indexSpec{nil}))
	for _, part := range []string{"foreign key fk_a of table child references (a)", "foreign key fk_bc of table child references (b, c)"} {
		if !strings.Contains(msg, part) {
			t.Errorf("the error does not say %q: %s", part, msg)
		}
	}
}
