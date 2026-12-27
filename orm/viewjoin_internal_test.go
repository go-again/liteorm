package orm

import (
	"context"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
	"liteorm.org/query"
)

type vjPlayer struct {
	ID        int64
	TeamID    int64
	DeletedAt *time.Time `orm:"deleted_at,softdelete"`
}

func (vjPlayer) TableName() string { return "vj_players" }

// TestViewWithJoin renders the reads of a view that joins a table with the key and the
// soft-delete column of the model: next to it both are written with the model's table.
func TestViewWithJoin(t *testing.T) {
	ctx := context.Background()
	inTeam := func(q *query.SelectBuilder[vjPlayer]) *query.SelectBuilder[vjPlayer] {
		return q.InnerJoin("vj_teams", "vj_teams.id = vj_players.team_id")
	}
	for _, d := range []dialect.Dialect{sqlgen.SQLite, sqlgen.Postgres, sqlgen.MySQL, sqlgen.MSSQL} {
		quoted := func(names ...string) string {
			for i, n := range names {
				names[i] = string(d.QuoteIdent(nil, n))
			}
			return strings.Join(names, ".")
		}
		id, deleted := quoted("vj_players", "id"), quoted("vj_players", "deleted_at")
		p1, p2 := string(d.AppendPlaceholder(nil, 1)), string(d.AppendPlaceholder(nil, 2))
		rec := &recordSession{d: d}
		plain := NewRepo[vjPlayer](rec)
		view := plain.Scopes(inTeam)
		for name, c := range map[string]struct {
			read func() error
			want string
		}{
			"Find":        {func() error { _, err := view.Find(ctx); return err }, "WHERE " + deleted + " IS NULL"},
			"OnlyDeleted": {func() error { _, err := view.OnlyDeleted().Find(ctx); return err }, "WHERE " + deleted + " IS NOT NULL"},
			"Get":         {func() error { _, _ = view.IncludeDeleted().Get(ctx, 7); return nil }, "WHERE " + id + " = " + p1},
			"GetMany":     {func() error { _, err := view.IncludeDeleted().GetMany(ctx, 7, 8); return err }, "WHERE " + id + " IN (" + p1 + ", " + p2 + ")"},
			"FindInBatches": {func() error {
				return view.IncludeDeleted().FindInBatches(ctx, 5, func([]vjPlayer) error { return nil })
			}, "ORDER BY " + id + " ASC"},
			"without a join": {func() error { _, err := plain.Find(ctx); return err }, "WHERE " + quoted("deleted_at") + " IS NULL"},
		} {
			rec.stmts = nil
			if err := c.read(); err != nil {
				t.Errorf("%s on %s: %v", name, d.Name(), err)
			}
			if len(rec.stmts) != 1 || !strings.Contains(rec.stmts[0], c.want) {
				t.Errorf("%s on %s: %q, want %s in it", name, d.Name(), rec.stmts, c.want)
			}
		}
	}
}
