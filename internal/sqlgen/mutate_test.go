package sqlgen_test

import (
	"slices"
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
		{"nothing with no target", ins(sqlgen.Conflict{Action: sqlgen.ConflictDoNothing}), []dialect.Dialect{sqlgen.MySQL, sqlgen.MSSQL}},
		{"update with no target", ins(sqlgen.Conflict{Update: []string{"name"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Update: []string{"name"}}), all},
		{"nothing, target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Action: sqlgen.ConflictDoNothing}), all},
		{"one of two targets not inserted", ins(sqlgen.Conflict{Columns: []string{"email", "id"}, Update: []string{"name"}}), all},
		{"target in another letter case", ins(sqlgen.Conflict{Columns: []string{"Email"}, Update: []string{"name"}}), nil},
		{"update column not inserted", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"age"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"nothing with update columns", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"name"}, Action: sqlgen.ConflictDoNothing}), all},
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
