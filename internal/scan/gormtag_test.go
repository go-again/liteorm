package scan

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

// A gorm tag value may carry a literal ';' escaped as `\;`; only an unescaped
// ';' separates options.
func TestParseGormTagEscapedSemicolon(t *testing.T) {
	cases := []struct {
		tag  string
		want map[string]string
	}{
		{`default:'a\;b'`, map[string]string{"default": "'a;b'"}},
		{`column:x;default:'a\;b\;c';not null`, map[string]string{"column": "x", "default": "'a;b;c'", "not null": ""}},
		{`check:a <> 'x\;y';size:10`, map[string]string{"check": "a <> 'x;y'", "size": "10"}},
		{`default:x\`, map[string]string{"default": `x\`}},
	}
	for _, c := range cases {
		if got := ParseGormTag(c.tag); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseGormTag(%q) = %q, want %q", c.tag, got, c.want)
		}
	}
	type escaped struct {
		Name string `gorm:"column:the\\;name"`
	}
	ci, err := ResolveColumn(reflect.TypeFor[escaped]().Field(0))
	if err != nil {
		t.Fatal(err)
	}
	if ci.Name != "the;name" {
		t.Errorf("column = %q, want %q", ci.Name, "the;name")
	}
}

// valueRows is an in-memory Rows over fixed row values, assigned to each
// scan destination through sql.Scanner or a plain pointer.
type valueRows struct {
	cols []string
	vals [][]any
	i    int
}

func (r *valueRows) Next() bool                 { r.i++; return r.i <= len(r.vals) }
func (r *valueRows) Columns() ([]string, error) { return r.cols, nil }
func (r *valueRows) Close() error               { return nil }
func (r *valueRows) Err() error                 { return nil }
func (r *valueRows) Scan(dest ...any) error {
	row := r.vals[r.i-1]
	for i, d := range dest {
		if s, ok := d.(interface{ Scan(any) error }); ok {
			if err := s.Scan(row[i]); err != nil {
				return err
			}
			continue
		}
		reflect.ValueOf(d).Elem().Set(reflect.ValueOf(row[i]))
	}
	return nil
}

type permRead struct {
	ID       int64
	Plain    string
	WriteOrm string `orm:"write_orm,writeonly"`
	Hidden   string `gorm:"->:false"`
	NoRead   string `gorm:"->:false;<-"`
	ReadOnly string `gorm:"->"`
}

// A field that is not readable (orm writeonly, gorm ->:false) is never filled
// by a read, even when the row carries its column.
func TestScanSkipsUnreadableFields(t *testing.T) {
	rows := &valueRows{
		cols: []string{"id", "plain", "write_orm", "hidden", "no_read", "read_only"},
		vals: [][]any{{int64(1), "p", "w", "h", "n", "r"}},
	}
	got, err := All[permRead](rows, Mode{})
	if err != nil {
		t.Fatal(err)
	}
	want := permRead{ID: 1, Plain: "p", ReadOnly: "r"}
	if len(got) != 1 || got[0] != want {
		t.Errorf("All = %+v, want [%+v]", got, want)
	}
}

type base struct {
	ID        int64
	CreatedAt time.Time
	hidden    string //nolint:unused // an unexported field of the embed stays out
}

type ptrBase struct{ Extra string }

type withUnexportedEmbed struct {
	base
	*ptrBase
	Name string
}

// An anonymous embed of an unexported struct type flattens its exported
// fields, which reads and writes reach through the embed; a pointer to an
// unexported struct type cannot be set through and stays out.
func TestPlanFlattensUnexportedEmbed(t *testing.T) {
	if got, want := planColumns(reflect.TypeFor[withUnexportedEmbed]()), []string{"id", "created_at", "name"}; !slices.Equal(got, want) {
		t.Fatalf("columns = %v, want %v", got, want)
	}
	now := time.Now().UTC()
	rows := &valueRows{cols: []string{"id", "created_at", "name"}, vals: [][]any{{int64(7), now, "n"}}}
	got, err := All[withUnexportedEmbed](rows, Mode{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != 7 || !got[0].CreatedAt.Equal(now) || got[0].Name != "n" {
		t.Fatalf("All = %+v", got)
	}
	vals, err := EncodeValues(nil, &got[0], []string{"id", "created_at", "name"})
	if err != nil {
		t.Fatal(err)
	}
	if vals[0] != int64(7) || vals[2] != "n" {
		t.Errorf("EncodeValues = %v", vals)
	}
	SetPrimaryKey(reflect.ValueOf(&got[0]).Elem(), 9)
	if got[0].ID != 9 {
		t.Errorf("SetPrimaryKey: ID = %d, want 9", got[0].ID)
	}
}
