package sqlgen

import (
	"testing"

	"liteorm.org/dialect"
)

// TestUpdateFromItself: on SQL Server an UPDATE can't read other rows of its table under an
// alias, which would be the rows to write there.
func TestUpdateFromItself(t *testing.T) {
	for from, refused := range map[string]bool{
		"people AS other":     true,
		"people other":        true,
		"[people] AS [other]": true,
		"dbo.People AS other": true,
		"adjustments a JOIN people AS o ON o.id = a.id": true,
		"adjustments a, people o":                       true,
		"adjustments CROSS APPLY people o":              true,
		"adjustments AS people":                         true, // the name of the table to write

		"people":                                false,
		"people JOIN adjustments a ON a.id = 1": false,
		"people INNER JOIN people o ON o.id = people.boss_id": false,
		"dbo.people WITH (NOLOCK)":                            false,
		"adjustments AS adj":                                  false,
		"(SELECT * FROM people) AS other":                     false,
		"(VALUES (?, ?), (?, ?)) AS v (id, people)":           false,
		"adjustments a JOIN x ON a.people = x.people":         false,
		"adjustments /* people o */ AS a":                     false,
		"peoples AS o":                                        false,
	} {
		u := Update{Table: "people", Set: []SetClause{{Column: "age", Arg: 1}}, From: &Expr{SQL: from, Raw: true}, Where: []Expr{{SQL: "1 = 1"}}}
		if _, _, err := u.Build(MSSQL); (err != nil) != refused {
			t.Errorf("FROM %s: %v, want an error: %v", from, err, refused)
		}
		for _, d := range []dialect.Dialect{SQLite, Postgres} {
			if _, _, err := u.Build(d); err != nil {
				t.Errorf("%s, FROM %s: %v", d.Name(), from, err)
			}
		}
	}
}
