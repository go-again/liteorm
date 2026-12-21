package query

import (
	"context"
	"fmt"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type pkOne struct {
	ID   int64
	Name string
}

func (pkOne) TableName() string { return "pk_ones" }

type pkPair struct {
	Tenant int64  `db:"tenant,pk"`
	Code   string `db:"code,pk"`
	Name   string
}

func (pkPair) TableName() string { return "pk_pairs" }

type pkNone struct {
	Name string
}

func (pkNone) TableName() string { return "pk_nones" }

// TestRepoKeyedStatements pins the SQL and the bound arguments of the keyed
// Repo verbs on every dialect, for a single and a composite key.
func TestRepoKeyedStatements(t *testing.T) {
	ctx := context.Background()
	want := map[string][]string{
		"sqlite": {
			`SELECT "pk_ones"."id", "pk_ones"."name" FROM "pk_ones" WHERE "id" = ? LIMIT 1 [7]`,
			`UPDATE "pk_ones" SET "name" = ? WHERE "id" = ? [n 7]`,
			`DELETE FROM "pk_ones" WHERE "id" = ? [7]`,
			`SELECT "pk_pairs"."tenant", "pk_pairs"."code", "pk_pairs"."name" FROM "pk_pairs" WHERE "tenant" = ? AND "code" = ? LIMIT 1 [1 c]`,
			`UPDATE "pk_pairs" SET "code" = ?, "name" = ? WHERE "tenant" = ? AND "code" = ? [c n 1 c]`,
			`DELETE FROM "pk_pairs" WHERE "tenant" = ? AND "code" = ? [1 c]`,
		},
		"postgres": {
			`SELECT "pk_ones"."id", "pk_ones"."name" FROM "pk_ones" WHERE "id" = $1 LIMIT 1 [7]`,
			`UPDATE "pk_ones" SET "name" = $1 WHERE "id" = $2 [n 7]`,
			`DELETE FROM "pk_ones" WHERE "id" = $1 [7]`,
			`SELECT "pk_pairs"."tenant", "pk_pairs"."code", "pk_pairs"."name" FROM "pk_pairs" WHERE "tenant" = $1 AND "code" = $2 LIMIT 1 [1 c]`,
			`UPDATE "pk_pairs" SET "code" = $1, "name" = $2 WHERE "tenant" = $3 AND "code" = $4 [c n 1 c]`,
			`DELETE FROM "pk_pairs" WHERE "tenant" = $1 AND "code" = $2 [1 c]`,
		},
		"mysql": {
			"SELECT `pk_ones`.`id`, `pk_ones`.`name` FROM `pk_ones` WHERE `id` = ? LIMIT 1 [7]",
			"UPDATE `pk_ones` SET `name` = ? WHERE `id` = ? [n 7]",
			"DELETE FROM `pk_ones` WHERE `id` = ? [7]",
			"SELECT `pk_pairs`.`tenant`, `pk_pairs`.`code`, `pk_pairs`.`name` FROM `pk_pairs` WHERE `tenant` = ? AND `code` = ? LIMIT 1 [1 c]",
			"UPDATE `pk_pairs` SET `code` = ?, `name` = ? WHERE `tenant` = ? AND `code` = ? [c n 1 c]",
			"DELETE FROM `pk_pairs` WHERE `tenant` = ? AND `code` = ? [1 c]",
		},
		"mssql": {
			`SELECT [pk_ones].[id], [pk_ones].[name] FROM [pk_ones] WHERE [id] = @p1 ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY [7]`,
			`UPDATE [pk_ones] SET [name] = @p1 WHERE [id] = @p2 [n 7]`,
			`DELETE FROM [pk_ones] WHERE [id] = @p1 [7]`,
			`SELECT [pk_pairs].[tenant], [pk_pairs].[code], [pk_pairs].[name] FROM [pk_pairs] WHERE [tenant] = @p1 AND [code] = @p2 ORDER BY (SELECT NULL) OFFSET 0 ROWS FETCH NEXT 1 ROWS ONLY [1 c]`,
			`UPDATE [pk_pairs] SET [code] = @p1, [name] = @p2 WHERE [tenant] = @p3 AND [code] = @p4 [c n 1 c]`,
			`DELETE FROM [pk_pairs] WHERE [tenant] = @p1 AND [code] = @p2 [1 c]`,
		},
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		t.Run(d.Name(), func(t *testing.T) {
			fs := &fakeSession{d: d}
			one := NewRepo[pkOne](fs)
			_, _ = one.Get(ctx, int64(7))
			_ = one.Update(ctx, &pkOne{ID: 7, Name: "n"})
			_ = one.Delete(ctx, int64(7))
			pair := NewRepo[pkPair](fs)
			_, _ = pair.Get(ctx, int64(1), "c")
			_ = pair.Update(ctx, &pkPair{Tenant: 1, Code: "c", Name: "n"})
			_ = pair.Delete(ctx, int64(1), "c")
			var got []string
			for i, q := range fs.queries {
				got = append(got, fmt.Sprintf("%s %v", q, fs.args[i]))
			}
			if w := want[d.Name()]; strings.Join(got, "\n") != strings.Join(w, "\n") {
				t.Errorf("statements:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(w, "\n"))
			}
		})
	}
}

// TestRepoKeyedVerbsNeedAKey: a keyed verb on a model without a primary key is
// an error naming the verb and the type, and runs nothing.
func TestRepoKeyedVerbsNeedAKey(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.SQLite}
	r := NewRepo[pkNone](fs)
	_, getErr := r.Get(ctx, 1)
	verbs := map[string]error{
		"Get":    getErr,
		"Update": r.Update(ctx, &pkNone{}),
		"Delete": r.Delete(ctx, 1),
	}
	for verb, err := range verbs {
		want := "query: " + verb + ": type query.pkNone has no primary key"
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", verb, err, want)
		}
	}
	if len(fs.queries) != 0 {
		t.Errorf("statements ran: %q", fs.queries)
	}
}

