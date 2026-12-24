package gen

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"reflect"
	"strconv"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// catalogSession is a SQLite-dialect Session without a database: a column query
// for a table in tables answers with that table's (name, type) pairs, any other
// query answers with no rows, and every executed statement is recorded.
type catalogSession struct {
	tables map[string][][2]string
	execs  []string
}

func (s *catalogSession) Dialect() dialect.Dialect { return sqlgen.SQLite }
func (s *catalogSession) Logger() *slog.Logger     { return slog.New(slog.DiscardHandler) }

func (s *catalogSession) QueryContext(_ context.Context, query string, _ ...any) (liteorm.Rows, error) {
	intro := sqlgen.SQLite.(dialect.Introspector)
	for table, cols := range s.tables {
		if query == intro.ColumnsQuery(table) {
			return &pairRows{rows: cols}, nil
		}
	}
	return &pairRows{}, nil
}

func (s *catalogSession) ExecContext(_ context.Context, query string, _ ...any) (liteorm.Result, error) {
	s.execs = append(s.execs, query)
	return nil, nil
}

// pairRows yields (name, type) string pairs.
type pairRows struct {
	rows [][2]string
	i    int
}

func (r *pairRows) Next() bool { r.i++; return r.i <= len(r.rows) }
func (r *pairRows) Scan(dest ...any) error {
	for k, d := range dest {
		*d.(*string) = r.rows[r.i-1][k]
	}
	return nil
}
func (r *pairRows) Columns() ([]string, error) { return []string{"name", "type"}, nil }
func (r *pairRows) Close() error               { return nil }
func (r *pairRows) Err() error                 { return nil }
func (r *pairRows) Values() ([]any, error) {
	return []any{r.rows[r.i-1][0], r.rows[r.i-1][1]}, nil
}

// testFieldTypes are the field types the struct-building helper understands.
var testFieldTypes = map[string]reflect.Type{
	"int64":      reflect.TypeFor[int64](),
	"uint":       reflect.TypeFor[uint](),
	"string":     reflect.TypeFor[string](),
	"float64":    reflect.TypeFor[float64](),
	"time.Time":  reflect.TypeFor[time.Time](),
	"*time.Time": reflect.TypeFor[*time.Time](),
}

// structsOf parses Go source and returns, for each top-level struct, its fields
// as reflect.StructFields carrying the source's tags, so a ported model can be
// handed to orm.SchemaOfType. Field types must be in testFieldTypes.
func structsOf(t *testing.T, src []byte) map[string][]reflect.StructField {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "m.go", src, 0)
	if err != nil {
		t.Fatalf("%v\n%s", err, src)
	}
	out := map[string][]reflect.StructField{}
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				continue
			}
			for _, fl := range st.Fields.List {
				typ, ok := testFieldTypes[types.ExprString(fl.Type)]
				if !ok {
					t.Fatalf("field %s: unsupported test field type", fl.Names[0].Name)
				}
				sf := reflect.StructField{Name: fl.Names[0].Name, Type: typ}
				if fl.Tag != nil {
					raw, _ := strconv.Unquote(fl.Tag.Value)
					sf.Tag = reflect.StructTag(raw)
				}
				out[ts.Name.Name] = append(out[ts.Name.Name], sf)
			}
		}
	}
	return out
}
