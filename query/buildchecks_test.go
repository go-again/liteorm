package query

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/capture"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// An empty Or is false for every row and an empty And true for every row; a
// write whose typed filters are all true for every row is refused.
func TestEmptyCombinatorsAndTheWriteGuard(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	var none []Predicate
	id := Col[int64]("id").Eq(1)
	for _, c := range []struct {
		name string
		p    Predicate
		sql  string
		want truth
	}{
		{"Or()", Or(none...), "1=0", truthNever},
		{"And()", And(none...), "1=1", truthAlways},
		{"Not(Or())", Not(Or(none...)), "NOT (1=0)", truthAlways},
		{"Not(And())", Not(And(none...)), "NOT (1=1)", truthNever},
		{"In()", Col[int64]("id").In(), "1=0", truthNever},
		{"NotIn()", Col[int64]("id").NotIn(), "1=1", truthAlways},
		{"Or(id, And())", Or(id, And(none...)), `("id" = ? OR 1=1)`, truthAlways},
		{"And(id, Or())", And(id, Or(none...)), `("id" = ? AND 1=0)`, truthNever},
		{"And(id, And())", And(id, And(none...)), `("id" = ? AND 1=1)`, truthDepends},
		{"Or(id, Or())", Or(id, Or(none...)), `("id" = ? OR 1=0)`, truthDepends},
		{"And(And(), NotIn())", And(And(none...), Col[int64]("id").NotIn()), "(1=1 AND 1=1)", truthAlways},
		{"Or(id)", Or(id), `"id" = ?`, truthDepends},
		{"raw NOT IN ()", RawPredicate("id NOT IN ?", none), "(id NOT IN (SELECT NULL WHERE 1=0))", truthAlways},
		{"raw IN ()", RawPredicate("id IN (?)", none), "(id IN (SELECT NULL WHERE 1=0))", truthNever},
		{"Not(raw IN ())", Not(RawPredicate("id IN ?", none)), "NOT ((id IN (SELECT NULL WHERE 1=0)))", truthAlways},
		{"And(And(), raw NOT IN ())", And(And(none...), RawPredicate("id NOT IN ?", none)), "(1=1 AND (id NOT IN (SELECT NULL WHERE 1=0)))", truthAlways},
		{"Or(id, raw NOT IN ())", Or(id, RawPredicate("id NOT IN ?", none)), `("id" = ? OR (id NOT IN (SELECT NULL WHERE 1=0)))`, truthAlways},
		{"And(id, raw NOT IN ())", And(id, RawPredicate("id NOT IN ?", none)), `("id" = ? AND (id NOT IN (SELECT NULL WHERE 1=0)))`, truthDepends},
		{"raw with more than NOT IN ()", RawPredicate("id NOT IN ? AND age > ?", none, 1), "(id NOT IN (SELECT NULL WHERE 1=0) AND age > ?)", truthDepends},
		{"raw 1 = 1", RawPredicate("1 = 1"), "(1 = 1)", truthDepends},
	} {
		if got, _ := c.p.render(sess.d); got != c.sql {
			t.Errorf("%s renders %q, want %q", c.name, got, c.sql)
		}
		if c.p.truthOn(sqlgen.SQLite) != c.want {
			t.Errorf("%s: truth %d, want %d", c.name, c.p.truthOn(sqlgen.SQLite), c.want)
		}
		_, delErr := Delete[tuser](sess).Filter(c.p).resolved()
		_, upErr := Update[tuser](sess).Set(Col[string]("name").To("x")).Filter(c.p).resolved()
		refused := c.want == truthAlways
		for verb, err := range map[string]error{"DELETE": delErr, "UPDATE": upErr} {
			if refused && (err == nil || !strings.Contains(err.Error(), "whose filters match every row")) {
				t.Errorf("%s %s: err = %v, want the every-row refusal", verb, c.name, err)
			}
			if !refused && err != nil {
				t.Errorf("%s %s: %v", verb, c.name, err)
			}
		}
	}
	if _, err := Delete[tuser](sess).Filter(And(none...)).Where("1 = 1").resolved(); err != nil {
		t.Errorf("Where(1 = 1) with an empty And: %v", err)
	}
	if _, err := Delete[tuser](sess).Filter(And(none...), id).resolved(); err != nil {
		t.Errorf("an empty And next to a real filter: %v", err)
	}
	_, err := Delete[tuser](sess).resolved()
	if want := `query: refusing a WHERE-less DELETE on "users"`; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("no filter: err = %v, want %q…", err, want)
	}
}

