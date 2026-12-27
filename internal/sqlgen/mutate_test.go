package sqlgen_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// TestUpdateDeleteOutputMSSQL: on an OUTPUT dialect, UPDATE and DELETE with
// Returning route the OUTPUT rows INTO a table variable and select it back (valid
// on tables with triggers, where a bare OUTPUT is rejected). OUTPUT sits after
// SET and before FROM and WHERE.
func TestUpdateDeleteOutputMSSQL(t *testing.T) {
	where := []sqlgen.Expr{{SQL: "id = ?", Args: []any{1}}}
	up := sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "n", Arg: 1}}, Where: where,
		Returning: []string{"id", "n"}, ReturningTypes: []string{"BIGINT", "NVARCHAR(MAX)"}}
	for _, tc := range []struct {
		name string
		b    interface {
			Build(dialect.Dialect) (string, []any, error)
		}
		want string
	}{
		{"update", up,
			`DECLARE @inserted TABLE ([id] BIGINT, [n] NVARCHAR(MAX)); UPDATE [t] SET [n] = @p1 OUTPUT INSERTED.[id], INSERTED.[n] INTO @inserted WHERE id = @p2; SELECT [id], [n] FROM @inserted`},
		{"update from", func() sqlgen.Update {
			u := up
			u.From = &sqlgen.Expr{SQL: "(VALUES (?)) AS src (k)", Args: []any{2}}
			return u
		}(),
			`DECLARE @inserted TABLE ([id] BIGINT, [n] NVARCHAR(MAX)); UPDATE [t] SET [n] = @p1 OUTPUT INSERTED.[id], INSERTED.[n] INTO @inserted FROM (VALUES (@p2)) AS src (k) WHERE id = @p3; SELECT [id], [n] FROM @inserted`},
		{"delete", sqlgen.Delete{Table: "t", Where: where, Returning: []string{"id"}, ReturningTypes: []string{"BIGINT"}},
			`DECLARE @deleted TABLE ([id] BIGINT); DELETE FROM [t] OUTPUT DELETED.[id] INTO @deleted WHERE id = @p1; SELECT [id] FROM @deleted`},
	} {
		q, _, err := tc.b.Build(sqlgen.MSSQL)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if q != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, q, tc.want)
		}
	}

	// Without one type per returned column the table variable cannot be declared.
	bad := up
	bad.ReturningTypes = nil
	if _, _, err := bad.Build(sqlgen.MSSQL); err == nil {
		t.Error("UPDATE OUTPUT without returning types should error")
	}
	if _, _, err := (sqlgen.Delete{Table: "t", Where: where, Returning: []string{"id"}}).Build(sqlgen.MSSQL); err == nil {
		t.Error("DELETE OUTPUT without returning types should error")
	}

	// RETURNING dialects ignore ReturningTypes and put RETURNING at the end.
	q, _, _ := up.Build(sqlgen.Postgres)
	if want := `UPDATE "t" SET "n" = $1 WHERE id = $2 RETURNING "id", "n"`; q != want {
		t.Errorf("UPDATE RETURNING on pg: got %s, want %s", q, want)
	}
	q, _, _ = (sqlgen.Delete{Table: "t", Where: where, Returning: []string{"id"}}).Build(sqlgen.SQLite)
	if want := `DELETE FROM "t" WHERE id = ? RETURNING "id"`; q != want {
		t.Errorf("DELETE RETURNING on sqlite: got %s, want %s", q, want)
	}
}

func TestOutputColumnType(t *testing.T) {
	for goType, want := range map[string]string{
		"int64":     "BIGINT",
		"int32":     "INT",
		"bool":      "BIT",
		"float64":   "FLOAT",
		"[]byte":    "VARBINARY(MAX)",
		"time.Time": "DATETIME2",
		"string":    "NVARCHAR(MAX)",
		"struct":    "NVARCHAR(MAX)",
		"":          "NVARCHAR(MAX)",
	} {
		if got := sqlgen.OutputColumnType(sqlgen.MSSQL, goType); got != want {
			t.Errorf("OutputColumnType(%q) = %q, want %q", goType, got, want)
		}
	}
}

