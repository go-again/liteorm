package query

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
	"liteorm.org/internal/typedarg"
)

type roleEvent struct {
	ID   int64        `orm:"id,pk,noauto"`
	Slot time.Time    `orm:"slot"`
	At   time.Time    `orm:"at"`
	Gone sql.NullTime `orm:"gone"`
}

func (roleEvent) TableName() string { return "role_events" }

// TestArgumentRoles: on a dialect whose backend binds by it, every time a builder
// binds carries the role of its place: written where the statement stores it,
// compared everywhere else. Each case binds stored only where it is stored.
func TestArgumentRoles(t *testing.T) {
	ctx := context.Background()
	stored := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	read := stored.AddDate(1, 0, 0)
	null := func(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: true} }
	at, gone := Col[time.Time]("at"), Col[sql.NullTime]("gone")
	sub := func(s *fakeSession) *SelectBuilder[roleEvent] {
		return Select[roleEvent](s).Project("id").Filter(at.Lt(read)).Where("slot > ?", &read)
	}
	row := func() *roleEvent { return &roleEvent{ID: 1, Slot: stored, At: stored, Gone: null(stored)} }

	for name, c := range map[string]struct {
		run         func(s *fakeSession) error
		reads, puts int // how many times the statement binds of each
	}{
		"filters": {func(s *fakeSession) error {
			_, err := Select[roleEvent](s).Filter(
				at.Eq(read), at.In(read, read), at.NotIn(read), Or(at.Gt(read), Not(gone.Le(null(read)))),
				at.Of("other").Eq(read), Col[time.Time]("rowstamp").Unvalidated().Ge(read), OperatorPredicate(at, "!<", read, 0),
				Col[int64]("id").InQuery(sub(s)), Exists(sub(s)),
			).Where("at BETWEEN ? AND ?", read, null(read)).All(ctx)
			return err
		}, 15, 0},
		"joins": {func(s *fakeSession) error {
			_, err := Select[roleEvent](s).Join("JOIN a ON a.at = ?", read).LeftJoin("b", "b.at = ?", read).
				JoinSub(InnerJoin, "c", sub(s), "c.at < ?", read).All(ctx)
			return err
		}, 5, 0},
		"having": {func(s *fakeSession) error {
			_, err := Select[roleEvent](s).Project("id").GroupBy(Name("id")).Having("MAX(at) > ?", read).Count(ctx)
			return err
		}, 1, 0},
		"select list": {func(s *fakeSession) error {
			_, err := PluckExpr[roleEvent, int64](ctx, Select[roleEvent](s), "DATEDIFF(day, at, ?)", read)
			return err
		}, 1, 0},
		"projected subqueries": {func(s *fakeSession) error {
			_, err := Into[roleEvent, roleEvent](ctx, Select[roleEvent](s), ScalarSubquery("n", sub(s)), ExistsSubquery("e", sub(s)))
			return err
		}, 4, 0},
		"derived tables": {func(s *fakeSession) error {
			_, err := FromSubquery[roleEvent](s, "d", sub(s)).WithCTE("w", sub(s)).UnionAll(Select[roleEvent](s).Filter(at.Eq(read))).All(ctx)
			return err
		}, 5, 0},
		"iterate": {func(s *fakeSession) error {
			for _, err := range Select[roleEvent](s).Filter(at.Eq(read)).Iter(ctx) {
				return err
			}
			return nil
		}, 1, 0},
		"update": {func(s *fakeSession) error {
			_, err := Update[roleEvent](s).Set(at.To(stored), gone.To(null(stored)), at.ToExpr("COALESCE(at, ?)", stored)).
				From("(VALUES (?)) AS v(at)", read).Filter(at.Lt(read)).Where("slot = ?", read).Exec(ctx)
			return err
		}, 3, 3},
		"update returning": {func(s *fakeSession) error {
			_, err := Update[roleEvent](s).Set(at.To(stored)).Filter(at.Lt(read)).Returning(ctx)
			return err
		}, 1, 1},
		"delete": {func(s *fakeSession) error {
			_, err := Delete[roleEvent](s).Filter(at.Lt(read)).Where("slot = ?", read).Returning(ctx)
			return err
		}, 2, 0},
		"insert": {func(s *fakeSession) error { return NewRepo[roleEvent](s).Insert(ctx, row()) }, 0, 3},
		"insert many": {func(s *fakeSession) error {
			return NewRepo[roleEvent](s).InsertMany(ctx, []roleEvent{*row(), *row()})
		}, 0, 6},
		"upsert":     {func(s *fakeSession) error { return NewRepo[roleEvent](s).Upsert(ctx, row(), OnConflict("id")) }, 0, 3},
		"repo write": {func(s *fakeSession) error { return NewRepo[roleEvent](s).Update(ctx, row()) }, 0, 3},
		// The MERGE matches on the slot before it stores it.
		"upsert by a time": {func(s *fakeSession) error {
			r := row()
			r.Slot = read
			return NewRepo[roleEvent](s).Upsert(ctx, r, OnConflict("slot"))
		}, 1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := &fakeSession{d: sqlgen.MSSQL, affected: 1}
			if err := c.run(s); err != nil {
				t.Fatal(err)
			}
			reads, puts := 0, 0
			for i, a := range s.args[0] {
				if _, ok := a.(int64); ok {
					continue // the key
				}
				m, ok := a.(typedarg.Arg)
				if !ok {
					t.Errorf("argument %d of %s is unmarked: %#v", i+1, s.queries[0], a)
					continue
				}
				v, err := m.Value()
				want := typedarg.Compared
				if v == any(stored) {
					want = typedarg.Written
					puts++
				} else {
					reads++
				}
				if err != nil || m.Role != want {
					t.Errorf("argument %d of %s is %v, %v; want %v", i+1, s.queries[0], m.Role, err, want)
				}
			}
			if reads != c.reads || puts != c.puts {
				t.Errorf("%s binds %d compared and %d written times, want %d and %d", s.queries[0], reads, puts, c.reads, c.puts)
			}
		})
	}
}
