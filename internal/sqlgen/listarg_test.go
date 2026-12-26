package sqlgen_test

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// csv is a list that is stored as one value.
type csv []string

func (c csv) Value() (driver.Value, error) { return "csv", nil }

type status string

// TestExpandLists: a list bound to all there is to the right of an IN becomes one
// marker per element. One in any other place, and one that is a value, is left as
// it is.
func TestExpandLists(t *testing.T) {
	ids := []int64{4, 5, 6}
	for _, c := range []struct {
		frag string
		args []any
		want string
		out  []any
	}{
		{"id IN ?", []any{ids}, "id IN (?, ?, ?)", []any{int64(4), int64(5), int64(6)}},
		{"id IN (?)", []any{ids}, "id IN (?, ?, ?)", []any{int64(4), int64(5), int64(6)}},
		{"id NOT IN ?", []any{ids}, "id NOT IN (?, ?, ?)", []any{int64(4), int64(5), int64(6)}},
		{"id not\n\tin\n( ? )", []any{ids}, "id not\n\tin\n(?, ?, ?)", []any{int64(4), int64(5), int64(6)}},
		{"NOT id IN(?)", []any{ids}, "NOT id IN(?, ?, ?)", []any{int64(4), int64(5), int64(6)}},
		{"a = ? AND id In ? AND b = ?", []any{1, []string{"x"}, 2}, "a = ? AND id In (?) AND b = ?", []any{1, "x", 2}},
		{"a IN ? OR b IN ?", []any{[2]int{1, 2}, []status{"x", "y"}}, "a IN (?, ?) OR b IN (?, ?)", []any{1, 2, status("x"), status("y")}},
		{"id IN ?", []any{[]any{1, nil, "x"}}, "id IN (?, ?, ?)", []any{1, nil, "x"}},
		{"id IN /* the ? list */ ?", []any{ids[:1]}, "id IN /* the ? list */ (?)", []any{int64(4)}},
		{"id IN -- which?\n ?", []any{ids[:1]}, "id IN -- which?\n (?)", []any{int64(4)}},
		{`note = 'x IN ?' AND "in ?" IN ?`, []any{ids[:2]}, `note = 'x IN ?' AND "in ?" IN (?, ?)`, []any{int64(4), int64(5)}},
		{"data ?? 'k' AND id IN ?", []any{ids[:2]}, "data ?? 'k' AND id IN (?, ?)", []any{int64(4), int64(5)}},
		{"(a, b) IN ?", []any{[][]any{{1, "x"}, {2, "y"}}}, "(a, b) IN ((?, ?), (?, ?))", []any{1, "x", 2, "y"}},
		{"(a, b) IN ?", []any{[][2]int{{1, 2}}}, "(a, b) IN ((?, ?))", []any{1, 2}},
		{"b IN ?", []any{[][]byte{[]byte("a"), []byte("b")}}, "b IN (?, ?)", []any{[]byte("a"), []byte("b")}},
		{"b IN ?", []any{[]csv{{"a"}}}, "b IN (?)", []any{csv{"a"}}},
		{"id IN ? AND a = @a", []any{sql.Named("a", 1), ids[:2]}, "id IN (?, ?) AND a = @a", []any{sql.Named("a", 1), int64(4), int64(5)}},

		// Left as they are.
		{"id = ANY(?)", []any{ids}, "id = ANY(?)", []any{ids}},
		{"id = ANY(?) AND id IN ?", []any{ids, ids[:1]}, "id = ANY(?) AND id IN (?)", []any{ids, int64(4)}},
		{"tags = ?", []any{ids}, "tags = ?", []any{ids}},
		{"tags IN (?, ?)", []any{ids, ids}, "tags IN (?, ?)", []any{ids, ids}},
		{"id IN (? + 1)", []any{ids}, "id IN (? + 1)", []any{ids}},
		{"id IN (SELECT ?)", []any{ids}, "id IN (SELECT ?)", []any{ids}},
		{"min ?", []any{ids}, "min ?", []any{ids}},
		{"t.in ?", []any{ids}, "t.in ?", []any{ids}},
		{`"in" ?`, []any{ids}, `"in" ?`, []any{ids}},
		{"'IN' ?", []any{ids}, "'IN' ?", []any{ids}},
		{"a /* IN */ ?", []any{ids}, "a /* IN */ ?", []any{ids}},
		{"id IN ?", []any{7}, "id IN ?", []any{7}},
		{"b IN (?)", []any{[]byte("ab")}, "b IN (?)", []any{[]byte("ab")}},
		{"b IN (?)", []any{[2]byte{1, 2}}, "b IN (?)", []any{[2]byte{1, 2}}},
		{"b IN (?)", []any{json.RawMessage("1")}, "b IN (?)", []any{json.RawMessage("1")}},
		{"b IN (?)", []any{csv{"a", "b"}}, "b IN (?)", []any{csv{"a", "b"}}},
		{"b IN (?)", []any{nil}, "b IN (?)", []any{nil}},
		{"a = 1", []any{ids}, "a = 1", []any{ids}},
	} {
		got, out := sqlgen.ExpandLists(sqlgen.SQLite, c.frag, c.args)
		if got != c.want || !reflect.DeepEqual(out, c.out) {
			t.Errorf("%s %v\n got %s %v\nwant %s %v", c.frag, c.args, got, out, c.want, c.out)
		}
	}
}

