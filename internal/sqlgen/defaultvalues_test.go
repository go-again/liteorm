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
