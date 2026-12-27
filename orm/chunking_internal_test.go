package orm

import (
	"context"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// maxStatementArgs returns the largest bind-argument count among the recorded
// statements.
func maxStatementArgs(s *recordSession) int {
	n := 0
	for _, a := range s.args {
		n = max(n, len(a))
	}
	return n
}

// Keyed reads, eager loads and association writes split their IN lists so no
// statement binds more than sqlgen.MaxBindArgs values, whatever the key count.
func TestINListsAreChunkedUnderBindLimit(t *testing.T) {
	ctx := context.Background()
	const n = 2*sqlgen.MaxBindArgs + 50
	authors := make([]elAuthor, n)
	keys := make([]any, n)
	posts := make([]*elPost, n)
	for i := range authors {
		authors[i].ID = int64(i + 1)
		keys[i] = int64(i + 1)
		posts[i] = &elPost{ID: int64(i + 1)}
	}
	owner := &elAuthor{ID: 1}
	cases := []struct {
		name string
		run  func(*recordSession) error
	}{
		{"Load has-many", func(s *recordSession) error { return Load[elAuthor, elPost](ctx, s, authors, "Posts") }},
		{"Load polymorphic", func(s *recordSession) error { return Load[elAuthor, elToy](ctx, s, authors, "Toys") }},
		{"Load many-to-many", func(s *recordSession) error { return Load[elAuthor, elTag](ctx, s, authors, "Tags") }},
		{"LoadPath", func(s *recordSession) error { return LoadPath(ctx, s, authors, "Posts") }},
		{"GetMany", func(s *recordSession) error {
			_, err := NewRepo[elAuthor](s).GetMany(ctx, keys...)
			return err
		}},
		{"Association.Attach", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, owner, "Posts")
			if err != nil {
				return err
			}
			return a.Attach(ctx, posts...)
		}},
		{"Association.Detach", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, owner, "Posts")
			if err != nil {
				return err
			}
			return a.Detach(ctx, posts...)
		}},
	}
	for _, c := range cases {
		s := &recordSession{d: sqlgen.SQLite}
		if err := c.run(s); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := maxStatementArgs(s); got > sqlgen.MaxBindArgs {
			t.Errorf("%s: a statement binds %d values, want at most %d", c.name, got, sqlgen.MaxBindArgs)
		}
		if len(s.stmts) < 3 {
			t.Errorf("%s: %d statements for %d keys, want one per chunk", c.name, len(s.stmts), n)
		}
	}
}
