package sqlgen

import (
	"maps"
	"slices"
	"testing"

	"liteorm.org/dialect"
)

// TestAliasShadowingOrder: a term that is the name of the item goes by its alias.
func TestAliasShadowingOrder(t *testing.T) {
	s := Select{
		Table: "t", ProjectionExprs: []Expr{{SQL: "`other`.`next` AS `rank`"}}, Joins: []Expr{{SQL: "INNER JOIN `t` AS `other` ON other.id = t.next"}},
		OrderBy: []string{"`t`.`rank` DESC", "rank", "`rank` DESC", "CASE WHEN (other.next) IS NULL THEN 1 ELSE 0 END, `rank` ASC"},
	}
	before := slices.Clone(s.OrderBy)
	got, names := s.AliasShadowing(MySQL)
	want := []string{"`t`.`rank` DESC", "`_c1`", "`_c1` DESC", "CASE WHEN (other.next) IS NULL THEN 1 ELSE 0 END, `_c1` ASC"}
	if !slices.Equal(got.OrderBy, want) || !maps.Equal(names, map[string]string{"_c1": "rank"}) || !slices.Equal(s.OrderBy, before) {
		t.Errorf("ORDER BY %q, names %v; want %q", got.OrderBy, names, want)
	}
}

// TestAliasShadowing: only an item that MySQL takes for a column of the ORDER BY, GROUP BY or
// OVER gets an alias, and only on MySQL.
func TestAliasShadowing(t *testing.T) {
	derived := []Expr{{SQL: "INNER JOIN (SELECT * FROM `t`) AS `other` ON other.id = t.next"}}
	base := func(change func(*Select)) Select {
		s := Select{Table: "t", ProjectionExprs: []Expr{{SQL: "`other`.`rank`"}}, Joins: derived, OrderBy: []string{"`t`.`rank` ASC"}}
		if change != nil {
			change(&s)
		}
		return s
	}
	items := func(texts ...string) (out []Expr) {
		for _, x := range texts {
			out = append(out, Expr{SQL: x})
		}
		return out
	}
	const aliased = "`other`.`rank` AS `_c1`"
	cases := []struct {
		name  string
		sel   Select
		want  []string          // nil for an unchanged query
		names map[string]string // by alias
	}{
		{"order", base(nil), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"order in a longer term", base(func(s *Select) { s.OrderBy = []string{"CASE WHEN `t`.`rank` IS NULL THEN 1 ELSE 0 END, t.rank DESC"} }), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"group", base(func(s *Select) { s.OrderBy, s.GroupBy = nil, []string{"`t`.`rank`", "`other`.`rank`"} }), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"over", base(func(s *Select) {
			s.OrderBy, s.ProjectionExprs = nil, items("other.rank", "ROW_NUMBER() OVER (ORDER BY `t`.`rank`) AS `n`")
		}), []string{"other.rank AS `_c1`", "ROW_NUMBER() OVER (ORDER BY `t`.`rank`) AS `n`"}, map[string]string{"_c1": "rank"}},
		{"another column with the name", base(func(s *Select) { s.ProjectionExprs = items("`t`.`id`", "`other`.`next` AS `Rank`") }), []string{"`t`.`id`", "`other`.`next` AS `_c2`"}, map[string]string{"_c2": "Rank"}},
		{"a raw list", base(func(s *Select) { s.ProjectionExprs, s.Projection = nil, []string{"t.id", "other.rank"} }), []string{"t.id", "other.rank AS `_c2`"}, map[string]string{"_c2": "rank"}},
		{"columns", base(func(s *Select) {
			s.ProjectionExprs, s.Columns = nil, []Column{{Table: "sub", Name: "id"}, {Table: "sub", Name: "rank"}}
		}), []string{"`sub`.`id`", "`sub`.`rank` AS `_c2`"}, map[string]string{"_c2": "rank"}},
		{"a common table expression", base(func(s *Select) {
			s.With, s.Joins = []CTE{{Name: "other", Select: Select{Table: "t"}}}, items("INNER JOIN `other` ON other.id = t.next")
		}), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"a derived table first", base(func(s *Select) {
			s.FromSubquery, s.FromAlias, s.Joins = &Select{Table: "t"}, "other", items("INNER JOIN `t` ON other.id = t.next")
		}), []string{aliased}, map[string]string{"_c1": "rank"}},

		{"a table, which may be a view", base(func(s *Select) { s.Joins = items("INNER JOIN `t2` AS `other` ON other.id = t.next") }), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"parentheses and comments", base(func(s *Select) {
			s.ProjectionExprs = items("/* why? */ (other . rank) -- theirs\n", "/**/`other`.`rank` /* a */ AS /* b */ rank")
		}), []string{"/* why? */ (other . rank) -- theirs\n AS `_c1`", "`other`.`rank` AS `_c2`"}, map[string]string{"_c1": "rank", "_c2": "rank"}},
		{"an alias without AS", base(func(s *Select) { s.ProjectionExprs = items("(other.next) rank") }), []string{"other.next AS `_c1`"}, map[string]string{"_c1": "rank"}},
		{"order with the database", base(func(s *Select) { s.OrderBy = []string{"db.t.rank /* by rank */ DESC"} }), []string{aliased}, map[string]string{"_c1": "rank"}},
		{"order with the name in a string", base(func(s *Select) { s.OrderBy = []string{"t.rank = 'rank'"} }), []string{aliased}, map[string]string{"_c1": "rank"}},

		{"a comment that is SQL", base(func(s *Select) { s.ProjectionExprs = items("other.rank /*! + 1 */") }), nil, nil},
		{"two words after the column", base(func(s *Select) { s.ProjectionExprs = items("other.rank IS NULL") }), nil, nil},
		{"no join", base(func(s *Select) { s.FromSubquery, s.FromAlias, s.Joins = &Select{Table: "t"}, "other", nil }), nil, nil},
		{"no order", base(func(s *Select) { s.OrderBy = nil }), nil, nil},
		{"order by the item", base(func(s *Select) { s.OrderBy = []string{"`other`.`rank`"} }), nil, nil},
		{"order by another column", base(func(s *Select) { s.OrderBy = []string{"`t`.`next`"} }), nil, nil},
		{"order by the name alone in a longer term", base(func(s *Select) { s.OrderBy = []string{"`t`.`rank`", "`rank` + 1"} }), nil, nil},
		{"order by the name alone twice in a term", base(func(s *Select) { s.OrderBy = []string{"`t`.`rank`", "rank IS NULL, `rank`"} }), nil, nil},
		{"group by the name alone", base(func(s *Select) { s.GroupBy = []string{"`rank`"} }), nil, nil},
		{"an expression", base(func(s *Select) { s.ProjectionExprs = items("MAX(`other`.`rank`) AS `rank`") }), nil, nil},
		{"another name", base(func(s *Select) { s.ProjectionExprs = items("`other`.`rank` AS `theirs`") }), nil, nil},
		{"a compound", base(func(s *Select) { s.Union = []CompoundTerm{{Select: Select{Table: "t"}}} }), nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before := c.sel.itemTexts(MySQL)
			got, names := c.sel.AliasShadowing(MySQL)
			want := c.want
			if want == nil {
				want = before
			}
			if texts := got.itemTexts(MySQL); !slices.Equal(texts, want) || !maps.Equal(names, c.names) {
				t.Errorf("items %q, names %v; want %q, %v", texts, names, want, c.names)
			}
			if after := c.sel.itemTexts(MySQL); !slices.Equal(after, before) {
				t.Errorf("the select it was called on changed: %q", after)
			}
			for _, d := range []dialect.Dialect{SQLite, Postgres, MSSQL, MySQLFor(MySQLServer{MariaDBComments: true})} {
				if _, names := c.sel.AliasShadowing(d); names != nil {
					t.Errorf("%s: an alias", d.Name())
				}
			}
		})
	}
}
