package conformance_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect/sqlite"
	"liteorm.org/query"
)

// ttoList adds to what it holds.
type ttoList []string

func (l *ttoList) Scan(src any) error {
	s, _ := src.(string)
	*l = append(*l, strings.Split(s, ",")...)
	return nil
}

// TestTextTimeScansOnce: a time that SQLite hands over as text costs the row a second scan,
// which must not give the other columns their value again.
func TestTextTimeScansOnce(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "text.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	got, err := query.Raw[struct {
		List ttoList
		At   time.Time
		More ttoList
	}](ctx, db, "SELECT 'a,b' AS list, '2026-01-02T03:04:05Z' AS at, 'e' AS more UNION ALL SELECT 'c,d', '2026-01-02T03:04:05Z', 'f'")
	if err != nil || len(got) != 2 {
		t.Fatalf("read %v, %v", got, err)
	}
	for i, want := range []ttoList{{"a", "b"}, {"c", "d"}} {
		if !slices.Equal(got[i].List, want) || len(got[i].More) != 1 || got[i].At.Year() != 2026 {
			t.Errorf("row %d: %v, want the list %v once", i, got[i], want)
		}
	}
}
