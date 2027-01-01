package query

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

func TestUpdateBuilderRender(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	up, err := Update[tuser](sess).Set(Col[string]("name").To("x"), Col[int]("age").To(5)).Where("age < ?", 18).resolved()
	if err != nil {
		t.Fatal(err)
	}
	q, args, err := up.Build(sqlgen.SQLite)
	if err != nil {
		t.Fatal(err)
	}
	if q != `UPDATE "users" SET "name" = ?, "age" = ? WHERE age < ?` {
		t.Errorf("update render: %q", q)
	}
	if len(args) != 3 || args[0] != "x" || args[1] != 5 || args[2] != 18 {
		t.Errorf("args = %v, want [x 5 18]", args)
	}
}

func TestUpdateToRawAndFrom(t *testing.T) {
	// ToRaw without From: a self-referential increment.
	up, _ := Update[tuser](mockSession{d: sqlgen.SQLite}).Set(Col[int]("age").ToRaw("age + ?", 1)).Where("name = ?", "x").resolved()
	q, args, _ := up.Build(sqlgen.SQLite)
	if q != `UPDATE "users" SET "age" = age + ? WHERE name = ?` || len(args) != 2 || args[0] != 1 || args[1] != "x" {
		t.Errorf("ToRaw render: %q args=%v", q, args)
	}

	// UPDATE … FROM renders on the dialects that support it.
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MSSQL} {
		up, err := Update[tuser](mockSession{d: d}).
			Set(Col[string]("name").ToRaw("s.name")).From("src AS s").Where("users.id = s.id").resolved()
		if err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		q, _, _ := up.Build(d)
		if !strings.Contains(q, " FROM src AS s WHERE ") {
			t.Errorf("%s: UPDATE…FROM render: %q", d.Name(), q)
		}
	}
	// Next to the source, a column that an assignment reads is the written table's. An
	// unvalidated one is as written.
	age, delta := Col[int]("age"), Col[int]("delta").Unvalidated()
	up, err := Update[tuser](mockSession{d: sqlgen.Postgres}).
		Set(age.Inc(1), Col[string]("name").ToRaw("? || ? || ?", Col[string]("name"), age.Of("s"), delta)).
		From("src AS s").Where("users.id = s.id").resolved()
	if err != nil {
		t.Fatal(err)
	}
	q, _, _ = up.Build(sqlgen.Postgres)
	if want := `SET "age" = "users"."age" + $1, "name" = "users"."name" || "s"."age" || "delta" FROM`; !strings.Contains(q, want) {
		t.Errorf("UPDATE…FROM: %s, want %s in it", q, want)
	}

	for d, want := range map[dialect.Dialect]string{
		sqlgen.SQLite:   ` RETURNING "users"."id", "users"."name", `,
		sqlgen.Postgres: ` RETURNING "users"."id", "users"."name", `,
		sqlgen.MSSQL:    ` OUTPUT INSERTED.[id], INSERTED.[name], `,
	} {
		stmt, err := Update[tuser](mockSession{d: d}).Set(age.Inc(1)).From("src AS s").Where("users.id = s.id").core.statement(d, true)
		if err != nil {
			t.Fatal(err)
		}
		if q, _, err := stmt.Build(d); err != nil || !strings.Contains(q, want) {
			t.Errorf("%s: %s, %v; want %s in it", d.Name(), q, err, want)
		}
	}

	// MySQL doesn't support UPDATE … FROM — a clear build error.
	if _, err := Update[tuser](mockSession{d: sqlgen.MySQL}).
		Set(Col[string]("name").ToRaw("s.name")).From("src s").Where("x = y").resolved(); err == nil {
		t.Error("UPDATE…FROM on MySQL should error")
	}
}

func TestUpdateReturningOutputOrder(t *testing.T) {
	// On MSSQL the OUTPUT clause sits after SET and before FROM.
	up, _ := Update[tuser](mockSession{d: sqlgen.MSSQL}).
		Set(Col[string]("name").ToRaw("s.name")).From("src AS s").Where("users.id = s.id").resolved()
	up.Returning = []string{"id", "name"}
	up.ReturningTypes = outputTypes(sqlgen.MSSQL, reflect.TypeFor[tuser](), up.Returning)
	q, _, err := up.Build(sqlgen.MSSQL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, "OUTPUT INSERTED.[id], INSERTED.[name] INTO @inserted FROM src AS s WHERE") {
		t.Errorf("MSSQL OUTPUT/FROM order: %q", q)
	}
}

