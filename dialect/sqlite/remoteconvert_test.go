package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite"
	"liteorm.org/dialect/sqlite/internal/remotefake"
	"liteorm.org/query"
)

// conversionSQL returns the statement of the quicSQL guide that rewrites the times of
// events.at which the quicSQL driver wrote.
func conversionSQL(t *testing.T) string {
	t.Helper()
	guide, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "quicsql.md"))
	if os.IsNotExist(err) {
		t.Skip("the guides are not part of the module")
	}
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(guide), "\n## Times written in the old form\n")
	_, block, _ := strings.Cut(section, "```sql\n")
	stmt, _, ok := strings.Cut(block, "```")
	if !ok || !strings.Contains(stmt, "UPDATE events") {
		t.Fatal("the guide has no conversion")
	}
	return stmt
}

// TestConversionOfDriverTimes: the statement in the guide gives the times that the quicSQL
// driver wrote the text of a local session, and leaves everything else as it is.
func TestConversionOfDriverTimes(t *testing.T) {
	ctx := context.Background()
	convert := conversionSQL(t)
	path := filepath.Join(t.TempDir(), "old.db")
	raw, _, err := remotefake.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	execAllSQLite(t, db, "CREATE TABLE events (id INTEGER PRIMARY KEY, at TIMESTAMP, want)", "CREATE INDEX events_at ON events (at)")

	zones := []*time.Location{time.UTC, time.FixedZone("", 2*3600), time.FixedZone("", -(5*3600 + 30*60)), time.FixedZone("", 14*3600), time.FixedZone("", -(23*3600 + 59*60)), time.FixedZone("", 60)}
	fractions := []time.Duration{0, 1, 10, 120, 1_000, 123_456, 1_000_000, 50_000_000, 100_000_000, 500_000_000, 987_654_321, 999_999_999, 999_999_000}
	base := append([]time.Time{time.Date(0, 1, 2, 0, 0, 0, 0, time.UTC), time.Date(2024, 2, 29, 23, 59, 59, 0, time.UTC), time.Date(1900, 2, 28, 23, 59, 59, 0, time.UTC), time.Date(9999, 12, 30, 23, 59, 59, 0, time.UTC)}, remoteTimes...)
	n := 0
	for _, b := range base {
		for _, f := range fractions {
			for _, zone := range zones {
				at := b.Truncate(time.Second).Add(f).In(zone)
				if y, u := at.Year(), at.UTC().Year(); y < 0 || y > 9999 || u < 0 || u > 9999 {
					continue
				}
				if _, err := raw.ExecContext(ctx, "INSERT INTO events (at) VALUES (?)", at); err != nil { // as the driver writes it
					t.Fatal(err)
				}
				if _, err := db.ExecContext(ctx, "UPDATE events SET want = ? WHERE id = last_insert_rowid() OR id = (SELECT max(id) FROM events)", at); err != nil {
					t.Fatal(err)
				}
				n++
			}
		}
	}
	const kept = "INSERT INTO events (at, want) SELECT v, v FROM (SELECT ? AS v)"
	for _, v := range []any{
		nil, int64(5), 1.5, "", "tomorrow", "2026-01-02", "2026-01-02T03:04:05", "2026-01-02 03:04:05", "2026-01-02 03:04:05.5 +0000 UTC", "2026-01-02 03:04:05Z",
		"2026-01-02T03:04:05Z and more", "2026-01-02T03:04:05.Z", "2026-01-02T03:04:05.1234567891Z", "2026-01-02T03:04:05z", "2026-01-02T03:04Z",
		"2026-02-30T03:04:05Z", "2026-13-01T03:04:05Z", "2026-01-02T24:00:00Z", "2026-01-02T03:04:60Z", "2026-01-02T03:04:05+24:00", "2026-01-02T03:04:05+02:60", "2026-01-02T03:04:05+0200",
		"0000-01-01T01:00:00+02:00", "9999-12-31T23:00:00-02:00", "2026-01-02T03:04:05Z\x00", []byte("2026-01-02T03:04:05Z"), `{"at":"2026-01-02T03:04:05Z"}`, " 2026-01-02T03:04:05Z",
	} {
		if _, err := db.ExecContext(ctx, kept, v); err != nil {
			t.Fatal(err)
		}
	}
	// Digits that a driver of another language writes.
	if _, err := db.ExecContext(ctx, "INSERT INTO events (at, want) VALUES ('2026-01-02T03:04:05.500Z', '2026-01-02 03:04:05.5 +0000 UTC'), ('2026-01-02T03:04:05.000000000+00:00', '2026-01-02 03:04:05 +0000 UTC')"); err != nil {
		t.Fatal(err)
	}
	for run := range 2 {
		if err := liteorm.Transaction(ctx, db, func(tx *liteorm.BoundTx) error { _, err := tx.ExecContext(ctx, convert); return err }); err != nil {
			t.Fatal(err)
		}
		wrong, err := query.Raw[string](ctx, db, "SELECT id || ': ' || quote(at) || ', want ' || quote(want) FROM events WHERE at IS NOT want OR typeof(at) <> typeof(want)")
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wrong[:min(len(wrong), 20)] {
			t.Errorf("run %d: row %s", run+1, w)
		}
	}
	if n < 500 {
		t.Errorf("%d times", n)
	}
}
