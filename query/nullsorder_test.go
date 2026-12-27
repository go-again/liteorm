package query

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type nullable struct {
	ID   int64
	Name string
	Nick *string
	At   time.Time
}

func (nullable) TableName() string { return "people" }

// TestTypedOrderNulls: a typed term orders NULLs first ascending and last
// descending on every dialect, spelled out only where the database's own order
// differs and the column can be NULL.
func TestTypedOrderNulls(t *testing.T) {
	nick := Col[string]("nick")
	const mysqlNull, mssqlNull = "CASE WHEN `nick` IS NULL THEN ", "CASE WHEN [nick] IS NULL THEN "
	for name, c := range map[string]struct {
		term                           OrderTerm
		sqlite, postgres, mysql, mssql string
	}{
		"asc":             {Asc(nick), `"nick" ASC`, `"nick" ASC NULLS FIRST`, "`nick` ASC", `[nick] ASC`},
		"desc":            {Desc(nick), `"nick" DESC`, `"nick" DESC NULLS LAST`, "`nick` DESC", `[nick] DESC`},
		"asc nulls first": {Asc(nick).NullsFirst(), `"nick" ASC`, `"nick" ASC NULLS FIRST`, "`nick` ASC", `[nick] ASC`},
		"asc nulls last": {Asc(nick).NullsLast(), `"nick" ASC NULLS LAST`, `"nick" ASC`,
			mysqlNull + "1 ELSE 0 END, `nick` ASC", mssqlNull + "1 ELSE 0 END, [nick] ASC"},
		"desc nulls first": {Desc(nick).NullsFirst(), `"nick" DESC NULLS FIRST`, `"nick" DESC`,
			mysqlNull + "0 ELSE 1 END, `nick` DESC", mssqlNull + "0 ELSE 1 END, [nick] DESC"},
		"placed, primary key": {Asc(Col[int64]("id")).NullsLast(), `"id" ASC`, `"id" ASC`, "`id` ASC", `[id] ASC`},
		// A read with liteorm.WithNullAsZero accepts a NULL there, and one of other columns any.
		"placed, field without a NULL": {Asc(Col[time.Time]("at")).NullsLast(), `"at" ASC NULLS LAST`, `"at" ASC`,
			"CASE WHEN `at` IS NULL THEN 1 ELSE 0 END, `at` ASC", "CASE WHEN [at] IS NULL THEN 1 ELSE 0 END, [at] ASC"},
		"primary key":          {Desc(Col[int64]("id")), `"id" DESC`, `"id" DESC`, "`id` DESC", `[id] DESC`},
		"field without a NULL": {Desc(Col[time.Time]("at")), `"at" DESC`, `"at" DESC`, "`at` DESC", `[at] DESC`},
		"own table":            {Asc(Col[string]("name").Of("people")), `"people"."name" ASC`, `"people"."name" ASC`, "`people`.`name` ASC", `[people].[name] ASC`},
		"other table":          {Asc(Col[string]("name").Of("boss")), `"boss"."name" ASC`, `"boss"."name" ASC NULLS FIRST`, "`boss`.`name` ASC", `[boss].[name] ASC`},
		"unvalidated":          {Asc(Col[int64]("rank").Unvalidated()), `"rank" ASC`, `"rank" ASC NULLS FIRST`, "`rank` ASC", `[rank] ASC`},
		"raw":                  {RawOrderTerm("nick DESC"), "nick DESC", "nick DESC", "nick DESC", "nick DESC"},
	} {
		for _, w := range []struct {
			d    dialect.Dialect
			want string
		}{{sqlgen.SQLite, c.sqlite}, {sqlgen.Postgres, c.postgres}, {sqlgen.MySQL, c.mysql}, {sqlgen.MSSQL, c.mssql}} {
			q, _, err := Select[nullable](mockSession{d: w.d}).OrderBy(c.term).buildSQL()
			if err != nil {
				t.Fatalf("%s on %s: %v", name, w.d.Name(), err)
			}
			if _, got, _ := strings.Cut(q, " ORDER BY "); got != w.want {
				t.Errorf("%s on %s: ORDER BY %s, want %s", name, w.d.Name(), got, w.want)
			}
		}
	}
}

// TestNullsOrderOnRawTerm: a placement on a raw term is refused, in a query and
// in a window.
func TestNullsOrderOnRawTerm(t *testing.T) {
	raw := RawOrderTerm("lower(nick)").NullsLast()
	if _, _, err := Select[nullable](mockSession{d: sqlgen.Postgres}).OrderBy(raw).buildSQL(); err == nil {
		t.Error("OrderBy(RawOrderTerm(…).NullsLast()): want an error")
	}
	if f := RowNumber().Over(NewWindow().OrderBy(raw), "rn"); f.err == nil {
		t.Error("a window ordered by RawOrderTerm(…).NullsLast(): want an error")
	}
}