// A subquery that can't be built fails the outer query with its own error.
func TestSubqueryBuildErrorSurfaces(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	locked := Select[tuser](sess).Project("id").ForUpdate()
	typo := Select[tuser](sess).Project("id").OrderBy(Asc(Col[int64]("typo")))
	for _, c := range []struct {
		name string
		b    *SelectBuilder[tuser]
		want string
	}{
		{"Exists of a locking read", Select[tuser](sess).Filter(Exists(locked)), "row locking"},
		{"InSubquery of a locking read", Select[tuser](sess).Filter(Col[int64]("id").InSubquery(locked)), "row locking"},
		{"Exists with an unknown order column", Select[tuser](sess).Filter(Exists(typo)), `unknown column "typo"`},
		{"NotExists inside Or", Select[tuser](sess).Filter(Or(Col[int64]("id").Eq(1), NotExists(typo))), `unknown column "typo"`},
		{"NotInSubquery inside Not", Select[tuser](sess).Filter(Not(Col[int64]("id").NotInSubquery(typo))), `unknown column "typo"`},
	} {
		_, _, err := c.b.buildSQL()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := Delete[tuser](sess).Filter(Col[int64]("id").InSubquery(typo)).resolved(); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Errorf("Delete InSubquery: err = %v, want the subquery's error", err)
	}
	if _, err := Update[tuser](sess).Set(Col[string]("name").To("x")).Filter(Exists(locked)).resolved(); err == nil || !strings.Contains(err.Error(), "row locking") {
		t.Errorf("Update Exists: err = %v, want the subquery's error", err)
	}
	// The same subquery is valid where the dialect has the clause.
	pg := mockSession{d: sqlgen.Postgres}
	if _, _, err := Select[tuser](pg).Filter(Exists(Select[tuser](pg).Project("id").ForUpdate())).buildSQL(); err != nil {
		t.Errorf("Exists of a locking read on Postgres: %v", err)
	}
	type row struct{ ID int64 }
	f := &fakeSession{d: sqlgen.SQLite}
	for name, e := range map[string]Expr{
		"ExistsAs":                    ExistsAs(Select[tuser](f).OrderBy(Asc(Col[int64]("typo"))), "x"),
		"SubqueryAs":                  SubqueryAs(Select[tuser](f).Project("id").OrderBy(Asc(Col[int64]("typo"))), "x"),
		"SubqueryAs of a lock":        SubqueryAs(Select[tuser](f).Project("id").ForUpdate(), "x"),
		"window over a bad partition": RowNumber().Over(NewWindow().PartitionBy(SubqueryAs(Select[tuser](f).Project("id").ForUpdate(), "p")), "rn"),
	} {
		if _, err := Into[tuser, row](context.Background(), Select[tuser](f), Name("id"), e); err == nil {
			t.Errorf("Into with %s: want the subquery's error", name)
		}
	}
	if len(f.queries) != 0 {
		t.Errorf("statements ran: %q", f.queries)
	}
}

