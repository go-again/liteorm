package query

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type defRow struct {
	ID    int64   `orm:"id,omitzero"`
	Slug  string  `orm:"slug,unique"`
	Role  string  `gorm:"default:member"`
	Token string  `orm:"token,default:(token()),omitzero"`
	Note  *string `orm:"note,default:null,omitzero"`
}

func (defRow) TableName() string { return "def_rows" }

// TestInsertDefaultsStatements: rows that leave the same columns to the server share a
// statement, and a constant default is a value like any other.
func TestInsertDefaultsStatements(t *testing.T) {
	ctx := t.Context()
	rows := func() []defRow {
		return []defRow{{Slug: "a"}, {Slug: "b", Role: "admin"}, {ID: 9, Slug: "c"}, {Slug: "d", Token: "t"}}
	}
	for _, c := range []struct {
		d     dialect.Dialect
		many  []string
		one   string
		upset string // an upsert of rows without a token, which the existing row keeps
	}{
		{
			sqlgen.SQLite,
			[]string{
				`INSERT INTO "def_rows" ("slug", "role", "note") VALUES (?, ?, ?), (?, ?, ?)`,
				`INSERT INTO "def_rows" ("id", "slug", "role", "note") VALUES (?, ?, ?, ?)`,
				`INSERT INTO "def_rows" ("slug", "role", "token", "note") VALUES (?, ?, ?, ?)`,
			},
			`INSERT INTO "def_rows" ("slug", "role", "note") VALUES (?, ?, ?) RETURNING "id", "token"`,
			`INSERT INTO "def_rows" ("slug", "role", "note") VALUES (?, ?, ?) ON CONFLICT ("slug") DO UPDATE SET "role" = EXCLUDED."role", "note" = EXCLUDED."note"`,
		},
		{
			sqlgen.Postgres,
			[]string{
				`INSERT INTO "def_rows" ("slug", "role", "note") VALUES ($1, $2, $3), ($4, $5, $6)`,
				`INSERT INTO "def_rows" ("id", "slug", "role", "note") VALUES ($1, $2, $3, $4)`,
				`INSERT INTO "def_rows" ("slug", "role", "token", "note") VALUES ($1, $2, $3, $4)`,
			},
			`INSERT INTO "def_rows" ("slug", "role", "note") VALUES ($1, $2, $3) RETURNING "id", "token"`,
			`INSERT INTO "def_rows" ("slug", "role", "note") VALUES ($1, $2, $3) ON CONFLICT ("slug") DO UPDATE SET "role" = EXCLUDED."role", "note" = EXCLUDED."note"`,
		},
		{
			sqlgen.MySQL,
			[]string{
				"INSERT INTO `def_rows` (`slug`, `role`, `note`) VALUES (?, ?, ?), (?, ?, ?)",
				"INSERT INTO `def_rows` (`id`, `slug`, `role`, `note`) VALUES (?, ?, ?, ?)",
				"INSERT INTO `def_rows` (`slug`, `role`, `token`, `note`) VALUES (?, ?, ?, ?)",
			},
			"INSERT INTO `def_rows` (`slug`, `role`, `note`) VALUES (?, ?, ?)",
			"INSERT INTO `def_rows` (`slug`, `role`, `note`) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE `role` = VALUES(`role`), `note` = VALUES(`note`)",
		},
		{
			sqlgen.MSSQL,
			[]string{
				`INSERT INTO [def_rows] ([slug], [role], [note]) VALUES (@p1, @p2, @p3), (@p4, @p5, @p6)`,
				`IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'[def_rows]'), 'TableHasIdentity'), 1) = 1 SET IDENTITY_INSERT [def_rows] ON; INSERT INTO [def_rows] ([id], [slug], [role], [note]) VALUES (@p1, @p2, @p3, @p4); IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'[def_rows]'), 'TableHasIdentity'), 1) = 1 SET IDENTITY_INSERT [def_rows] OFF`,
				`INSERT INTO [def_rows] ([slug], [role], [token], [note]) VALUES (@p1, @p2, @p3, @p4)`,
			},
			"", "",
		},
	} {
		s := &fakeSession{d: c.d}
		vs := rows()
		if err := NewRepo[defRow](s).InsertMany(ctx, vs); err != nil || !slices.Equal(s.queries, c.many) {
			t.Errorf("%s: %v\n got %q\nwant %q", c.d.Name(), err, s.queries, c.many)
		}
		if vs[0].Role != "member" || vs[1].Role != "admin" || vs[0].Token != "" || !reflect.DeepEqual(s.args[0], []any{"a", "member", nil, "b", "admin", nil}) {
			t.Errorf("%s: the rows are %+v, the first statement binds %v", c.d.Name(), vs, s.args[0])
		}
		if c.one == "" {
			continue
		}
		s = &fakeSession{d: c.d}
		v := defRow{Slug: "a"}
		if err := NewRepo[defRow](s).Insert(ctx, &v); err != nil || s.queries[0] != c.one || v.Role != "member" {
			t.Errorf("%s: %v, %+v\n got %s\nwant %s", c.d.Name(), err, v, s.queries[0], c.one)
		}
		s = &fakeSession{d: c.d}
		if err := NewRepo[defRow](s).UpsertMany(ctx, []defRow{{Slug: "a"}}, OnConflict("slug")); err != nil || s.queries[0] != c.upset {
			t.Errorf("%s: %v\n got %s\nwant %s", c.d.Name(), err, s.queries[0], c.upset)
		}
	}
}