// notNullable has the columns of nullable, NOT NULL where the type reads a NULL.
type notNullable struct {
	ID   int64
	Nick *string    `orm:"nick,notnull"`
	At   *time.Time `gorm:"not null"`
	Age  int64      `orm:"age,notnull"`
}

func (notNullable) TableName() string { return "people" }

// TestTypedOrderNotNull: on Postgres a typed term of a NOT NULL column leaves out the order
// of NULLs, unless the query's rows can have one in it.
func TestTypedOrderNotNull(t *testing.T) {
	db := mockSession{d: sqlgen.Postgres}
	nick, at, age := Col[string]("nick"), Col[time.Time]("at"), Col[int64]("age")
	people := func() *SelectBuilder[notNullable] { return Select[notNullable](db) }
	other := Select[nullable](db)
	const on = "boss.id = people.id"
	for name, c := range map[string]struct {
		q    *SelectBuilder[notNullable]
		term OrderTerm
		want string
	}{
		"own table":           {people(), Desc(nick), `"nick" DESC`},
		"gorm tag":            {people(), Asc(at.Of("people")), `"people"."at" ASC`},
		"placed":              {people(), Desc(nick).NullsLast(), `"nick" DESC NULLS LAST`},
		"left join, own":      {people().LeftJoin("boss", on), Asc(nick.Of("people")), `"people"."nick" ASC`},
		"left join, other":    {people().LeftJoin("boss", on), Asc(nick.Of("boss")), `"boss"."nick" ASC NULLS FIRST`},
		"right join":          {people().RightJoin("boss", on), Asc(nick.Of("people")), `"people"."nick" ASC NULLS FIRST`},
		"full join":           {people().FullJoin("boss", on), Asc(nick), `"people"."nick" ASC NULLS FIRST`},
		"raw right join":      {people().Join("right\n outer JOIN boss ON " + on), Desc(nick), `"people"."nick" DESC NULLS LAST`},
		"raw left join":       {people().Join("LEFT JOIN boss ON " + on), Desc(nick), `"people"."nick" DESC`},
		"right join of query": {people().JoinSubquery(RightJoin, "boss", other, on), Desc(nick), `"people"."nick" DESC NULLS LAST`},
		"union":               {people().Union(people()), Asc(nick), `"nick" ASC NULLS FIRST`},
		"another table":       {people().From("archive"), Asc(nick), `"nick" ASC NULLS FIRST`},
		"item":                {people().Project("id", "boss_age AS age"), Asc(age), `"age" ASC NULLS FIRST`},
		"item of a raw list":  {people().Project("id, boss_age age"), Asc(age), `"age" ASC NULLS FIRST`},
		"listed":              {people().Project("id, at"), Asc(at), `"at" ASC`},
		"derived table":       {FromSubquery[notNullable](db, "people", other), Asc(nick), `"nick" ASC NULLS FIRST`},
	} {
		q, _, err := c.q.OrderBy(c.term).buildSQL()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, got, _ := strings.Cut(q, " ORDER BY "); got != c.want {
			t.Errorf("%s: ORDER BY %s, want %s", name, got, c.want)
		}
	}
}

// refusing records the last query and fails it.
type refusing struct {
	mockSession
	sql string
}

func (r *refusing) Query(_ context.Context, sql string, _ ...any) (liteorm.Rows, error) {
	r.sql = sql
	return nil, errors.New("refused")
}

