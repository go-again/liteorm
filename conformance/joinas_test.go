package conformance_test

import (
	"context"
	"slices"
	"testing"

	"liteorm.org/query"
)

type jaPerson struct {
	ID     int64
	Name   string
	BossID *int64
}

func (jaPerson) TableName() string { return "ja_people" }

// TestJoinAsAllBackends: a table joined under an alias, with itself and twice, is read, filtered
// and sorted through the alias on every backend.
func TestJoinAsAllBackends(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS ja_people",
				"CREATE TABLE ja_people (id INTEGER NOT NULL PRIMARY KEY, name VARCHAR(20) NOT NULL, boss_id INTEGER NULL)",
				"INSERT INTO ja_people (id, name, boss_id) VALUES (1, 'ann', NULL), (2, 'bob', 1), (3, 'cy', 1), (4, 'di', 2)")
			t.Cleanup(func() { _, _ = b.db.Exec(ctx, "DROP TABLE IF EXISTS ja_people") })
			id, name := query.Col[int64]("id"), query.Col[string]("name")

			type row struct {
				Name  string
				Boss  *string
				Above *string
			}
			got, err := query.Into[jaPerson, row](ctx, query.Select[jaPerson](b.db).
				JoinAs(query.LeftJoin, "b", "ja_people", "b.id = ja_people.boss_id").
				JoinAs(query.LeftJoin, "t", "ja_people", "t.id = b.boss_id AND t.name <> ?", "nobody").
				OrderBy(query.Desc(name.Of("b")), query.Desc(id.Of("ja_people"))),
				name.Of("ja_people").Expr(), query.RawExpr("b.name AS boss"), query.RawExpr("t.name AS above"))
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, r := range got {
				line := r.Name
				for _, s := range []*string{r.Boss, r.Above} {
					if s != nil {
						line += " " + *s
					}
				}
				lines = append(lines, line)
			}
			if want := []string{"di bob ann", "cy ann", "bob ann", "ann"}; !slices.Equal(lines, want) {
				t.Errorf("people with their bosses = %q, want %q", lines, want)
			}

			// All reads the model's own columns, not those of the alias.
			people, err := query.Select[jaPerson](b.db).
				JoinAs(query.InnerJoin, "b", "ja_people", "b.id = ja_people.boss_id").
				Filter(name.Of("b").Eq("ann")).OrderBy(query.Asc(id.Of("ja_people"))).All(ctx)
			if err != nil || len(people) != 2 || people[0].Name != "bob" || people[1].Name != "cy" {
				t.Errorf("who works for ann = %v, %v; want bob and cy", people, err)
			}
			if n, err := query.Select[jaPerson](b.db).JoinAs(query.CrossJoin, "b", "ja_people", "").Count(ctx); err != nil || n != 16 {
				t.Errorf("a cross join with itself has %d rows, %v; want 16", n, err)
			}
		})
	}
}