// TestExpandEmptyList: IN of an empty list is false and NOT IN true whatever is
// to the left, and the rest of the fragment keeps its arguments.
func TestExpandEmptyList(t *testing.T) {
	for _, c := range []struct {
		d    dialect.Dialect
		frag string
		want string
	}{
		{sqlgen.SQLite, "a = ? AND id IN ? AND b = ?", "a = ? AND id IN (SELECT NULL WHERE 1=0) AND b = ?"},
		{sqlgen.MySQL, "a = ? AND id NOT IN (?) AND b = ?", "a = ? AND id NOT IN (SELECT NULL WHERE 1=0) AND b = ?"},
		{sqlgen.MSSQL, "a = ? AND NOT id IN ? AND b = ?", "a = ? AND NOT id IN (SELECT NULL WHERE 1=0) AND b = ?"},
		{sqlgen.Postgres, "a = ? AND id IN ? AND b = ?", "a = ? AND id = ANY ('{}') AND b = ?"},
		{sqlgen.Postgres, "a = ? AND id not in ( ? ) AND b = ?", "a = ? AND id <> ALL ('{}') AND b = ?"},
	} {
		for _, empty := range []any{[]int64{}, []string(nil), [0]int{}} {
			got, out := sqlgen.ExpandLists(c.d, c.frag, []any{1, empty, 2})
			if got != c.want || !reflect.DeepEqual(out, []any{1, 2}) {
				t.Errorf("%s: %s\n got %s %v\nwant %s", c.d.Name(), c.frag, got, out, c.want)
			}
		}
	}
}

// TestExpandEmptyListRow: the empty set has as many columns as the row to the left
// of the IN has values. The arguments of a function are no row.
func TestExpandEmptyListRow(t *testing.T) {
	const one, two, three = "IN (SELECT NULL WHERE 1=0)", "IN (SELECT NULL, NULL WHERE 1=0)", "IN (SELECT NULL, NULL, NULL WHERE 1=0)"
	for left, want := range map[string]string{
		"(a, b)":                          two,
		"a = 1 AND (a, b) NOT":            two,
		"NOT (a, b)":                      two,
		"CASE WHEN (a, b)":                two,
		"ROW(a, b)":                       two,
		"((a, b))":                        two,
		"((a), b /* , c */)":              two,
		"(f(a, 1), 'x, y', \"c, )\")":     three,
		"(a)":                             one,
		"((a + b))":                       one,
		"coalesce(a, b)":                  one,
		"s.f(a, b)":                       one,
		"`f`(a, b)":                       one,
		"a = 1 OR (coalesce(a, b))":       one,
		"(SELECT max(x), 1 FROM t)":       one,
		"(a = 1 AND (coalesce(a, b)) + b": one,
		"":                                one,
		"a, b)":                           one,
	} {
		if got, _ := sqlgen.ExpandLists(sqlgen.MySQL, left+" IN ?", []any{[]int{}}); got != left+" "+want {
			t.Errorf("%s: %s, want %s", left, got[len(left):], want)
		}
	}
	const frag = "(a, b) NOT IN ?"
	if got, _ := sqlgen.ExpandLists(sqlgen.Postgres, frag, []any{[][]any{}}); got != "(a, b) <> ALL ('{}')" {
		t.Errorf("Postgres: %s", got)
	}
}

