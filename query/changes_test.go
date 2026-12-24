package query

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// chDoc has a codec, a declared type, a column reads leave out and one named as
// the row versions are.
type chDoc struct {
	ID     int64
	Title  string   `orm:"title,type:varchar(20)"`
	Tags   []string `orm:"tags,codec:json"`
	Secret string   `orm:"secret,writeonly"`
	Old    string   `orm:"old"`
}

func (chDoc) TableName() string { return "docs" }

func postgresWithOld() dialect.Dialect {
	return sqlgen.PostgresFor(sqlgen.PostgresServer{ReturningOld: true})
}

func TestReturningChanges_SQL(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		want string
	}{
		{postgresWithOld(), `UPDATE "docs" SET "title" = $1 WHERE "id" = $2 RETURNING WITH (OLD AS liteorm_old, NEW AS liteorm_new) ` +
			`liteorm_old."id", liteorm_old."title", liteorm_old."tags", liteorm_old."old", ` +
			`liteorm_new."id", liteorm_new."title", liteorm_new."tags", liteorm_new."old"`},
		{sqlgen.MSSQL, `DECLARE @changes TABLE ([b0] BIGINT, [b1] NVARCHAR(MAX), [b2] NVARCHAR(MAX), [b3] NVARCHAR(MAX), ` +
			`[a0] BIGINT, [a1] NVARCHAR(MAX), [a2] NVARCHAR(MAX), [a3] NVARCHAR(MAX)); ` +
			`UPDATE [docs] SET [title] = @p1 OUTPUT DELETED.[id], DELETED.[title], DELETED.[tags], DELETED.[old], ` +
			`INSERTED.[id], INSERTED.[title], INSERTED.[tags], INSERTED.[old] INTO @changes WHERE [id] = @p2; ` +
			`SELECT [b0] AS [id], [b1] AS [title], [b2] AS [tags], [b3] AS [old], [a0] AS [id], [a1] AS [title], [a2] AS [tags], [a3] AS [old] FROM @changes`},
	} {
		s := &fakeSession{d: c.d}
		if _, err := Update[chDoc](s).Set(Col[string]("title").To("t")).Filter(Col[int64]("id").Eq(1)).ReturningChanges(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := s.queries[0]; got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.d.Name(), got, c.want)
		}
	}
}

// The halves of a row are told apart by position, and each goes through the
// fields' codecs.
func TestReturningChanges_Scan(t *testing.T) {
	cols := []string{"id", "title", "tags", "old", "id", "title", "tags", "old"}
	s := &fakeSession{d: postgresWithOld(), result: func(string, []any) *fakeRows {
		return &fakeRows{cols: cols, data: [][]any{
			{int64(1), "a", `["x"]`, "o", int64(1), "b", `["x","y"]`, "o"},
			{int64(2), "c", nil, "", int64(2), "b", `[]`, "p"},
		}}
	}}
	up := func() *UpdateBuilder[chDoc] {
		return Update[chDoc](s).Set(Col[string]("title").To("b")).Where("1 = 1")
	}
	got, err := up().ReturningChanges(t.Context())
	want := []Change[chDoc]{
		{Before: chDoc{ID: 1, Title: "a", Tags: []string{"x"}, Old: "o"}, After: chDoc{ID: 1, Title: "b", Tags: []string{"x", "y"}, Old: "o"}},
		{Before: chDoc{ID: 2, Title: "c"}, After: chDoc{ID: 2, Title: "b", Tags: []string{}, Old: "p"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %+v, %v\nwant %+v", got, err, want)
	}

	cols = cols[:7]
	if got, err := up().ReturningChanges(t.Context()); err == nil || got != nil {
		t.Errorf("a result of 7 columns read as pairs: %v, %v", got, err)
	}
}

// A dialect without the feature refuses the build and runs nothing; so does an
// UPDATE with no WHERE on one that has it.
func TestReturningChanges_Refused(t *testing.T) {
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.MySQL, sqlgen.Postgres} {
		s := &fakeSession{d: d}
		_, err := Update[chDoc](s).Set(Col[string]("title").To("t")).Where("id = 1").ReturningChanges(t.Context())
		if !errors.Is(err, liteorm.ErrUnsupported) || !strings.Contains(err.Error(), "old rows of an UPDATE") {
			t.Errorf("%s: err = %v, want ErrUnsupported naming the feature", d.Name(), err)
		}
		if len(s.queries) != 0 {
			t.Errorf("%s: ran %q", d.Name(), s.queries)
		}
		if _, _, err := (sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "a"}}, Returning: []string{"a"}, Changes: true}).Build(d); !errors.Is(err, liteorm.ErrUnsupported) {
			t.Errorf("%s: Build = %v, want ErrUnsupported", d.Name(), err)
		}
	}
	s := &fakeSession{d: sqlgen.MSSQL}
	if _, err := Update[chDoc](s).Set(Col[string]("title").To("t")).ReturningChanges(t.Context()); !errors.Is(err, ErrUnfilteredWrite) || len(s.queries) != 0 {
		t.Errorf("no WHERE: %v, ran %q; want ErrUnfilteredWrite", err, s.queries)
	}
}
