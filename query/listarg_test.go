package query

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// TestRawFragmentLists: every method and function that takes a raw fragment
// writes out a list bound after an IN, and leaves one bound elsewhere.
func TestRawFragmentLists(t *testing.T) {
	ctx := context.Background()
	const frag = "x IN ? AND y = ANY(?)"
	ids, tags := []int{1, 2}, []string{"a", "b"}
	name := Col[string]("name")
	for place, run := range map[string]func(s *fakeSession){
		"Where":     func(s *fakeSession) { _, _ = Select[tuser](s).Where(frag, ids, tags).All(ctx) },
		"Having":    func(s *fakeSession) { _, _ = Select[tuser](s).Having(frag, ids, tags).All(ctx) },
		"Join":      func(s *fakeSession) { _, _ = Select[tuser](s).Join("JOIN u ON "+frag, ids, tags).All(ctx) },
		"InnerJoin": func(s *fakeSession) { _, _ = Select[tuser](s).InnerJoin("u", frag, ids, tags).All(ctx) },
		"LeftJoin":  func(s *fakeSession) { _, _ = Select[tuser](s).LeftJoin("u", frag, ids, tags).All(ctx) },
		"RightJoin": func(s *fakeSession) { _, _ = Select[tuser](s).RightJoin("u", frag, ids, tags).All(ctx) },
		"FullJoin":  func(s *fakeSession) { _, _ = Select[tuser](s).FullJoin("u", frag, ids, tags).All(ctx) },
		"JoinSubquery": func(s *fakeSession) {
			_, _ = Select[tuser](s).JoinSubquery(InnerJoin, "u", Select[tuser](s), frag, ids, tags).All(ctx)
		},
		"JoinLateral": func(s *fakeSession) {
			_, _ = Select[tuser](s).JoinLateral(LeftJoin, "u", Select[tuser](s), frag, ids, tags).All(ctx)
		},
		"a subquery": func(s *fakeSession) {
			_, _ = Select[tuser](s).Filter(Exists(Select[tuser](s).Where(frag, ids, tags))).All(ctx)
		},
		"PluckRaw": func(s *fakeSession) { _, _ = PluckRaw[tuser, bool](ctx, Select[tuser](s), frag, ids, tags) },
		"PluckRawFirst": func(s *fakeSession) {
			_, _ = PluckRawFirst[tuser, bool](ctx, Select[tuser](s), frag, ids, tags)
		},
		"UpdateBuilder.Where": func(s *fakeSession) {
			_, _ = Update[tuser](s).Set(name.ToRaw("name")).Where(frag, ids, tags).Exec(ctx)
		},
		"UpdateBuilder.From": func(s *fakeSession) {
			_, _ = Update[tuser](s).Set(name.ToRaw("name")).From("(SELECT 1 WHERE "+frag+") AS u", ids, tags).Where("1 = 1").Exec(ctx)
		},
		"ToRaw": func(s *fakeSession) {
			_, _ = Update[tuser](s).Set(name.ToRaw(frag, ids, tags)).Where("1 = 1").Exec(ctx)
		},
		"DeleteBuilder.Where": func(s *fakeSession) { _, _ = Delete[tuser](s).Where(frag, ids, tags).Exec(ctx) },
		"RawWithMarkers":      func(s *fakeSession) { _, _ = RawWithMarkers[tuser](ctx, s, "SELECT * FROM u WHERE "+frag, ids, tags) },
		"ExecWithMarkers":     func(s *fakeSession) { _, _ = ExecWithMarkers(ctx, s, "DELETE FROM u WHERE "+frag, ids, tags) },
	} {
		s := &fakeSession{d: sqlgen.Postgres}
		run(s)
		if len(s.queries) != 1 {
			t.Errorf("%s: ran %q", place, s.queries)
			continue
		}
		if want := "x IN ($1, $2) AND y = ANY($3)"; !strings.Contains(s.queries[0], want) || !reflect.DeepEqual(s.args[0], []any{1, 2, tags}) {
			t.Errorf("%s:\n got %s %v\nwant %s", place, s.queries[0], s.args[0], want)
		}
	}
	// A typed predicate binds its values as they are: one that is a list is the
	// value of an array column.
	s := &fakeSession{d: sqlgen.Postgres}
	if _, err := Select[tuser](s).Filter(Col[[]string]("tags").Unvalidated().In(tags)).All(ctx); err != nil || !reflect.DeepEqual(s.args[0], []any{tags}) {
		t.Errorf("a typed In: %v, %v", s.args, err)
	}
}