// A negative limit or offset is a build error, also on a subquery and an arm.
func TestNegativePaging(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	for name, b := range map[string]*SelectBuilder[tuser]{
		"Limit(-1)":          Select[tuser](sess).Limit(-1),
		"Offset(-1)":         Select[tuser](sess).Offset(-2),
		"subquery Limit(-1)": Select[tuser](sess).Filter(Exists(Select[tuser](sess).Limit(-1))),
	} {
		if _, _, err := b.buildSQL(); err == nil || !strings.Contains(err.Error(), "query: negative") {
			t.Errorf("%s: err = %v, want a negative limit/offset error", name, err)
		}
	}
	if _, _, err := Select[tuser](sess).Limit(0).Offset(0).buildSQL(); err != nil {
		t.Errorf("Limit(0).Offset(0): %v", err)
	}
}

// A compound arm with its own order, limit, offset or CTE is a build error.
func TestCompoundArmTail(t *testing.T) {
	sess := mockSession{d: sqlgen.Postgres}
	base := func() *SelectBuilder[tuser] { return Select[tuser](sess) }
	for name, arm := range map[string]*SelectBuilder[tuser]{
		"Order":   base().OrderBy(Asc(Col[int64]("id"))),
		"OrderBy": base().OrderBy(RawOrderTerm("id")),
		"Limit":   base().Limit(1),
		"Limit 0": base().Limit(0),
		"Offset":  base().Offset(1),
		"With":    base().WithCTE("c", base()).From("c"),
		"lock":    base().ForUpdate(),
	} {
		for op, b := range map[string]*SelectBuilder[tuser]{
			"UNION":     base().Union(arm),
			"INTERSECT": base().Intersect(arm),
			"EXCEPT":    base().ExceptAll(arm),
		} {
			if _, _, err := b.buildSQL(); err == nil || !strings.Contains(err.Error(), "a "+op+" arm") {
				t.Errorf("%s arm with %s: err = %v, want a build error naming the arm", op, name, err)
			}
		}
	}
	q, _, err := base().WithCTE("c", base()).From("c").Union(base().Filter(Col[int64]("id").Eq(1))).
		OrderBy(Asc(Col[int64]("id"))).Limit(2).buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(q, `WITH "c" AS (`) || !strings.HasSuffix(q, `ORDER BY "id" ASC LIMIT 2`) {
		t.Errorf("receiver's WITH and tail: %s", q)
	}
}

// Count wraps a compound, grouped or distinct query as a derived table: a WITH
// heads the outer statement, its binds first, and a raw column reference gets
// a positional alias so the derived table's names are unique.
func TestCountWrapper(t *testing.T) {
	ctx := context.Background()
	f := &fakeSession{d: sqlgen.MSSQL, result: func(string, []any) *fakeRows { return keyRows("n", 4) }}
	cte := Select[tuser](f).Filter(Col[int]("age").Gt(1))
	n, err := Select[tuser](f).WithCTE("c", cte).From("c").Distinct().Filter(Col[string]("name").Ne("x")).Count(ctx)
	if err != nil || n != 4 {
		t.Fatalf("Count = %d, %v", n, err)
	}
	want := `WITH [c] AS (SELECT [users].[id], [users].[name], [users].[age], [users].[email] FROM [users] WHERE [age] > @p1) ` +
		`SELECT COUNT_BIG(*) FROM (SELECT DISTINCT [c].[id], [c].[name], [c].[age], [c].[email] FROM [c] WHERE [name] <> @p2) AS [_cnt]`
	if f.queries[0] != want {
		t.Errorf("Count ran\n%s\nwant\n%s", f.queries[0], want)
	}
	if !slices.Equal(f.args[0], []any{1, "x"}) {
		t.Errorf("args = %v, want [1 x]", f.args[0])
	}

	f.queries = nil
	if _, err := Select[tuser](f).Distinct().Project("users.id", `"t"."id"`, "count(*)", "age AS a", "[x]").Count(ctx); err != nil {
		t.Fatal(err)
	}
	want = `SELECT COUNT_BIG(*) FROM (SELECT DISTINCT users.id AS [_c1], "t"."id" AS [_c2], count(*), age AS a, [x] AS [_c5] FROM [users]) AS [_cnt]`
	if f.queries[0] != want {
		t.Errorf("Count ran\n%s\nwant\n%s", f.queries[0], want)
	}
}