// lastIDSession answers ExecContext with a result that reports a last insert id.
type lastIDSession struct {
	fakeSession
	id int64
}

type lastIDResult struct{ id int64 }

func (lastIDResult) RowsAffected() int64            { return 1 }
func (r lastIDResult) LastInsertId() (int64, error) { return r.id, nil }

func (s *lastIDSession) ExecContext(ctx context.Context, q string, args ...any) (liteorm.Result, error) {
	_, _ = s.fakeSession.ExecContext(ctx, q, args...)
	return lastIDResult{s.id}, nil
}

// TestCapturingInsertStatements pins the statement each dialect runs for a
// capturing insert and where the generated key comes from: the returned row
// (RETURNING/OUTPUT) or the result's last insert id.
func TestCapturingInsertStatements(t *testing.T) {
	ctx := context.Background()
	want := map[string]string{
		"sqlite":   `INSERT INTO "caps" ("name") VALUES (?) RETURNING "id"`,
		"postgres": `INSERT INTO "caps" ("name") VALUES ($1) RETURNING "id"`,
		"mysql":    "INSERT INTO `caps` (`name`) VALUES (?)",
		"mssql":    `DECLARE @inserted TABLE ([id] BIGINT); INSERT INTO [caps] ([name]) OUTPUT INSERTED.[id] INTO @inserted VALUES (@p1); SELECT [id] FROM @inserted`,
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		t.Run(d.Name(), func(t *testing.T) {
			s := &lastIDSession{fakeSession: fakeSession{d: d, result: func(string, []any) *fakeRows { return keyRows("id", 5) }}, id: 5}
			v := &capRow{Name: "a"}
			if err := InsertCapturingPK(ctx, s, capInsert(1), v); err != nil {
				t.Fatal(err)
			}
			if v.ID != 5 {
				t.Errorf("ID = %d, want 5", v.ID)
			}
			vs := []*capRow{{Name: "a"}}
			if err := InsertManyCapturingPK(ctx, s, capInsert(1), vs); err != nil {
				t.Fatal(err)
			}
			wantManyID := int64(5)
			if !d.Features().Has(dialect.FeatReturning) && !d.Features().Has(dialect.FeatOutput) {
				wantManyID = 0 // a batch reads keys back only through returned rows
			}
			if vs[0].ID != wantManyID {
				t.Errorf("batch ID = %d, want %d", vs[0].ID, wantManyID)
			}
			if got := strings.Join(s.queries, "\n"); got != want[d.Name()]+"\n"+want[d.Name()] {
				t.Errorf("statements:\n%s\nwant twice:\n%s", got, want[d.Name()])
			}
		})
	}
}
