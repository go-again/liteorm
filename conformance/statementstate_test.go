package conformance_test

import (
	"slices"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/query"
)

// TestStatementStateReads: a query without arguments about the statement before it isn't
// disturbed by its own preparation, the first time it runs and later.
func TestStatementStateReads(t *testing.T) {
	eachMySQLServer(t, func(t *testing.T, dsn string) {
		ctx := t.Context()
		err := openMySQLServer(t, dsn).RunPinned(ctx, func(s *liteorm.DB) error {
			exec := func(text string) {
				t.Helper()
				if _, err := s.Exec(ctx, text); err != nil {
					t.Fatal(err)
				}
			}
			exec("DROP TABLE IF EXISTS fr_state")
			exec("CREATE TABLE fr_state (id BIGINT PRIMARY KEY AUTO_INCREMENT, v INT)")
			defer exec("DROP TABLE fr_state")
			exec("INSERT INTO fr_state (id, v) VALUES (1, 1), (2, 2)")
			for range 2 {
				for _, c := range []struct {
					before, read string
					want         int64
				}{
					{"INSERT INTO fr_state (v) VALUES (1), (2), (3)", "SELECT ROW_COUNT()", 3},
					{"INSERT INTO fr_state (id, v) VALUES (LAST_INSERT_ID(70), 1) ON DUPLICATE KEY UPDATE v = 2", "SELECT LAST_INSERT_ID()", 70},
					{"INSERT IGNORE INTO fr_state (id, v) VALUES (1, 1), (2, 2)", "SELECT @@warning_count", 2},
				} {
					exec(c.before)
					got, err := query.Raw[int64](ctx, s, c.read)
					if err != nil || !slices.Equal(got, []int64{c.want}) {
						t.Errorf("%s: %v, %v; want %d", c.read, got, err, c.want)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Error(err)
		}
	})
}
