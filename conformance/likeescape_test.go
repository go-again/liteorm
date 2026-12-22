package conformance_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"liteorm.org/orm"
	"liteorm.org/query"
)

type likeRow struct {
	ID  int64
	Txt string
}

func (likeRow) TableName() string { return "like_rows" }

// TestLiteralSubstringAllBackends: Contains, HasPrefix and HasSuffix match their
// argument literally on every backend, brackets and other pattern characters
// included.
func TestLiteralSubstringAllBackends(t *testing.T) {
	ctx := context.Background()
	values := []string{"a", "b", "[ab]", "x[", "a^b", `a\b`, "ab", "c-d", "a]", "[a-c]", "[^a]", "100%", "a_b", "x~y"}
	for _, b := range liveBackends(t) {
		t.Run(string(b.id), func(t *testing.T) {
			execAll(t, b.db, "DROP TABLE IF EXISTS like_rows")
			if err := orm.AutoMigrate[likeRow](ctx, b.db); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = b.db.ExecContext(ctx, "DROP TABLE IF EXISTS like_rows") })
			for _, v := range values {
				if err := query.NewRepo[likeRow](b.db).Insert(ctx, &likeRow{Txt: v}); err != nil {
					t.Fatal(err)
				}
			}
			txt := query.Col[string]("txt")
			for _, needle := range []string{"[ab]", "[", "]", "[a-c]", "[^a]", "%", "_", "~", "^", `\`, "a", "~[", "[["} {
				for _, c := range []struct {
					name  string
					pred  query.Predicate
					match func(s, sub string) bool
				}{
					{"Contains", txt.Contains(needle), strings.Contains},
					{"HasPrefix", txt.HasPrefix(needle), strings.HasPrefix},
					{"HasSuffix", txt.HasSuffix(needle), strings.HasSuffix},
				} {
					var want []string
					for _, v := range values {
						if c.match(v, needle) {
							want = append(want, v)
						}
					}
					got, err := query.Pluck(ctx, query.Select[likeRow](b.db).Filter(c.pred).OrderBy(query.Asc(query.Col[int64]("id"))), txt)
					if err != nil || !slices.Equal(got, want) {
						t.Errorf("%s(%q) = %q, %v; want %q", c.name, needle, got, err, want)
					}
				}
			}
		})
	}
}
