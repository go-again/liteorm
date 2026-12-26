package sqlite_test

import (
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/query"
)

// TestTextTimeOtherColumnFails: when a time is read from the text of an expression, and
// another column of the row can't be read, the error is about that one.
func TestTextTimeOtherColumnFails(t *testing.T) {
	db, err := sqlite.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	type row struct {
		At time.Time `db:"at"`
		N  int8      `db:"n"`
	}
	const at = "SELECT max('2024-05-06 07:08:09+00:00') AS at, "
	if got, err := query.Raw[row](t.Context(), db, at+"5 AS n"); err != nil || len(got) != 1 || got[0].At.Year() != 2024 || got[0].N != 5 {
		t.Fatalf("a row that can be read: %+v, %v", got, err)
	}
	for _, c := range []struct{ sql, want string }{
		{at + "300 AS n", `name "n"`},
		{at + "NULL AS n", `name "n"`},
		{at + "5 AS n UNION ALL " + at + "300", `name "n"`}, // after a row that was read
		{"SELECT 'noon' AS at, 5 AS n", `name "at"`},
		{"SELECT 'noon' AS at, 300 AS n", `name "at"`},
	} {
		if _, err := query.Raw[row](t.Context(), db, c.sql); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s\n%v, want the error of the column with %s", c.sql, err, c.want)
		}
	}
}
