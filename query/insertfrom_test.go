package query

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type ifJob struct {
	ID       int64   `orm:"id,pk"`
	Kind     string  `orm:"kind"`
	Resource int64   `orm:"resource_id"`
	Note     *string `orm:"note"`
	State    string  `orm:"state,readonly"`
	Tags     []int   `orm:"tags,codec:json"`
}

type ifSource struct {
	ID    int64
	Name  string
	Score int64
}

func (ifJob) TableName() string    { return "jobs" }
func (ifSource) TableName() string { return "networks" }

var (
	ifKind     = Col[string]("kind")
	ifResource = Col[int64]("resource_id")
	ifID       = Col[int64]("id")
	ifName     = Col[string]("name")
	ifScore    = Col[int64]("score")
)

// TestInsertFromSQL: the statement of each dialect.
func TestInsertFromSQL(t *testing.T) {
	all := []dialect.Dialect{sqlgen.Postgres, sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL}
	kindOf := func(s liteorm.Session, src Subquery) *insertFromBuilder[ifJob] {
		return InsertFrom[ifJob](s, src).Set(ifKind.To("network"), ifResource.ToExpr("?", ifID))
	}
	from := func(s liteorm.Session) *SelectBuilder[ifSource] { return Select[ifSource](s) }
	for _, c := range []struct {
		what  string
		build func(s liteorm.Session) *insertFromBuilder[ifJob]
		want  []string // for each of all
		args  []any
	}{
		{
			"plain", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s).Filter(ifScore.Gt(3))).Set(Col[*string]("note").ToExpr("now()"), Col[[]int]("tags").To([]int{1}))
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id", "note", "tags") SELECT $1, "networks"."id", now(), $2 FROM "networks" WHERE "score" > $3`,
				`INSERT INTO "jobs" ("kind", "resource_id", "note", "tags") SELECT ?, "networks"."id", now(), ? FROM "networks" WHERE "score" > ?`,
				"INSERT INTO `jobs` (`kind`, `resource_id`, `note`, `tags`) SELECT ?, `networks`.`id`, now(), ? FROM `networks` WHERE `score` > ?",
				`INSERT INTO [jobs] ([kind], [resource_id], [note], [tags]) SELECT @p1, [networks].[id], now(), @p2 FROM [networks] WHERE [score] > @p3`,
			},
			[]any{"network", "[1]", int64(3)},
		},
		{
			"do nothing", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s)).OnConflict(OnConflict("kind", "resource_id").DoNothing())
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT $1, "networks"."id" FROM "networks" ON CONFLICT ("kind", "resource_id") DO NOTHING`,
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT ?, "networks"."id" FROM "networks" WHERE 1 = 1 ON CONFLICT ("kind", "resource_id") DO NOTHING`,
				"INSERT INTO `jobs` (`kind`, `resource_id`) SELECT ?, `_c2` FROM (SELECT (`networks`.`id`) AS `_c2` FROM `networks`) AS `_src` ON DUPLICATE KEY UPDATE `kind` = `kind`",
				`MERGE INTO [jobs] WITH (HOLDLOCK) AS tgt USING (SELECT @p1, [_c2], ROW_NUMBER() OVER (PARTITION BY [_c2] ORDER BY (SELECT NULL)) FROM (SELECT ([networks].[id]) AS [_c2] FROM [networks]) AS [_src]) AS src ([kind], [resource_id], [_nth]) ON tgt.[kind] = src.[kind] AND tgt.[resource_id] = src.[resource_id] WHEN NOT MATCHED AND (src.[_nth] = 1 OR src.[kind] IS NULL OR src.[resource_id] IS NULL) THEN INSERT ([kind], [resource_id]) VALUES (src.[kind], src.[resource_id]);`,
			},
			[]any{"network"},
		},
		{
			"do nothing on any key", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s).Limit(1)).OnConflict(OnConflict().DoNothing())
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT $1, "networks"."id" FROM "networks" LIMIT 1 ON CONFLICT DO NOTHING`,
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT ?, "networks"."id" FROM "networks" WHERE 1 = 1 LIMIT 1 ON CONFLICT DO NOTHING`,
				"", "",
			},
			[]any{"network"},
		},
		{
			"ordered, with a common table expression", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s).WithCTE("best", from(s).Filter(ifScore.Gt(3))).From("best").OrderBy(Desc(ifScore))).
					OnConflict(OnConflict("kind", "resource_id").DoNothing())
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id") WITH "best" AS (SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "score" > $1) SELECT $2, "best"."id" FROM "best" ORDER BY "best"."score" DESC ON CONFLICT ("kind", "resource_id") DO NOTHING`,
				`INSERT INTO "jobs" ("kind", "resource_id") WITH "best" AS (SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "score" > ?) SELECT ?, "best"."id" FROM "best" WHERE 1 = 1 ORDER BY "best"."score" DESC ON CONFLICT ("kind", "resource_id") DO NOTHING`,
				"INSERT INTO `jobs` (`kind`, `resource_id`) WITH `best` AS (SELECT `networks`.`id`, `networks`.`name`, `networks`.`score` FROM `networks` WHERE `score` > ?) SELECT ?, `_c2` FROM (SELECT (`best`.`id`) AS `_c2` FROM `best` ORDER BY `best`.`score` DESC LIMIT 9223372036854775807 OFFSET 0) AS `_src` ON DUPLICATE KEY UPDATE `kind` = `kind`",
				`WITH [best] AS (SELECT [networks].[id], [networks].[name], [networks].[score] FROM [networks] WHERE [score] > @p1) MERGE INTO [jobs] WITH (HOLDLOCK) AS tgt USING (SELECT @p2, [_c2], ROW_NUMBER() OVER (PARTITION BY [_c2] ORDER BY [_ord]) FROM (SELECT ([best].[id]) AS [_c2], RANK() OVER (ORDER BY [best].[score] DESC) AS [_ord] FROM [best] ORDER BY [best].[score] DESC OFFSET 0 ROWS) AS [_src]) AS src ([kind], [resource_id], [_nth]) ON tgt.[kind] = src.[kind] AND tgt.[resource_id] = src.[resource_id] WHEN NOT MATCHED AND (src.[_nth] = 1 OR src.[kind] IS NULL OR src.[resource_id] IS NULL) THEN INSERT ([kind], [resource_id]) VALUES (src.[kind], src.[resource_id]);`,
			},
			[]any{int64(3), "network"},
		},
		{
			"a union", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s).Filter(ifID.Eq(1)).Union(from(s).Filter(ifID.Eq(2))).OrderBy(Asc(ifID)).Limit(1))
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT $1, "networks"."id" FROM (SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "id" = $2 UNION SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "id" = $3) AS "networks" ORDER BY "networks"."id" ASC LIMIT 1`,
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT ?, "networks"."id" FROM (SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "id" = ? UNION SELECT "networks"."id", "networks"."name", "networks"."score" FROM "networks" WHERE "id" = ?) AS "networks" ORDER BY "networks"."id" ASC LIMIT 1`,
				"INSERT INTO `jobs` (`kind`, `resource_id`) SELECT ?, `networks`.`id` FROM (SELECT `networks`.`id`, `networks`.`name`, `networks`.`score` FROM `networks` WHERE `id` = ? UNION SELECT `networks`.`id`, `networks`.`name`, `networks`.`score` FROM `networks` WHERE `id` = ?) AS `networks` ORDER BY `networks`.`id` ASC LIMIT 1",
				`INSERT INTO [jobs] ([kind], [resource_id]) SELECT @p1, [networks].[id] FROM (SELECT [networks].[id], [networks].[name], [networks].[score] FROM [networks] WHERE [id] = @p2 UNION SELECT [networks].[id], [networks].[name], [networks].[score] FROM [networks] WHERE [id] = @p3) AS [networks] ORDER BY [networks].[id] ASC OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY`,
			},
			[]any{"network", int64(1), int64(2)},
		},
		{
			"distinct", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return kindOf(s, from(s).Distinct().Filter(ifScore.Gt(3)))
			},
			[]string{
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT $1, "_c2" FROM (SELECT DISTINCT ("networks"."id") AS "_c2" FROM "networks" WHERE "score" > $2) AS "_src"`,
				`INSERT INTO "jobs" ("kind", "resource_id") SELECT ?, "_c2" FROM (SELECT DISTINCT ("networks"."id") AS "_c2" FROM "networks" WHERE "score" > ?) AS "_src"`,
				"INSERT INTO `jobs` (`kind`, `resource_id`) SELECT ?, `_c2` FROM (SELECT DISTINCT (`networks`.`id`) AS `_c2` FROM `networks` WHERE `score` > ?) AS `_src`",
				`INSERT INTO [jobs] ([kind], [resource_id]) SELECT @p1, [_c2] FROM (SELECT DISTINCT ([networks].[id]) AS [_c2] FROM [networks] WHERE [score] > @p2) AS [_src]`,
			},
			[]any{"network", int64(3)},
		},
		{
			"a key, and a list", func(s liteorm.Session) *insertFromBuilder[ifJob] {
				return InsertFrom[ifJob](s, from(s)).Set(ifID.Unvalidated().To(5), ifKind.ToExpr("CASE WHEN ? IN ? THEN ? END -- why", ifID, []int{1, 2}, "x"))
			},
			[]string{
				"INSERT INTO \"jobs\" (\"id\", \"kind\") SELECT $1, CASE WHEN \"networks\".\"id\" IN ($2, $3) THEN $4 END -- why\n FROM \"networks\"",
				"INSERT INTO \"jobs\" (\"id\", \"kind\") SELECT ?, CASE WHEN \"networks\".\"id\" IN (?, ?) THEN ? END -- why\n FROM \"networks\"",
				"INSERT INTO `jobs` (`id`, `kind`) SELECT ?, CASE WHEN `networks`.`id` IN (?, ?) THEN ? END -- why\n FROM `networks`",
				"IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'[jobs]'), 'TableHasIdentity'), 1) = 1 SET IDENTITY_INSERT [jobs] ON; INSERT INTO [jobs] ([id], [kind]) SELECT @p1, CASE WHEN [networks].[id] IN (@p2, @p3) THEN @p4 END -- why\n FROM [networks]; IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'[jobs]'), 'TableHasIdentity'), 1) = 1 SET IDENTITY_INSERT [jobs] OFF",
			},
			[]any{int64(5), 1, 2, "x"},
		},
	} {
		for i, d := range all {
			ins, err := c.build(mockSession{d: d}).core.statement()
			if err != nil {
				t.Errorf("%s, %s: %v", c.what, d.Name(), err)
				continue
			}
			q, args, err := ins.Build(d)
			if c.want[i] == "" {
				if err == nil || !strings.Contains(err.Error(), "conflict column") {
					t.Errorf("%s, %s: %q, %v; want an error that asks for a conflict column", c.what, d.Name(), q, err)
				}
				continue
			}
			if err != nil || q != c.want[i] || !reflect.DeepEqual(args, c.args) {
				t.Errorf("%s, %s: %v\n got %s %v\nwant %s %v", c.what, d.Name(), err, q, args, c.want[i], c.args)
			}
		}
	}
}

// TestInsertFromCount: Exec counts what it inserted in the way that the database allows, and
// takes a count it can't trust for an error.
func TestInsertFromCount(t *testing.T) {
	ctx := t.Context()
	exec := func(s *fakeSession, conflict bool) (int64, error) {
		b := InsertFrom[ifJob](s, Select[ifSource](s)).Set(ifKind.To("network"), ifResource.ToExpr("?", ifID))
		if conflict {
			b.OnConflict(OnConflict("kind", "resource_id").DoNothing())
		}
		return b.Exec(ctx)
	}
	for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.SQLite} {
		s := &fakeSession{d: d, affected: 4}
		if n, err := exec(s, true); err != nil || n != 4 || len(s.queries) != 1 {
			t.Errorf("%s: %d, %v after %q", d.Name(), n, err, s.queries)
		}
	}
	one := func(v any) func(string, []any) *fakeRows {
		return func(string, []any) *fakeRows { return &fakeRows{cols: []string{"n"}, data: [][]any{{v}}} }
	}
	s := &fakeSession{d: sqlgen.MSSQL, affected: 9, result: one(int64(4))}
	if n, err := exec(s, false); err != nil || n != 4 || len(s.queries) != 1 || !strings.HasSuffix(s.queries[0], "; SELECT ROWCOUNT_BIG()") {
		t.Errorf("mssql: %d, %v after %q", n, err, s.queries)
	}
	s = &fakeSession{d: sqlgen.MySQL, affected: 9}
	if n, err := exec(s, false); err != nil || n != 9 || len(s.queries) != 1 {
		t.Errorf("mysql, without a conflict clause: %d, %v after %q", n, err, s.queries)
	}
	s = &fakeSession{d: sqlgen.MySQL, affected: 9, result: one(int64(5))}
	if _, err := exec(s, true); err == nil || !strings.Contains(err.Error(), "doesn't tell how many rows") {
		t.Errorf("mysql, a count of another statement: %v", err)
	}
	want := "INSERT INTO `jobs` (`kind`, `resource_id`) SELECT IF(@liteorm_rows := @liteorm_rows + 1, ?, NULL), `_c2` FROM (SELECT (`networks`.`id`) AS `_c2` FROM `networks`) AS `_src` ON DUPLICATE KEY UPDATE `kind` = IF(@liteorm_rows := @liteorm_rows - 1, `kind`, `kind`)"
	if len(s.queries) != 3 || !strings.HasPrefix(s.queries[0], "SET @liteorm_rows = ") || s.queries[1] != want || s.queries[2] != "SELECT @liteorm_rows" {
		t.Errorf("mysql ran %q", s.queries)
	}
}

// TestInsertFromErrors: what can't work is an error before anything runs.
func TestInsertFromErrors(t *testing.T) {
	ctx := t.Context()
	set := []Assignment{ifKind.To("network"), ifResource.ToExpr("?", ifID)}
	oc := OnConflict("kind", "resource_id").DoNothing()
	for _, c := range []struct {
		what string
		set  []Assignment
		oc   *OnConflictSpec
		src  func(s liteorm.Session) Subquery
		want string
	}{
		{what: "no Set", want: `an insert into "jobs" from a query needs a Set`},
		{what: "no source", set: set, src: func(liteorm.Session) Subquery { return nil }, want: "has no query to read its rows from"},
		{what: "an empty assignment", set: []Assignment{{}}, want: "empty Assignment"},
		{what: "an unknown column", set: []Assignment{ifName.To("x")}, want: `unknown column "name" on table "jobs"`},
		{what: "a column of another table", set: []Assignment{ifKind.Of("networks").To("x")}, want: `cannot assign column "kind" of "networks"`},
		{what: "a column twice", set: append(slices.Clone(set), ifKind.ToExpr("'x'")), want: `assigns column "kind" twice`},
		{what: "a readonly column", set: []Assignment{Col[string]("state").To("x")}, want: `cannot assign column "state": its field is not creatable`},
		{what: "a key the database assigns", set: []Assignment{ifID.To(1)}, want: `cannot assign column "id": the database assigns this key`},
		{what: "a wrong type", set: []Assignment{Col[int64]("kind").To(1)}, want: `column "kind" of table "jobs" is a string field`},
		{what: "a NULL that isn't readable", set: []Assignment{ifKind.ToNull()}, want: `column "kind" of table "jobs" cannot be set to NULL`},
		{what: "an increment", set: []Assignment{ifResource.Inc(1)}, want: `cannot change column "resource_id" with Inc or Dec`},
		{what: "an empty expression", set: []Assignment{ifKind.ToExpr(" ")}, want: "has no expression"},
		{what: "an unknown column of the source", set: []Assignment{ifKind.ToExpr("?", Col[string]("note"))}, want: `unknown column "note" on table "networks"`},
		{what: "too few markers", set: []Assignment{ifKind.ToExpr("name", ifName)}, want: `the expression "name" has fewer ? markers than arguments`},
		{what: "a proposed row", set: []Assignment{ifKind.ToExpr("?", ifName.Proposed())}, want: "Proposed row"},
		{what: "an unknown column in a filter", set: set, src: func(s liteorm.Session) Subquery { return Select[ifSource](s).Filter(ifKind.Eq("x")) }, want: `unknown column "kind" on table "networks"`},
		{what: "an unknown column in the order of a union", set: set, src: func(s liteorm.Session) Subquery {
			return Select[ifSource](s).Union(Select[ifSource](s)).OrderBy(Asc(ifKind))
		}, want: `unknown column "kind" on table "networks"`},
		{what: "a conflict column that isn't written", set: set, oc: new(OnConflict("id").DoNothing()), want: `does not write conflict column "id"`},
		{what: "a filter with DoNothing", set: set, oc: new(oc.Filter(ifKind.Eq("x"))), want: "Filter chooses the rows to update"},
		{what: "an update with DoNothing", set: set, oc: &OnConflictSpec{Columns: []string{"kind"}, Update: []string{"kind"}, Action: UpsertDoNothing}, want: "DO NOTHING takes no update columns"},
	} {
		for _, d := range []dialect.Dialect{sqlgen.Postgres, sqlgen.SQLite, sqlgen.MySQL, sqlgen.MSSQL} {
			s := &fakeSession{d: d}
			var src Subquery = Select[ifSource](s)
			if c.src != nil {
				src = c.src(s)
			}
			b := InsertFrom[ifJob](s, src).Set(c.set...)
			if c.oc != nil {
				b.OnConflict(*c.oc)
			}
			if _, err := b.Exec(ctx); err == nil || !strings.Contains(err.Error(), c.want) || len(s.queries) > 0 {
				t.Errorf("%s, %s: %v after %q; want %q", c.what, d.Name(), err, s.queries, c.want)
			}
			if d == sqlgen.MySQL {
				if _, err := b.Returning(ctx); !errors.Is(err, liteorm.ErrUnsupported) {
					t.Errorf("%s: Returning gives %v", c.what, err)
				}
			}
		}
	}
}
