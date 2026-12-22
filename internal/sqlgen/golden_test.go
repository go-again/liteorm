package sqlgen_test

import (
	"slices"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

var allDialects = []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL}

type insertCase struct {
	name string
	ins  sqlgen.Insert
}

// insertMatrix covers every INSERT shape: single and multi-row VALUES, every
// upsert form with one and several conflict and update columns, with and
// without returned columns, and identifiers that need quoting.
func insertMatrix() []insertCase {
	cols3 := []string{"a", "b", "c"}
	rows := [][]any{{1, 2, 3}, {4, 5, 6}, {7, 8, 9}}
	ret := []string{"id", "a"}
	retTypes := []string{"BIGINT", "NVARCHAR(MAX)"}
	return []insertCase{
		{"single row", sqlgen.Insert{Table: "t", Columns: []string{"a"}, Rows: [][]any{{1}}}},
		{"multi row", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows}},
		{"multi row returning", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows, Returning: ret, ReturningTypes: retTypes}},
		{"upsert multi", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows,
			OnConflict: &sqlgen.Conflict{Columns: []string{"a", "b"}, Update: []string{"b", "c"}}}},
		{"upsert multi returning", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows,
			OnConflict: &sqlgen.Conflict{Columns: []string{"a", "b"}, Update: []string{"c"}}, Returning: ret, ReturningTypes: retTypes}},
		{"nothing multi", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows,
			OnConflict: &sqlgen.Conflict{Columns: []string{"b", "a"}, Action: sqlgen.ConflictDoNothing}}},
		{"nothing returning", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows[:1],
			OnConflict: &sqlgen.Conflict{Columns: []string{"a"}, Action: sqlgen.ConflictDoNothing}, Returning: ret, ReturningTypes: retTypes}},
		{"update no target", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows[:1],
			OnConflict: &sqlgen.Conflict{Update: []string{"b"}}}},
		{"nothing no target", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows[:1],
			OnConflict: &sqlgen.Conflict{Action: sqlgen.ConflictDoNothing}, Returning: ret, ReturningTypes: retTypes}},
		{"quoted identifiers", sqlgen.Insert{Table: "t\"]`x", Columns: []string{"a\"q", "b]q", "c`q"}, Rows: rows[:2],
			OnConflict: &sqlgen.Conflict{Columns: []string{"a\"q"}, Update: []string{"b]q", "c`q"}}, Returning: []string{"c`q"}, ReturningTypes: []string{"INT"}}},
		{"returning types missing", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows[:1], Returning: ret}},
		{"upsert returning types missing", sqlgen.Insert{Table: "t", Columns: cols3, Rows: rows[:1],
			OnConflict: &sqlgen.Conflict{Columns: []string{"a"}, Update: []string{"b"}}, Returning: ret}},
	}
}

// goTypes is every Go type the column-type mappers distinguish, plus types
// that fall through to text.
var goTypes = []string{
	"bool", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64",
	"float32", "float64", "[]byte", "time.Time", "string", "", "json.RawMessage", "[]string", "uuid.UUID", "*int64", "Int64",
}

func fieldVariants(goType string) []dialect.Field {
	return []dialect.Field{
		{GoType: goType},
		{GoType: goType, AutoIncrement: true, PrimaryKey: true},
		{GoType: goType, Size: 64},
	}
}

// TestInsertGolden pins the rendered SQL of every INSERT shape on every dialect,
// and that the args bind row by row in column order.
func TestInsertGolden(t *testing.T) {
	for _, c := range insertMatrix() {
		want, ok := insertGolden[c.name]
		if !ok {
			t.Fatalf("%s: no golden output", c.name)
		}
		var wantArgs []any
		for _, row := range c.ins.Rows {
			wantArgs = append(wantArgs, row...)
		}
		for _, d := range allDialects {
			q, args, err := c.ins.Build(d)
			if err != nil {
				q = "error: " + err.Error()
			} else if !slices.Equal(args, wantArgs) {
				t.Errorf("%s on %s: args = %v, want %v", c.name, d.Name(), args, wantArgs)
			}
			if q != want[d.Name()] {
				t.Errorf("%s on %s:\n got %s\nwant %s", c.name, d.Name(), q, want[d.Name()])
			}
		}
	}
}

// TestColumnTypeGolden pins the DDL column type of every Go type on every
// dialect, plain, auto-increment and sized.
func TestColumnTypeGolden(t *testing.T) {
	for _, gt := range goTypes {
		want, ok := columnTypeGolden[gt]
		if !ok {
			t.Fatalf("%q: no golden output", gt)
		}
		for vi, f := range fieldVariants(gt) {
			for di, d := range allDialects {
				if got := d.ColumnType(&f); got != want[vi][di] {
					t.Errorf("%s ColumnType(%+v) = %q, want %q", d.Name(), f, got, want[vi][di])
				}
			}
		}
		if got := sqlgen.OutputColumnType(sqlgen.MSSQL, gt); got != outputTypeGolden[gt] {
			t.Errorf("OutputColumnType(%q) = %q, want %q", gt, got, outputTypeGolden[gt])
		}
	}
}