// TestProjectedOrderNotNull: Into's window functions know which columns can be NULL in the
// query, and an item of the select list hides the column whose name it has.
func TestProjectedOrderNotNull(t *testing.T) {
	db := &refusing{mockSession: mockSession{d: sqlgen.Postgres}}
	nick := Col[*string]("nick")
	people := func() *SelectBuilder[notNullable] { return Select[notNullable](db) }
	window := func(c Column[*string]) Expr { return RowNumber().Over(NewWindow().OrderBy(Desc(c)), "rn") }
	const on = "boss.id = people.id"
	for name, c := range map[string]struct {
		q    *SelectBuilder[notNullable]
		item Expr
		want string
	}{
		"window":               {people(), window(nick), `OVER (ORDER BY "nick" DESC) AS "rn"`},
		"window, other":        {people().LeftJoin("boss", on), window(nick.Of("boss")), `(ORDER BY "boss"."nick" DESC NULLS LAST)`},
		"window, right join":   {people().RightJoin("boss", on), window(nick.Of("people")), `(ORDER BY "people"."nick" DESC NULLS LAST)`},
		"column":               {people().OrderBy(Asc(nick)), nick.Expr(), `ORDER BY "nick" ASC`},
		"renamed":              {people().OrderBy(Asc(nick)), RawExpr(`lower(boss.nick) AS "nick"`), `ORDER BY "nick" ASC NULLS FIRST`},
		"renamed, table named": {people().OrderBy(Asc(nick.Of("people"))), RawExpr("lower(boss.nick) as nick"), `ORDER BY "people"."nick" ASC`},
		"other name":           {people().OrderBy(Asc(nick)), RawExpr("lower(nick) AS low"), `ORDER BY "nick" ASC`},
	} {
		_, _ = Into[notNullable, struct{ N string }](t.Context(), c.q, c.item)
		if ends := strings.HasPrefix(c.want, "ORDER"); !strings.Contains(db.sql, c.want) || ends && !strings.HasSuffix(db.sql, c.want) {
			t.Errorf("%s: %s, want %s", name, db.sql, c.want)
		}
	}
	_, _ = people().Project(`max(boss.nick) AS nick`).OrderBy(Asc(nick)).All(t.Context())
	if want := `ORDER BY "nick" ASC NULLS FIRST`; !strings.HasSuffix(db.sql, want) {
		t.Errorf("Project: %s, want %s", db.sql, want)
	}
}

// TestPlacedNullsOfItem: where the placement is a sort key of its own, it repeats the
// expression that the select list gives the name, which alone would mean a column.
func TestPlacedNullsOfItem(t *testing.T) {
	db, age := mockSession{d: sqlgen.MSSQL}, Col[int64]("age")
	people := func() *SelectBuilder[notNullable] { return Select[notNullable](db) }
	for name, c := range map[string]struct {
		q    *SelectBuilder[notNullable]
		want string
	}{
		"item":            {people().Project("id", "SUM(x) AS age"), "CASE WHEN (SUM(x)) IS NULL THEN 1 ELSE 0 END, [age] ASC"},
		"quoted":          {people().Project("id", "boss_age as [age]"), "CASE WHEN (boss_age) IS NULL THEN 1 ELSE 0 END, [age] ASC"},
		"raw list":        {people().Project("f(id, 'a, b'), COALESCE(x, y) AS age, id AS n"), "CASE WHEN (COALESCE(x, y)) IS NULL THEN 1 ELSE 0 END, [age] ASC"},
		"another":         {people().Project("id", "x AS n"), "CASE WHEN [age] IS NULL THEN 1 ELSE 0 END, [age] ASC"},
		"several queries": {people().Project("x AS age").Union(people().Project("y AS age")), "CASE WHEN [age] IS NULL THEN 1 ELSE 0 END, [age] ASC"},
	} {
		q, _, err := c.q.OrderBy(Asc(age).NullsLast()).buildSQL()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, got, _ := strings.Cut(q, " ORDER BY "); got != c.want {
			t.Errorf("%s: ORDER BY %s, want %s", name, got, c.want)
		}
	}
}

// TestPlacedNullsOfItemWithArguments: an item with arguments can't be repeated in the order,
// so its NULLs can't be placed where its name would mean a column.
func TestPlacedNullsOfItemWithArguments(t *testing.T) {
	age, other := Col[int64]("age"), Col[int64]("other").Unvalidated()
	const on = "boss.id = people.boss_id"
	for _, d := range []dialect.Dialect{sqlgen.MSSQL, sqlgen.MySQL, sqlgen.Postgres, sqlgen.SQLite} {
		people := func(alias string) *SelectBuilder[notNullable] {
			return Select[notNullable](mockSession{d: d}).ProjectExprs(RawExpr("COALESCE(x, ?) AS "+alias, 1))
		}
		for name, c := range map[string]struct {
			q       *SelectBuilder[notNullable]
			refused bool
		}{
			"a column's name":        {people("age").OrderBy(Asc(age).NullsLast()), true},
			"the default placement":  {people("age").OrderBy(Asc(age)), false},
			"the table's own column": {people("age").OrderBy(Asc(age.Of("people")).NullsLast()), false},
			"another name":           {people("other").OrderBy(Asc(other).NullsLast()), false},
			"next to a join":         {people("other").LeftJoin("boss", on).OrderBy(Asc(other).NullsLast()), true},
		} {
			_, _, err := c.q.buildSQL()
			if want := c.refused && !d.Features().Has(dialect.FeatNullsOrder); (err != nil) != want {
				t.Errorf("%s, %s: %v, want an error: %v", d.Name(), name, err, want)
			}
		}
	}
}