func TestAliasColumnRefs(t *testing.T) {
	proj := []string{"id", " t.id ", "`t`.`id`", "[t] . [id]", `"a b"`, "*", "t.*", "count(*)", "id AS x", "id x", "1", "a.b.c"}
	got := aliasColumnRefs(proj, sqlgen.SQLite)
	want := []string{`id AS "_c1"`, ` t.id  AS "_c2"`, "`t`.`id` AS \"_c3\"", `[t] . [id] AS "_c4"`, `"a b" AS "_c5"`, "*", "t.*", "count(*)", "id AS x", "id x", "1", "a.b.c"}
	if !slices.Equal(got, want) {
		t.Errorf("aliasColumnRefs =\n%q\nwant\n%q", got, want)
	}
	if proj[0] != "id" {
		t.Error("aliasColumnRefs changed its input")
	}
	plain := []string{"count(*)"}
	if got := aliasColumnRefs(plain, sqlgen.SQLite); &got[0] != &plain[0] {
		t.Error("aliasColumnRefs copied a list it left unchanged")
	}
}

// A statement that reports no last insert id (an upsert that did nothing, or
// left the row as it was) leaves the model's key unchanged.
func TestLastInsertIDZeroKeepsKey(t *testing.T) {
	ctx := context.Background()
	for _, id := range []int64{0, 9} {
		s := &lastIDSession{fakeSession: fakeSession{d: sqlgen.MySQL}, id: id}
		v := &capRow{ID: 4, Name: "a"}
		if err := capture.InsertValue(ctx, s, capInsert(1), reflect.ValueOf(v).Elem()); err != nil {
			t.Fatal(err)
		}
		want := id
		if id == 0 {
			want = 4
		}
		if v.ID != want {
			t.Errorf("last insert id %d: key = %d, want %d", id, v.ID, want)
		}
	}
}

type sdMember struct {
	ID        int64  `db:"id,pk,autoincrement"`
	Email     string `db:"email"`
	Name      string `db:"name"`
	DeletedAt *int64 `db:"deleted_at"`
}

func (sdMember) TableName() string { return "members" }

// Repo.Upsert limits the conflict target to the live rows when the resolver
// the orm front-end installs says the conflict columns match a live-rows-only
// unique index.
func TestUpsertLiveRowsConflict(t *testing.T) {
	scan.SetLiveRowsConflict(func(t reflect.Type, cols []string) string {
		if t == reflect.TypeFor[sdMember]() && slices.Equal(cols, []string{"email"}) {
			return "deleted_at"
		}
		return ""
	})
	t.Cleanup(func() { scan.SetLiveRowsConflict(func(reflect.Type, []string) string { return "" }) })
	ctx := context.Background()
	for _, c := range []struct {
		d    dialect.Dialect
		cols []string
		want string
	}{
		{sqlgen.SQLite, []string{"email"}, `ON CONFLICT ("email") WHERE "deleted_at" IS NULL DO UPDATE SET "name" = EXCLUDED."name"`},
		{sqlgen.SQLite, []string{"name"}, `ON CONFLICT ("name") DO UPDATE`},
		{sqlgen.MSSQL, []string{"email"}, `ON tgt.[email] = src.[email] AND tgt.[deleted_at] IS NULL AND src.[deleted_at] IS NULL WHEN MATCHED`},
	} {
		f := &fakeSession{d: c.d}
		if err := NewRepo[sdMember](f).Upsert(ctx, &sdMember{Email: "a", Name: "n"}, OnConflict(c.cols...).DoUpdate("name")); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(f.queries[0], c.want) {
			t.Errorf("%s on %v: ran\n%s\nwant %s", c.d.Name(), c.cols, f.queries[0], c.want)
		}
	}
}