// TestOutputTypes: the table-variable column types come from the storage types
// of the model's fields, with text unbounded: a codec'd field takes its codec's
// storage type, and an explicit `type:` tag is used as written, but for a
// single-byte text type. Other dialects need none.
func TestOutputTypes(t *testing.T) {
	type typed struct {
		ID      int64
		Name    string
		Nick    *string
		Small   int16
		Ok      bool
		Data    []byte
		Created time.Time
		Extra   any
		Tags    []string       `orm:"tags,codec:gob"`
		Meta    map[string]any `orm:"meta,codec:json"`
		Seen    time.Time      `orm:"seen,codec:unixtime"`
		Ref     string         `orm:"ref,type:uniqueidentifier"`
		Seen1   time.Time      `orm:"seen1,type:datetime"`
		Code    string         `orm:"code,type:varchar(10)"`
		Version []byte         `orm:"version,type:rowversion,readonly"`
		Stamp   []byte         `orm:"stamp,type:TIMESTAMP,readonly"`
		Kind    *string        `orm:"kind,type:[dbo].[kind of]"`
		Owner   *string        `orm:"owner,type:sysname"`
		Total   string         `gorm:"column:total;type:decimal(10,2)"`
		Count   int64          `orm:"count,type:int not null"`
	}
	cols := []string{"id", "name", "nick", "small", "ok", "data", "created", "extra", "tags", "meta", "seen", "ref", "seen1", "code", "version", "stamp", "kind", "owner", "total", "count"}
	got := outputTypes(sqlgen.MSSQL, reflect.TypeFor[typed](), cols)
	want := []string{"BIGINT", "NVARCHAR(MAX)", "NVARCHAR(MAX)", "INT", "BIT", "VARBINARY(MAX)", "DATETIME2", "NVARCHAR(MAX)", "VARBINARY(MAX)", "NVARCHAR(MAX)", "BIGINT", "uniqueidentifier", "datetime", "NVARCHAR(MAX)", "BINARY(8)", "BINARY(8)", "[dbo].[kind of] NULL", "sysname NULL", "decimal(10,2)", "int not null"}
	if !slices.Equal(got, want) {
		t.Errorf("outputTypes = %v, want %v", got, want)
	}
	if got := outputTypes(sqlgen.Postgres, reflect.TypeFor[typed](), cols); got != nil {
		t.Errorf("outputTypes on a RETURNING dialect = %v, want nil", got)
	}
}

func TestWriteWhereGuard(t *testing.T) {
	sess := mockSession{d: sqlgen.SQLite}
	if _, err := Update[tuser](sess).Set(Col[string]("name").To("x")).resolved(); err == nil {
		t.Error("a WHERE-less UPDATE should be refused")
	}
	if _, err := Delete[tuser](sess).resolved(); err == nil {
		t.Error("a WHERE-less DELETE should be refused")
	}
	// An explicit tautology opts in to affecting every row.
	if _, err := Update[tuser](sess).Set(Col[string]("name").To("x")).Where("1 = 1").resolved(); err != nil {
		t.Errorf("Where(\"1 = 1\") should be allowed: %v", err)
	}
}

func TestUpdateUnknownColumn(t *testing.T) {
	if _, err := Update[tuser](mockSession{d: sqlgen.SQLite}).Set(Col[int]("nope").To(1)).Where("1=1").resolved(); err == nil {
		t.Error("Set on an unknown column should error")
	}
}

func TestDeleteBuilderRender(t *testing.T) {
	del, err := Delete[tuser](mockSession{d: sqlgen.SQLite}).Filter(Col[int]("age").Lt(18)).resolved()
	if err != nil {
		t.Fatal(err)
	}
	q, args, _ := del.Build(sqlgen.SQLite)
	if q != `DELETE FROM "users" WHERE "age" < ?` || len(args) != 1 || args[0] != 18 {
		t.Errorf("delete render: %q args=%v", q, args)
	}
}