func TestInsertGuards(t *testing.T) {
	if _, _, err := (sqlgen.Insert{Table: "t", Rows: [][]any{{1}}}).Build(sqlgen.SQLite); err == nil {
		t.Error("zero columns should error")
	}
	if _, _, err := (sqlgen.Insert{Table: "t", Columns: []string{"a", "b"}, Rows: [][]any{{1}}}).Build(sqlgen.SQLite); err == nil {
		t.Error("row/column arity mismatch should error")
	}
}

// TestUpsertShapeErrors: Build rejects conflict shapes that would render invalid
// SQL, on every dialect where they would, and accepts the valid ones.
func TestUpsertShapeErrors(t *testing.T) {
	all := []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL}
	ins := func(c sqlgen.Conflict) sqlgen.Insert {
		return sqlgen.Insert{Table: "users", Columns: []string{"name", "email"}, Rows: [][]any{{"a", "a@x"}}, OnConflict: &c}
	}
	cases := []struct {
		name    string
		ins     sqlgen.Insert
		wantErr []dialect.Dialect // dialects that must reject it; the rest must accept it
	}{
		{"update", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}}), nil},
		{"nothing", ins(sqlgen.Conflict{Columns: []string{"email"}, Action: sqlgen.ConflictDoNothing}), nil},
		{"update with no update columns", ins(sqlgen.Conflict{Columns: []string{"email"}}), all},
		{"no target, no update columns", ins(sqlgen.Conflict{}), all},
		{"nothing with no target", ins(sqlgen.Conflict{Action: sqlgen.ConflictDoNothing}), []dialect.Dialect{sqlgen.MSSQL}},
		{"update with no target", ins(sqlgen.Conflict{Update: []string{"name"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Update: []string{"name"}}), all},
		{"nothing, target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Action: sqlgen.ConflictDoNothing}), all},
		{"one of two targets not inserted", ins(sqlgen.Conflict{Columns: []string{"email", "id"}, Update: []string{"name"}}), all},
		{"target in another letter case", ins(sqlgen.Conflict{Columns: []string{"Email"}, Update: []string{"name"}}), nil},
		{"update column not inserted", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"age"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"nothing with update columns", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Action: sqlgen.ConflictDoNothing}), all},
		{"update on a condition", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Where: []sqlgen.Expr{{SQL: "1 = 1"}}}), []dialect.Dialect{sqlgen.MySQL}},
		{"nothing on a condition", ins(sqlgen.Conflict{Columns: []string{"email"}, Action: sqlgen.ConflictDoNothing, Where: []sqlgen.Expr{{SQL: "1 = 1"}}}), all},
		{"condition without a marker", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Where: []sqlgen.Expr{{SQL: "1 = 1", Args: []any{sqlgen.ColumnRef{Column: "name"}}}}}), all},
		{"condition on a value that isn't inserted", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Where: []sqlgen.Expr{{SQL: "? = 1", Args: []any{sqlgen.ColumnRef{Column: "age", Proposed: true}}}}}), all},
		{"unknown action", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Action: sqlgen.ConflictDoNothing + 1}), all},
	}
	for _, c := range cases {
		for _, d := range all {
			_, _, err := c.ins.Build(d)
			if want := slices.Contains(c.wantErr, d); want != (err != nil) {
				t.Errorf("%s on %s: err = %v, want error %v", c.name, d.Name(), err, want)
			}
		}
	}
}

// TestConflictActionString: each action prints its token, and a value outside
// the constants prints its number.
func TestConflictActionString(t *testing.T) {
	for a, want := range map[sqlgen.ConflictAction]string{
		sqlgen.ConflictDoUpdate:  "do-update",
		sqlgen.ConflictDoNothing: "do-nothing",
		sqlgen.ConflictAction(7): "ConflictAction(7)",
	} {
		if got := a.String(); got != want {
			t.Errorf("ConflictAction(%d).String() = %q, want %q", uint8(a), got, want)
		}
	}
}

