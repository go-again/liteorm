package orm

import (
	"context"
	"reflect"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

// TestOnlyWithoutColumn: Only and UpdateOnly without a column are errors before any hook or
// statement, as a list of columns that turned out empty must not write the whole row.
func TestOnlyWithoutColumn(t *testing.T) {
	ctx := context.Background()
	rec := &recordSession{d: sqlgen.SQLite}
	repo := NewRepo[wrPost](rec)
	for name, view := range map[string]*Repo[wrPost]{"nil": repo.Only(), "empty": repo.Only([]string{}...)} {
		for verb, err := range map[string]error{
			"Create":     view.Create(ctx, &wrPost{ID: 1}),
			"Update":     view.Update(ctx, &wrPost{ID: 1}),
			"Save":       view.Save(ctx, &wrPost{ID: 1}),
			"Upsert":     view.Upsert(ctx, &wrPost{ID: 1}, query.OnConflict("slug")),
			"CreateMany": view.CreateMany(ctx, []*wrPost{{ID: 1}}, 0),
		} {
			if err == nil || !strings.Contains(err.Error(), "Only on orm.wrPost names no column") {
				t.Errorf("%s of a view with %s columns: %v", verb, name, err)
			}
		}
	}
	for _, r := range []*Repo[wrPost]{repo, repo.Only("title")} {
		if err := r.UpdateOnly(ctx, &wrPost{ID: 1}); err == nil || err.Error() != "orm: UpdateOnly on orm.wrPost names no column" {
			t.Errorf("UpdateOnly without a column: %v", err)
		}
	}
	if len(rec.stmts) > 0 {
		t.Errorf("statements ran: %q", rec.stmts)
	}
}

type loTag struct {
	ID    int64
	Label *string
	Rank  int
}

func (loTag) TableName() string { return "lo_tags" }

type loPost struct {
	ID   int64
	Tags []loTag `orm:"m2m:lo_post_tags"`
}

// TestLoadOrder renders the order of a load: a typed column is the one of the related table,
// next to a join table too, its NULLs come first ascending and last descending on every
// dialect, and a raw term is left as written.
func TestLoadOrder(t *testing.T) {
	ps, err := SchemaOf[loPost]()
	if err != nil {
		t.Fatal(err)
	}
	cs, err := SchemaOf[loTag]()
	if err != nil {
		t.Fatal(err)
	}
	m2m := ps.Relations["Tags"]
	many := &Relation{Kind: RelHasMany, Target: m2m.Target}
	id, label, rank := query.Col[int64]("id"), query.Col[string]("label"), query.Col[int]("rank")
	raw := query.RawOrderTerm("LOWER(label) DESC")
	for _, c := range []struct {
		d     dialect.Dialect
		rel   *Relation
		terms []query.OrderTerm
		want  []string
	}{
		{sqlgen.SQLite, many, []query.OrderTerm{query.Asc(label), query.Desc(id), raw}, []string{`"label" ASC`, `"id" DESC`, "LOWER(label) DESC"}},
		{sqlgen.SQLite, m2m, []query.OrderTerm{query.Asc(label), query.Desc(id), raw}, []string{`"lo_tags"."label" ASC`, `"lo_tags"."id" DESC`, "LOWER(label) DESC"}},
		{sqlgen.SQLite, m2m, []query.OrderTerm{query.Asc(rank.Of("lo_tags"))}, []string{`"lo_tags"."rank" ASC`}},
		{sqlgen.Postgres, m2m, []query.OrderTerm{query.Asc(label), query.Desc(label), query.Asc(label).NullsLast()}, []string{`"lo_tags"."label" ASC NULLS FIRST`, `"lo_tags"."label" DESC NULLS LAST`, `"lo_tags"."label" ASC`}},
		{sqlgen.MSSQL, m2m, []query.OrderTerm{query.Asc(label).NullsLast()}, []string{`CASE WHEN [lo_tags].[label] IS NULL THEN 1 ELSE 0 END, [lo_tags].[label] ASC`}},
		{sqlgen.SQLite, m2m, nil, nil},
	} {
		sess := liteorm.New(noRunQuerier{t}, c.d)
		got, err := buildLoadOpts([]LoadOption{LoadOrderBy(c.terms...)}).orderBy(sess, c.rel, cs)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s, %v: %q, %v; want %q", c.d.Name(), c.rel.Kind, got, err, c.want)
		}
	}
	for _, rel := range []*Relation{many, m2m} {
		_, err := buildLoadOpts([]LoadOption{LoadOrderBy(query.Asc(query.Col[int]("title")))}).orderBy(liteorm.New(noRunQuerier{t}, sqlgen.SQLite), rel, cs)
		if err == nil || !strings.Contains(err.Error(), `unknown column "title" on table "lo_tags"`) {
			t.Errorf("a column the related model lacks: %v", err)
		}
	}
}