// TestWriteTerminalsRunStatement: Exec runs the resolved UPDATE/DELETE, and
// Returning runs it with the model's read columns returned (RETURNING, or OUTPUT
// into a table variable), on every dialect that can return rows; on MySQL
// Returning errors before anything runs, and a resolve error stops both.
func TestWriteTerminalsRunStatement(t *testing.T) {
	ctx := t.Context()
	cases := []struct {
		d               dialect.Dialect
		upExec, upRet   string
		delExec, delRet string
	}{
		{sqlgen.SQLite,
			`UPDATE "users" SET "name" = ? WHERE "age" < ?`,
			`UPDATE "users" SET "name" = ? WHERE "age" < ? RETURNING "id", "name", "age", "email"`,
			`DELETE FROM "users" WHERE "age" < ?`,
			`DELETE FROM "users" WHERE "age" < ? RETURNING "id", "name", "age", "email"`},
		{sqlgen.Postgres,
			`UPDATE "users" SET "name" = $1 WHERE "age" < $2`,
			`UPDATE "users" SET "name" = $1 WHERE "age" < $2 RETURNING "id", "name", "age", "email"`,
			`DELETE FROM "users" WHERE "age" < $1`,
			`DELETE FROM "users" WHERE "age" < $1 RETURNING "id", "name", "age", "email"`},
		{sqlgen.MSSQL,
			`UPDATE [users] SET [name] = @p1 WHERE [age] < @p2`,
			`DECLARE @inserted TABLE ([id] BIGINT, [name] NVARCHAR(MAX), [age] BIGINT, [email] NVARCHAR(MAX)); UPDATE [users] SET [name] = @p1 OUTPUT INSERTED.[id], INSERTED.[name], INSERTED.[age], INSERTED.[email] INTO @inserted WHERE [age] < @p2; SELECT [id], [name], [age], [email] FROM @inserted`,
			`DELETE FROM [users] WHERE [age] < @p1`,
			`DECLARE @deleted TABLE ([id] BIGINT, [name] NVARCHAR(MAX), [age] BIGINT, [email] NVARCHAR(MAX)); DELETE FROM [users] OUTPUT DELETED.[id], DELETED.[name], DELETED.[age], DELETED.[email] INTO @deleted WHERE [age] < @p1; SELECT [id], [name], [age], [email] FROM @deleted`},
		{sqlgen.MySQL,
			"UPDATE `users` SET `name` = ? WHERE `age` < ?", "",
			"DELETE FROM `users` WHERE `age` < ?", ""},
	}
	for _, c := range cases {
		s := &fakeSession{d: c.d}
		up := Update[tuser](s).Set(Col[string]("name").To("x")).Filter(Col[int]("age").Lt(18))
		del := Delete[tuser](s).Filter(Col[int]("age").Lt(18))
		if _, err := up.Exec(ctx); err != nil {
			t.Fatalf("%s update exec: %v", c.d.Name(), err)
		}
		_, upErr := up.Returning(ctx)
		if _, err := del.Exec(ctx); err != nil {
			t.Fatalf("%s delete exec: %v", c.d.Name(), err)
		}
		_, delErr := del.Returning(ctx)
		want := []string{c.upExec, c.upRet, c.delExec, c.delRet}
		wantArgs := [][]any{{"x", 18}, {"x", 18}, {18}, {18}}
		if c.upRet == "" {
			if upErr == nil || delErr == nil {
				t.Errorf("%s: Returning should error (update %v, delete %v)", c.d.Name(), upErr, delErr)
			}
			want = []string{c.upExec, c.delExec}
			wantArgs = [][]any{{"x", 18}, {18}}
		} else if upErr != nil || delErr != nil {
			t.Fatalf("%s: Returning: update %v, delete %v", c.d.Name(), upErr, delErr)
		}
		if !slices.Equal(s.queries, want) {
			t.Errorf("%s ran:\n got %q\nwant %q", c.d.Name(), s.queries, want)
		}
		for i := range min(len(s.args), len(wantArgs)) {
			if !slices.Equal(s.args[i], wantArgs[i]) {
				t.Errorf("%s statement %d args = %v, want %v", c.d.Name(), i, s.args[i], wantArgs[i])
			}
		}
	}

	// A resolve error (here a WHERE-less write) runs nothing.
	s := &fakeSession{d: sqlgen.SQLite}
	if _, err := Update[tuser](s).Set(Col[string]("name").To("x")).Exec(ctx); err == nil {
		t.Error("WHERE-less UPDATE Exec should error")
	}
	if _, err := Update[tuser](s).Set(Col[string]("name").To("x")).Returning(ctx); err == nil {
		t.Error("WHERE-less UPDATE Returning should error")
	}
	if _, err := Delete[tuser](s).Exec(ctx); err == nil {
		t.Error("WHERE-less DELETE Exec should error")
	}
	if _, err := Delete[tuser](s).Returning(ctx); err == nil {
		t.Error("WHERE-less DELETE Returning should error")
	}
	if len(s.queries) != 0 {
		t.Errorf("ran %q after a resolve error", s.queries)
	}
}

