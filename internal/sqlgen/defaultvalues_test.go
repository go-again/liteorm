package sqlgen_test

import (
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// An INSERT of one row with no columns renders the dialect's all-defaults form,
// with the returning clause where the key is read back.
func TestInsertDefaultValues(t *testing.T) {
	ins := sqlgen.Insert{Table: "t", Rows: [][]any{{}}}
	ret := ins
	ret.Returning, ret.ReturningTypes = []string{"id"}, []string{"BIGINT"}
	for _, c := range []struct {
		d         dialect.Dialect
		plain, rt string
	}{
		{sqlgen.SQLite, `INSERT INTO "t" DEFAULT VALUES`, `INSERT INTO "t" DEFAULT VALUES RETURNING "id"`},
		{sqlgen.Postgres, `INSERT INTO "t" DEFAULT VALUES`, `INSERT INTO "t" DEFAULT VALUES RETURNING "id"`},
		{sqlgen.MySQL, "INSERT INTO `t` () VALUES ()", "INSERT INTO `t` () VALUES ()"},
		{sqlgen.MSSQL, `INSERT INTO [t] DEFAULT VALUES`,
			`DECLARE @inserted TABLE ([id] BIGINT); INSERT INTO [t] OUTPUT INSERTED.[id] INTO @inserted DEFAULT VALUES; SELECT [id] FROM @inserted`},
	} {
		for _, tc := range []struct {
			ins  sqlgen.Insert
			want string
		}{{ins, c.plain}, {ret, c.rt}} {
			q, args, err := tc.ins.Build(c.d)
			if err != nil || q != tc.want || len(args) != 0 {
				t.Errorf("%s: Build = %q %v %v, want %q", c.d.Name(), q, args, err, tc.want)
			}
		}
	}
}

// An all-defaults INSERT takes one row and no conflict clause.
func TestInsertDefaultValuesRejects(t *testing.T) {
	for name, c := range map[string]struct {
		ins  sqlgen.Insert
		want string
	}{
		"two rows": {sqlgen.Insert{Table: "t", Rows: [][]any{{}, {}}},
			`liteorm: INSERT into "t" has no columns, so it writes one row of defaults; got 2 rows`},
		"upsert": {sqlgen.Insert{Table: "t", Rows: [][]any{{}}, OnConflict: &sqlgen.Conflict{Columns: []string{"id"}, Action: sqlgen.ConflictDoNothing}},
			`liteorm: upsert into "t" has no columns`},
		"no rows": {sqlgen.Insert{Table: "t"}, `liteorm: INSERT into "t" has no rows`},
	} {
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
			_, _, err := c.ins.Build(d)
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Errorf("%s on %s: err = %v, want %s", name, d.Name(), err, c.want)
			}
		}
	}
}

// An INSERT that gives the auto-increment column a value switches IDENTITY_INSERT on
// around itself on SQL Server, in every form, and is an ordinary one elsewhere.
func TestInsertWritesAutoIncrement(t *testing.T) {
	plain := sqlgen.Insert{Table: "t", Columns: []string{"id", "a"}, Rows: [][]any{{5, 1}}}
	ret, upsert := plain, plain
	ret.Returning, ret.ReturningTypes = []string{"a"}, []string{"BIGINT"}
	upsert.OnConflict = &sqlgen.Conflict{Columns: []string{"id"}, Update: []string{"a"}}
	for name, c := range map[string]struct {
		ins  sqlgen.Insert
		want string
	}{
		"plain":     {plain, `INSERT INTO [t] ([id], [a]) VALUES (@p1, @p2)`},
		"returning": {ret, `DECLARE @inserted TABLE ([a] BIGINT); INSERT INTO [t] ([id], [a]) OUTPUT INSERTED.[a] INTO @inserted VALUES (@p1, @p2); SELECT [a] FROM @inserted`},
		"upsert": {upsert, `MERGE INTO [t] WITH (HOLDLOCK) AS tgt USING (VALUES (@p1, @p2)) AS src ([id], [a]) ON tgt.[id] = src.[id]` +
			` WHEN MATCHED THEN UPDATE SET tgt.[a] = src.[a] WHEN NOT MATCHED THEN INSERT ([id], [a]) VALUES (src.[id], src.[a])`},
	} {
		set := c.ins
		set.WritesAutoIncrement = true
		const identity = "IF ISNULL(OBJECTPROPERTY(OBJECT_ID(N'[t]'), 'TableHasIdentity'), 1) = 1 SET IDENTITY_INSERT [t] "
		want := identity + "ON; " + c.want + "; " + identity + "OFF"
		if q, args, err := set.Build(sqlgen.MSSQL); err != nil || q != want || len(args) != 2 {
			t.Errorf("%s: Build = %q %v %v, want %q", name, q, args, err, want)
		}
		for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL} {
			got, _, err := set.Build(d)
			if q, _, _ := c.ins.Build(d); err != nil || got != q {
				t.Errorf("%s on %s: %q %v, want %q", name, d.Name(), got, err, q)
			}
		}
	}
}
