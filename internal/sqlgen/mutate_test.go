package sqlgen_test

import (
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestUpdateDeleteOutputMSSQL(t *testing.T) {
	up := sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "n", Arg: 1}},
		Where: []sqlgen.Expr{{SQL: "id = ?", Args: []any{1}}}, Returning: []string{"id"}}
	q, _, err := up.Build(sqlgen.MSSQL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "OUTPUT INSERTED.[id]") || strings.Index(q, "OUTPUT") > strings.Index(q, "WHERE") {
		t.Errorf("UPDATE OUTPUT (must precede WHERE): %s", q)
	}
	del := sqlgen.Delete{Table: "t", Where: []sqlgen.Expr{{SQL: "id = ?", Args: []any{1}}}, Returning: []string{"id"}}
	q, _, _ = del.Build(sqlgen.MSSQL)
	if !strings.Contains(q, "OUTPUT DELETED.[id]") || strings.Index(q, "OUTPUT") > strings.Index(q, "WHERE") {
		t.Errorf("DELETE OUTPUT (must precede WHERE): %s", q)
	}
	// pg uses RETURNING at the end.
	q, _, _ = up.Build(sqlgen.Postgres)
	if !strings.HasSuffix(q, `RETURNING "id"`) {
		t.Errorf("UPDATE RETURNING on pg: %s", q)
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
		{"nothing", ins(sqlgen.Conflict{Columns: []string{"email"}, Nothing: true}), nil},
		{"update with no update columns", ins(sqlgen.Conflict{Columns: []string{"email"}}), all},
		{"no target, no update columns", ins(sqlgen.Conflict{}), all},
		{"nothing with no target", ins(sqlgen.Conflict{Nothing: true}), []dialect.Dialect{sqlgen.MySQL, sqlgen.MSSQL}},
		{"update with no target", ins(sqlgen.Conflict{Update: []string{"name"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Update: []string{"name"}}), []dialect.Dialect{sqlgen.MSSQL}},
		{"nothing, target not inserted", ins(sqlgen.Conflict{Columns: []string{"id"}, Nothing: true}), []dialect.Dialect{sqlgen.MSSQL}},
		{"update column not inserted", ins(sqlgen.Conflict{Columns: []string{"email"}, Update: []string{"age"}}), []dialect.Dialect{sqlgen.MSSQL}},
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