// TestConflictSet: the assignments of an upsert name the existing row and the
// proposed one as each dialect's syntax does, after the columns that take their
// proposed value, with their arguments behind those of the rows.
func TestConflictSet(t *testing.T) {
	existing := func(c string) sqlgen.ColumnRef { return sqlgen.ColumnRef{Column: c} }
	proposed := func(c string) sqlgen.ColumnRef { return sqlgen.ColumnRef{Column: c, Proposed: true} }
	ins := func(update []string, set ...sqlgen.SetClause) sqlgen.Insert {
		return sqlgen.Insert{Table: "hits", Columns: []string{"k", "n", "a?"}, Rows: [][]any{{"x", 1, 2}, {"y", 3, 4}},
			OnConflict: &sqlgen.Conflict{Columns: []string{"k"}, Update: update, Set: set}}
	}
	rows := []any{"x", 1, 2, "y", 3, 4}
	for _, c := range []struct {
		name string
		ins  sqlgen.Insert
		want [4]string // the assignments on SQLite, Postgres, MySQL and SQL Server
		args []any     // behind rows
	}{
		{"sum", ins(nil, sqlgen.SetClause{Column: "n", SQL: "? + ?", Args: []any{existing("n"), proposed("n")}}), [4]string{
			`"n" = "hits"."n" + EXCLUDED."n"`,
			`"n" = "hits"."n" + EXCLUDED."n"`,
			"`n` = `hits`.`n` + VALUES(`n`)",
			`tgt.[n] = tgt.[n] + src.[n]`,
		}, nil},
		{"with columns, a value and a parameter", ins([]string{"a?"},
			sqlgen.SetClause{Column: "at", Arg: "now"},
			sqlgen.SetClause{Column: "n", SQL: "CASE WHEN 'a?' = ? THEN ? ELSE ? END", Args: []any{"b", proposed("a?"), 7}},
		), [4]string{
			`"a?" = EXCLUDED."a?", "at" = ?, "n" = CASE WHEN 'a?' = ? THEN EXCLUDED."a?" ELSE ? END`,
			`"a?" = EXCLUDED."a?", "at" = $7, "n" = CASE WHEN 'a?' = $8 THEN EXCLUDED."a?" ELSE $9 END`,
			"`a?` = VALUES(`a?`), `at` = ?, `n` = CASE WHEN 'a?' = ? THEN VALUES(`a?`) ELSE ? END",
			`tgt.[a?] = src.[a?], tgt.[at] = @p7, tgt.[n] = CASE WHEN 'a?' = @p8 THEN src.[a?] ELSE @p9 END`,
		}, []any{"now", "b", 7}},
		{"a list", ins(nil, sqlgen.SetClause{Column: "n", SQL: "CASE WHEN ? IN ? THEN 1 ELSE 0 END", Args: []any{existing("n"), []int{5, 6}}}), [4]string{
			`"n" = CASE WHEN "hits"."n" IN (?, ?) THEN 1 ELSE 0 END`,
			`"n" = CASE WHEN "hits"."n" IN ($7, $8) THEN 1 ELSE 0 END`,
			"`n` = CASE WHEN `hits`.`n` IN (?, ?) THEN 1 ELSE 0 END",
			`tgt.[n] = CASE WHEN tgt.[n] IN (@p7, @p8) THEN 1 ELSE 0 END`,
		}, []any{5, 6}},
		// n is set from the old "a?", so on MySQL it comes before the assignment of "a?".
		{"reads a column set before", ins([]string{"a?"}, sqlgen.SetClause{Column: "n", SQL: "?", Args: []any{existing("a?")}}), [4]string{
			`"a?" = EXCLUDED."a?", "n" = "hits"."a?"`,
			`"a?" = EXCLUDED."a?", "n" = "hits"."a?"`,
			"`n` = `hits`.`a?`, `a?` = VALUES(`a?`)",
			`tgt.[a?] = src.[a?], tgt.[n] = tgt.[a?]`,
		}, nil},
	} {
		for i, d := range allDialects {
			q, args, err := c.ins.Build(d)
			if err != nil {
				t.Errorf("%s on %s: %v", c.name, d.Name(), err)
				continue
			}
			if !strings.Contains(q, " "+c.want[i]) || !strings.HasSuffix(q, c.want[i]) && !d.Features().Has(dialect.FeatMerge) {
				t.Errorf("%s on %s:\n got %s\nwant %s", c.name, d.Name(), q, c.want[i])
			}
			if want := slices.Concat(rows, c.args); !reflect.DeepEqual(args, want) {
				t.Errorf("%s on %s: args %v, want %v", c.name, d.Name(), args, want)
			}
		}
	}
}