// TestExpandListsNumbering: the parameters after a list are numbered past it,
// across the clauses of a statement and out of a subquery.
func TestExpandListsNumbering(t *testing.T) {
	raw := func(frag string, args ...any) sqlgen.Expr {
		return sqlgen.Expr{SQL: frag, Args: args, Raw: true}
	}
	s := sqlgen.Select{Table: "t", Projection: []string{"1"},
		Joins:  []sqlgen.Expr{raw("JOIN u ON u.k IN ?", []int{1, 2})},
		Where:  []sqlgen.Expr{raw("a IN (?)", []int{3, 4}), {SQL: "b = ?", Args: []any{5}}},
		Having: []sqlgen.Expr{raw("max(c) NOT IN ?", []int{6})}}
	const want = `SELECT 1 FROM "t" JOIN u ON u.k IN ($1, $2) WHERE (a IN ($3, $4)) AND b = $5 HAVING max(c) NOT IN ($6)`
	if q, args, err := s.Build(sqlgen.Postgres); err != nil || q != want || !reflect.DeepEqual(args, []any{1, 2, 3, 4, 5, 6}) {
		t.Errorf("got %s %v, %v\nwant %s", q, args, err, want)
	}
	up := sqlgen.Update{Table: "t", Set: []sqlgen.SetClause{{Column: "a", SQL: "CASE WHEN a IN ? THEN ? ELSE a END", Args: []any{[]int{1, 2}, 3}}},
		Where: []sqlgen.Expr{raw("id IN ?", []int{4, 5})}}
	const wantUp = `UPDATE "t" SET "a" = CASE WHEN a IN ($1, $2) THEN $3 ELSE a END WHERE id IN ($4, $5)`
	if q, args, err := up.Build(sqlgen.Postgres); err != nil || q != wantUp || !reflect.DeepEqual(args, []any{1, 2, 3, 4, 5}) {
		t.Errorf("got %s %v, %v\nwant %s", q, args, err, wantUp)
	}
	// Text a builder wrote binds an array as the value it is.
	built := sqlgen.Select{Table: "t", Projection: []string{"1"}, Where: []sqlgen.Expr{{SQL: "tags IN (?)", Args: []any{[]string{"a", "b"}}}}}
	if q, args, err := built.Build(sqlgen.Postgres); err != nil || len(args) != 1 {
		t.Errorf("a typed predicate: %s %v, %v", q, args, err)
	}

	q, args, err := sqlgen.RenderMarkers(sqlgen.Postgres, "SELECT 1 WHERE 1 IN ? AND 2 = ?", []any{[]int{1, 2}, 3})
	if err != nil || q != "SELECT 1 WHERE 1 IN ($1, $2) AND 2 = $3" || !reflect.DeepEqual(args, []any{1, 2, 3}) {
		t.Errorf("RenderMarkers: %s %v, %v", q, args, err)
	}
	const wantErr = "liteorm: the SQL has 2 ? markers for 1 arguments (a ? that is an operator is written ??)"
	for _, list := range [][]int{{}, {1}, {1, 2, 3}} {
		if _, _, err := sqlgen.RenderMarkers(sqlgen.Postgres, "SELECT 1 WHERE 1 IN ? AND 2 = ?", []any{list}); err == nil || err.Error() != wantErr {
			t.Errorf("a list of %d and a missing argument: %v", len(list), err)
		}
	}
}

// TestMatchesAll: a fragment matches every row when it is made of nothing but columns that
// are IN or NOT IN an empty list, and true, whatever its comments and parentheses.
func TestMatchesAll(t *testing.T) {
	for frag, want := range map[string]bool{
		"id NOT IN ?":                               true,
		" t.id not in ( ? ) ":                       true,
		`("t"."id" NOT IN ?)`:                       true,
		"(a, b) NOT IN ?":                           true,
		`((t.a, "b,c") NOT IN ?)`:                   true,
		"((a, b)) NOT IN (?)":                       true,
		"/* why? */ id NOT IN ?":                    true,
		"id NOT IN ? -- why?":                       true,
		"(id NOT IN ? /* c */) --":                  true,
		"-- a\n(a, /* ) */ b) NOT IN ?":             true,
		`"--" NOT IN ?`:                             true,
		"/* c */ a = 1 AND id NOT IN ?":             false,
		"id NOT IN ? /* c */ AND a = 1":             false,
		"(a, 1 + b) NOT IN ?":                       false,
		"f(a, b) NOT IN ?":                          false,
		"id IN ?":                                   false,
		"NOT id NOT IN ?":                           false,
		"a = 1 AND id NOT IN ?":                     false,
		"NOT (id NOT IN ?)":                         false,
		"id NOT IN ? AND a = 1":                     false,
		"(id NOT IN ?) = (a <> 1)":                  false,
		"1 = 1":                                     false,
		"id NOT IN ?;":                              true,
		"NOT id IN ?":                               true,
		"not (id in (?))":                           true,
		"NOT NOT id NOT IN ?":                       true,
		"a NOT IN ? AND b NOT IN ?":                 true,
		"(a NOT IN ?) AND -- b\n ((b, c) NOT IN ?)": true,
		"a NOT IN ? AND b IN ?":                     false,
		"a NOT IN ? OR b IN ?":                      true,
		"a IN ? AND b IN ? OR c NOT IN ?":           true,
		"a NOT IN ? OR b NOT IN ? AND c IN ?":       true,
		"(a NOT IN ? OR b NOT IN ?) AND c IN ?":     false,
		"a NOT IN ? AND b = 1":                      false,
		"a NOT IN ? AND":                            false,
		"(a NOT IN ?":                               false,
		"a NOT IN ?)":                               false,
		"a NOT IN ? b NOT IN ?":                     false,
		"CASE WHEN a NOT IN ? THEN 1 ELSE 0 END":    false,
		"'a' NOT IN ?":                              false,
	} {
		if got := (sqlgen.Expr{SQL: frag, Args: slices.Repeat([]any{[]int{}}, max(strings.Count(frag, "?"), 1)), Raw: true}).MatchesAll(sqlgen.SQLite); got != want {
			t.Errorf("%s: %v, want %v", frag, got, want)
		}
	}
	if (sqlgen.Expr{SQL: "id NOT IN ?", Args: []any{[]int{1}}, Raw: true}).MatchesAll(sqlgen.SQLite) {
		t.Error("a list that is not empty matches every row")
	}
}
