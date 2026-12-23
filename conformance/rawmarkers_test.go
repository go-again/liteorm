package conformance_test

import (
	"context"
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/query"
)

type markedNote struct {
	ID   int64
	Note string
}

func (markedNote) TableName() string { return "marked_notes" }

// TestRawWithMarkers runs one statement text on every backend: its ? markers bind
// the arguments, a ? in a literal, a quoted identifier or a comment is text, and
// ?? is the operator where the database has one.
func TestRawWithMarkers(t *testing.T) {
	ctx := context.Background()
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS marked_notes",
				"CREATE TABLE marked_notes (id INTEGER NOT NULL PRIMARY KEY, note VARCHAR(40) NOT NULL)")
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS marked_notes") })

			res, err := query.ExecWithMarkers(ctx, b.db, "INSERT INTO marked_notes (id, note) VALUES (?, 'why?'), (?, ?) /* rows? */", 1, 2, "it's ?")
			if err != nil || res.RowsAffected() != 2 {
				t.Fatalf("insert: %v, %v", res, err)
			}
			const read = "SELECT id, note FROM marked_notes -- which?\n WHERE note IN ('why?', ?) AND id < ? ORDER BY id"
			rows, err := query.RawWithMarkers[markedNote](ctx, b.db, read, "it's ?", 10)
			if err != nil || !slices.Equal(rows, []markedNote{{1, "why?"}, {2, "it's ?"}}) {
				t.Errorf("rows = %v, %v", rows, err)
			}
			col := string(b.db.Dialect().QuoteIdent(nil, "id?"))
			ids, err := query.RawWithMarkers[int64](ctx, b.db, "SELECT id AS "+col+" FROM marked_notes WHERE id > ?", 1)
			if err != nil || !slices.Equal(ids, []int64{2}) {
				t.Errorf("one column = %v, %v", ids, err)
			}
			if _, err := query.RawWithMarkers[int64](ctx, b.db, "SELECT id FROM marked_notes WHERE id = ? AND note = ?", 1); err == nil {
				t.Error("a marker without an argument: no error")
			}

			// In a transaction the session is another one.
			err = liteorm.Transaction(ctx, b.db, func(tx *liteorm.BoundTx) error {
				_, err := query.ExecWithMarkers(ctx, tx, "UPDATE marked_notes SET note = ? WHERE id = ?", "done", 1)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := query.RawWithMarkers[string](ctx, b.db, "SELECT note FROM marked_notes WHERE id = ?", 1); err != nil || !slices.Equal(got, []string{"done"}) {
				t.Errorf("after the update: %v, %v", got, err)
			}

			if !b.db.Dialect().Features().Has(dialect.FeatJSONB) {
				return
			}
			const has = `SELECT d ?? 'k' FROM (SELECT CAST(? AS jsonb) AS d) AS x WHERE d ??| array['k', 'z'] AND $$?$$ = '?'`
			if got, err := query.RawWithMarkers[bool](ctx, b.db, has, `{"k": 1}`); err != nil || !slices.Equal(got, []bool{true}) {
				t.Errorf("the ? operators: %v, %v", got, err)
			}
			if n, err := query.Select[markedNote](b.db).Where(`CAST(? AS jsonb) ?? 'k'`, `{"k": 1}`).Count(ctx); err != nil || n != 2 {
				t.Errorf("a ? operator in Where: %d, %v", n, err)
			}
		})
	}
}