// TestUnfilteredWriteSentinel: both refusals of a write that would touch every
// row, the one with no WHERE and the one whose filters all match every row,
// wrap ErrUnfilteredWrite and keep their own message; the terminals return it
// before running anything.
func TestUnfilteredWriteSentinel(t *testing.T) {
	ctx := context.Background()
	sess := mockSession{d: sqlgen.SQLite}
	always := Col[int64]("id").NotIn()
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"no WHERE UPDATE":     {second(Update[tuser](sess).Set(Col[string]("name").To("x")).resolved()), `query: refusing a WHERE-less UPDATE on "users"`},
		"no WHERE DELETE":     {second(Delete[tuser](sess).resolved()), `query: refusing a WHERE-less DELETE on "users"`},
		"every-row UPDATE":    {second(Update[tuser](sess).Set(Col[string]("name").To("x")).Filter(always).resolved()), `query: refusing a UPDATE on "users" whose filters match every row`},
		"every-row DELETE":    {second(Delete[tuser](sess).Filter(And()).resolved()), `query: refusing a DELETE on "users" whose filters match every row`},
		"no WHERE Exec":       {second(Delete[tuser](sess).Exec(ctx)), `query: refusing a WHERE-less DELETE`},
		"every-row Where":     {second(Delete[tuser](sess).Where("id NOT IN ?", []int64{}).resolved()), `query: refusing a DELETE on "users" whose filters match every row`},
		"every-row mix":       {second(Delete[tuser](sess).Where("(id NOT IN (?))", []int64{}).Filter(always).resolved()), `query: refusing a DELETE on "users" whose filters match every row`},
		"every-row comment":   {second(Delete[tuser](sess).Where("/* all but */ id NOT IN ?", []int64{}).resolved()), `query: refusing a DELETE on "users" whose filters match every row`},
		"every-row lists":     {second(Delete[tuser](sess).Filter(RawPredicate("id NOT IN ? AND NOT (name IN ?)", []int64{}, []string{})).resolved()), `query: refusing a DELETE on "users" whose filters match every row`},
		"every-row Returning": {second(Update[tuser](sess).Set(Col[string]("name").To("x")).Filter(always).Returning(ctx)), `query: refusing a UPDATE`},
	} {
		if !errors.Is(c.err, ErrUnfilteredWrite) {
			t.Errorf("%s: %v does not wrap ErrUnfilteredWrite", name, c.err)
		}
		if c.err == nil || !strings.HasPrefix(c.err.Error(), c.want) {
			t.Errorf("%s: message %v, want prefix %q", name, c.err, c.want)
		}
	}
	if _, err := Delete[tuser](sess).Filter(Col[int64]("id").Eq(1)).resolved(); errors.Is(err, ErrUnfilteredWrite) {
		t.Errorf("a filtered DELETE: %v", err)
	}
	for _, b := range []*DeleteBuilder[tuser]{
		Delete[tuser](sess).Where("id NOT IN ?", []int64{1}),
		Delete[tuser](sess).Where("id NOT IN ?", []int64{}).Where("age > ?", 3),
		Delete[tuser](sess).Where("id NOT IN ?", []int64{}).Filter(Col[int64]("id").Eq(1)),
		Delete[tuser](sess).Where("1 = 1"),
	} {
		if _, err := b.resolved(); err != nil {
			t.Errorf("a filtered DELETE: %v", err)
		}
	}
}

// second returns the error of a two-result call.
func second[V any](_ V, err error) error { return err }