// copySession records the columns of each bulk copy.
type copySession struct {
	*fakeSession
	copies *[][]string
	err    error // what a copy returns
}

func (s copySession) Querier() liteorm.Querier { return s }

func (s copySession) CopyFrom(_ context.Context, _ string, cols []string, _ liteorm.RowSource) (int64, error) {
	*s.copies = append(*s.copies, cols)
	return 0, s.err
}

// TestInsertDefaultsCopy: rows that leave the same columns to the server go by the bulk copy
// of the backend, and others by statements.
func TestInsertDefaultsCopy(t *testing.T) {
	for what, c := range map[string]struct {
		rows   []defRow
		copied []string // nil for statements
	}{
		"alike":        {[]defRow{{Slug: "a"}, {Slug: "b", Role: "r"}}, []string{"slug", "role", "note"}},
		"alike, keyed": {[]defRow{{ID: 1, Token: "x"}, {ID: 2, Token: "y"}}, []string{"id", "slug", "role", "token", "note"}},
		"mixed":        {[]defRow{{ID: 1}, {}}, nil},
	} {
		var copies [][]string
		s := copySession{&fakeSession{d: sqlgen.Postgres}, &copies, nil}
		if err := NewRepo[defRow](s).InsertMany(t.Context(), c.rows); err != nil {
			t.Fatal(err)
		}
		if c.copied == nil && (len(copies) > 0 || len(s.queries) != 2) || c.copied != nil && !reflect.DeepEqual(copies, [][]string{c.copied}) {
			t.Errorf("%s: copied %q, ran %q; want a copy of %q", what, copies, s.queries, c.copied)
		}
	}
}

// TestInsertManyWithoutCopy: rows that the bulk copy of the backend can't write go by
// statements, and another error of it is the error of the insert.
func TestInsertManyWithoutCopy(t *testing.T) {
	type plainRow struct {
		ID   int64  `orm:"id,pk,noauto"`
		Name string `orm:"name"`
	}
	refused := fmt.Errorf("no copy: %w", liteorm.ErrUnsupported)
	for _, c := range []struct {
		err  error
		runs int
	}{{refused, 1}, {errors.New("broken"), 0}} {
		var copies [][]string
		s := copySession{&fakeSession{d: sqlgen.Postgres}, &copies, c.err}
		for what, err := range map[string]error{
			"plain":         NewRepo[plainRow](s).InsertMany(t.Context(), []plainRow{{ID: 1}, {ID: 2}}),
			"with defaults": NewRepo[defRow](s).InsertMany(t.Context(), []defRow{{Slug: "a"}, {Slug: "b"}}),
		} {
			if (err == nil) != (c.runs > 0) || err != nil && !errors.Is(err, c.err) {
				t.Errorf("%s, a copy that returns %v: %v", what, c.err, err)
			}
		}
		if len(copies) != 2 || len(s.queries) != 2*c.runs {
			t.Errorf("a copy that returns %v: %d copies and then %q", c.err, len(copies), s.queries)
		}
	}
}
