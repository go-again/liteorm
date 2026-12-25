package query

import (
	"context"
	"errors"
	"strings"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

type absentVisit struct {
	User string `db:"user_id,pk"`
	Page string `db:"page,pk"`
	N    int64  `db:"n"`
}

func (absentVisit) TableName() string { return "visits" }

// markSession answers like a MySQL connection whose statement has run its branch for a
// new row, or that for a row that is there: with the mark, or a key, that the statement
// reports, and the one a second statement reads.
type markSession struct {
	fakeSession
	answer func(stored, skipped int64) (reported, last int64)
	last   int64
}

func (s *markSession) ExecContext(ctx context.Context, q string, args ...any) (liteorm.Result, error) {
	_, _ = s.fakeSession.ExecContext(ctx, q, args...)
	var reported int64
	reported, s.last = s.answer(args[0].(int64), args[len(args)-1].(int64))
	s.result = func(string, []any) *fakeRows { return keyRows("LAST_INSERT_ID()", s.last) }
	return lastIDResult{reported}, nil
}

func TestInsertIfAbsentStatements(t *testing.T) {
	ctx := context.Background()
	for _, s := range []*fakeSession{
		{d: sqlgen.SQLite, affected: 1},
		{d: sqlgen.Postgres, affected: 1},
		{d: sqlgen.MSSQL, affected: 9, result: func(string, []any) *fakeRows { return &fakeRows{cols: []string{"user_id"}, data: [][]any{{"other"}}} }},
	} {
		v := absentVisit{User: "u", Page: "p", N: 1}
		inserted, err := NewRepo[absentVisit](s).InsertIfAbsent(ctx, &v, "user_id", "page")
		want := map[string]string{
			"sqlite":   `INSERT INTO "visits" ("user_id", "page", "n") VALUES (?, ?, ?) ON CONFLICT ("user_id", "page") DO NOTHING`,
			"postgres": `INSERT INTO "visits" ("user_id", "page", "n") VALUES ($1, $2, $3) ON CONFLICT ("user_id", "page") DO NOTHING`,
			"mssql": `DECLARE @inserted TABLE ([user_id] NVARCHAR(MAX)); MERGE INTO [visits] WITH (HOLDLOCK) AS tgt USING (VALUES (@p1, @p2, @p3)) AS src ([user_id], [page], [n]) ` +
				`ON tgt.[user_id] = src.[user_id] AND tgt.[page] = src.[page] WHEN NOT MATCHED THEN INSERT ([user_id], [page], [n]) VALUES (src.[user_id], src.[page], src.[n]) ` +
				`OUTPUT INSERTED.[user_id] INTO @inserted; SELECT [user_id] FROM @inserted`,
		}[s.d.Name()]
		if err != nil || !inserted || len(s.queries) != 1 || s.queries[0] != want || v.User != "u" {
			t.Errorf("%s: %t, %v, model %+v, ran\n%s\nwant\n%s", s.d.Name(), inserted, err, v, strings.Join(s.queries, "\n"), want)
		}
	}

	// The rows that the triggers of the table wrote are no rows of the MERGE.
	s := &fakeSession{d: sqlgen.MSSQL, affected: 2}
	if inserted, err := NewRepo[absentVisit](s).InsertIfAbsent(ctx, &absentVisit{}, "user_id", "page"); err != nil || inserted {
		t.Errorf("mssql, nothing returned: %t, %v; want false", inserted, err)
	}
}

// TestInsertIfAbsentMarks: on MySQL the answer comes from the marks alone, and there is
// none without them.
func TestInsertIfAbsentMarks(t *testing.T) {
	ctx := context.Background()
	const visit = "INSERT INTO `visits` (`user_id`, `page`, `n`) VALUES (IF(LAST_INSERT_ID(?), ?, NULL), ?, ?) ON DUPLICATE KEY UPDATE `user_id` = IF(LAST_INSERT_ID(?), `user_id`, `user_id`)"
	for _, c := range []struct {
		name     string
		answer   func(stored, skipped int64) (reported, last int64)
		inserted bool
		wantErr  string
		queries  int
	}{
		{"a new row", func(stored, _ int64) (int64, int64) { return stored, 0 }, true, "", 1},
		{"a row that is there", func(_, skipped int64) (int64, int64) { return skipped, 0 }, false, "", 1},
		{"a new row, triggers", func(stored, _ int64) (int64, int64) { return 0, stored }, true, "", 2},
		{"a row that is there, triggers", func(_, skipped int64) (int64, int64) { return 0, skipped }, false, "", 2},
		{"another connection", func(int64, int64) (int64, int64) { return 0, 77 }, false, "doesn't tell whether it stored the row", 2},
	} {
		s := &markSession{fakeSession: fakeSession{d: sqlgen.MySQL, affected: 1}, answer: c.answer}
		inserted, err := NewRepo[absentVisit](s).InsertIfAbsent(ctx, &absentVisit{User: "u", Page: "p"}, "user_id", "page")
		if inserted != c.inserted || len(s.queries) != c.queries || s.queries[0] != visit {
			t.Errorf("%s: %t, ran\n%s\nwant %t, and %d statements that start with\n%s", c.name, inserted, strings.Join(s.queries, "\n"), c.inserted, c.queries, visit)
		}
		if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
		}
	}

	// A key that the database assigns is an answer too, and goes into the model.
	key := &markSession{fakeSession: fakeSession{d: sqlgen.MySQL}, answer: func(int64, int64) (int64, int64) { return 7, 0 }}
	v := capRow{Name: "a"}
	if inserted, err := NewRepo[capRow](key).InsertIfAbsent(ctx, &v, "name"); err != nil || !inserted || v.ID != 7 || len(key.queries) != 1 {
		t.Errorf("a generated key: %t, %v, key %d, ran %q", inserted, err, v.ID, key.queries)
	}
	// A skipped row, and one with an unknown fate, leave the model's key alone.
	for _, last := range []func(stored, skipped int64) (int64, int64){
		func(_, skipped int64) (int64, int64) { return skipped, 0 },
		func(int64, int64) (int64, int64) { return 0, 0 },
	} {
		v := capRow{ID: 3, Name: "a"}
		if inserted, _ := NewRepo[capRow](&markSession{fakeSession: fakeSession{d: sqlgen.MySQL}, answer: last}).InsertIfAbsent(ctx, &v, "name"); inserted || v.ID != 3 {
			t.Errorf("inserted %t, key %d; want false and 3", inserted, v.ID)
		}
	}
	// A result without a last insert id.
	if _, err := NewRepo[absentVisit](&fakeSession{d: sqlgen.MySQL, affected: 1}).InsertIfAbsent(ctx, &absentVisit{}, "user_id"); !errors.Is(err, liteorm.ErrNoRows) {
		t.Errorf("no last insert id: err = %v", err)
	}
}