// TestConflictSetRefused: an upsert whose assignments can't mean one thing on every
// dialect is an error, and one that a single dialect can't run is an unsupported one
// there.
func TestConflictSetRefused(t *testing.T) {
	all := allDialects
	read := func(col string, refs ...any) sqlgen.SetClause {
		return sqlgen.SetClause{Column: col, SQL: strings.TrimSuffix(strings.Repeat("? + ", len(refs)), " + "), Args: refs}
	}
	existing := func(c string) sqlgen.ColumnRef { return sqlgen.ColumnRef{Column: c} }
	proposed := func(c string) sqlgen.ColumnRef { return sqlgen.ColumnRef{Column: c, Proposed: true} }
	for _, c := range []struct {
		name    string
		c       sqlgen.Conflict
		wantErr []dialect.Dialect
		want    string
	}{
		{"assigned twice", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", proposed("n")), read("N", existing("n"))}}, all, `"N" twice`},
		{"assigned and updated", sqlgen.Conflict{Update: []string{"n"}, Set: []sqlgen.SetClause{read("n", existing("n"))}}, all, `"n" twice`},
		{"do nothing", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", existing("n"))}, Action: sqlgen.ConflictDoNothing}, all, "takes no assignments"},
		{"proposed column not inserted", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", proposed("z"))}}, all, `no proposed value for column "z"`},
		{"column of another table", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", sqlgen.ColumnRef{Table: "o", Column: "n"})}}, all, `of "o"`},
		{"marker missing", sqlgen.Conflict{Set: []sqlgen.SetClause{{Column: "n", SQL: "? + 1", Args: []any{existing("n"), proposed("n")}}}}, all, "fewer ? markers"},
		{"proposed default", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", proposed("d"))}}, []dialect.Dialect{sqlgen.MSSQL}, "leaves it to the column's default"},
		{"swap", sqlgen.Conflict{Set: []sqlgen.SetClause{read("n", existing("m")), read("m", existing("n"))}}, []dialect.Dialect{sqlgen.MySQL}, `["n" "m"]`},
	} {
		c.c.Columns = []string{"k"}
		ins := sqlgen.Insert{Table: "hits", Columns: []string{"k", "n", "m"}, Rows: [][]any{{"x", 1, 2}}, Unset: []string{"d"}, OnConflict: &c.c}
		for _, d := range all {
			_, _, err := ins.Build(d)
			if want := slices.Contains(c.wantErr, d); want != (err != nil) || want && !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s on %s: err = %v, want error %v with %q", c.name, d.Name(), err, want, c.want)
			}
		}
	}
}

// TestUpdateSetColumns: a column argument of an UPDATE's expression is its name, read
// before the statement whatever the order of the assignments.
func TestUpdateSetColumns(t *testing.T) {
	up := sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{
		{Column: "a", SQL: "? + ?", Args: []any{sqlgen.ColumnRef{Column: "a"}, 1}},
		{Column: "b", SQL: "?", Args: []any{sqlgen.ColumnRef{Table: "t", Column: "a"}}},
		{Column: "c", SQL: "?", Args: []any{sqlgen.ColumnRef{Table: "s", Column: "a"}}},
	}, Where: []sqlgen.Expr{{SQL: "id = ?", Args: []any{9}}}}
	for d, want := range map[dialect.Dialect]string{
		sqlgen.SQLite:   `UPDATE "t" SET "a" = "a" + ?, "b" = "t"."a", "c" = "s"."a" WHERE id = ?`,
		sqlgen.Postgres: `UPDATE "t" SET "a" = "a" + $1, "b" = "t"."a", "c" = "s"."a" WHERE id = $2`,
		sqlgen.MySQL:    "UPDATE `t` SET `b` = `t`.`a`, `a` = `a` + ?, `c` = `s`.`a` WHERE id = ?",
		sqlgen.MSSQL:    `UPDATE [t] SET [a] = [a] + @p1, [b] = [t].[a], [c] = [s].[a] WHERE id = @p2`,
	} {
		q, args, err := up.Build(d)
		if err != nil || q != want || !reflect.DeepEqual(args, []any{1, 9}) {
			t.Errorf("%s:\n got %s %v, %v\nwant %s", d.Name(), q, args, err, want)
		}
	}
	up.Set = []sqlgen.SetClause{{Column: "a", SQL: "?", Args: []any{sqlgen.ColumnRef{Column: "a", Proposed: true}}}}
	if _, _, err := up.Build(sqlgen.SQLite); err == nil || !strings.Contains(err.Error(), "only an upsert has") {
		t.Errorf("a proposed column in an UPDATE: %v", err)
	}
}

// TestInsertLiveIndexed: a column of a soft-delete model's unique index that is left to its
// default is written as DEFAULT where that index is a functional one, and left out elsewhere.
func TestInsertLiveIndexed(t *testing.T) {
	nothing := &sqlgen.Conflict{Columns: []string{"a"}, Action: sqlgen.ConflictDoNothing}
	rows, unset, live := [][]any{{1}, {2}}, []string{"id", "at"}, []string{"at"}
	for name, c := range map[string]struct {
		ins                      sqlgen.Insert
		mysql, mariadb, postgres string
	}{
		"rows": {
			sqlgen.Insert{Table: "t", Columns: []string{"a"}, Rows: rows, Unset: unset, LiveIndexed: live},
			"INSERT INTO `t` (`a`, `at`) VALUES (?, DEFAULT), (?, DEFAULT)", "INSERT INTO `t` (`a`) VALUES (?), (?)", `INSERT INTO "t" ("a") VALUES ($1), ($2)`,
		},
		"defaults alone": {
			sqlgen.Insert{Table: "t", Rows: [][]any{{}}, Unset: unset, LiveIndexed: live},
			"INSERT INTO `t` (`at`) VALUES (DEFAULT)", "INSERT INTO `t` () VALUES ()", `INSERT INTO "t" DEFAULT VALUES`,
		},
		"upsert": {
			sqlgen.Insert{Table: "t", Columns: []string{"a"}, Rows: rows[:1], Unset: unset, LiveIndexed: live, OnConflict: nothing},
			"INSERT INTO `t` (`a`, `at`) VALUES (?, DEFAULT) ON DUPLICATE KEY UPDATE `a` = `a`",
			"INSERT INTO `t` (`a`) VALUES (?) ON DUPLICATE KEY UPDATE `a` = `a`",
			`INSERT INTO "t" ("a") VALUES ($1) ON CONFLICT ("a") DO NOTHING`,
		},
	} {
		for d, want := range map[dialect.Dialect]string{sqlgen.MySQL: c.mysql, sqlgen.MySQLWithoutFunctionalIndexes: c.mariadb, sqlgen.Postgres: c.postgres} {
			if got, args, err := c.ins.Build(d); err != nil || got != want || len(args) != len(c.ins.Rows)*len(c.ins.Columns) {
				t.Errorf("%s on %s:\n got %s, %v, %v\nwant %s", name, d.Name(), got, args, err, want)
			}
		}
	}
}
