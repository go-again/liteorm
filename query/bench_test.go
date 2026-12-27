package query

import (
	"context"
	"fmt"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/internal/sqlgen"
)

// BenchmarkSelectConstruct isolates Select[T] construction, which rebuilds the
// table-qualified column list (columnsOf) on every call.
func BenchmarkSelectConstruct(b *testing.B) {
	sess := mockSession{d: sqlgen.SQLite}
	b.ReportAllocs()
	for b.Loop() {
		_ = Select[tuser](sess)
	}
}

// BenchmarkSelectBuild isolates the full build path: a raw and a typed predicate,
// an order and a limit.
func BenchmarkSelectBuild(b *testing.B) {
	sess := mockSession{d: sqlgen.SQLite}
	b.ReportAllocs()
	for b.Loop() {
		_, _, err := Select[tuser](sess).
			Where("age > ?", 18).
			Filter(Col[string]("name").Eq("x")).
			OrderBy(RawOrderTerm("id DESC")).
			Limit(10).
			buildSQL()
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkUpdateBuild covers the write-side build: one assignment, one predicate.
func BenchmarkUpdateBuild(b *testing.B) {
	sess := mockSession{d: sqlgen.SQLite}
	b.ReportAllocs()
	for b.Loop() {
		up, err := Update[tuser](sess).
			Set(Col[string]("name").To("x")).
			Filter(Col[int64]("id").Eq(1)).
			resolved()
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := up.Build(sqlgen.SQLite); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSelectBuildFilters adds predicates only, so it shows what each one
// costs to check, encode and render.
func BenchmarkSelectBuildFilters(b *testing.B) {
	sess := mockSession{d: sqlgen.SQLite}
	b.ReportAllocs()
	for b.Loop() {
		_, _, err := Select[tuser](sess).
			Filter(
				Col[int64]("id").Gt(1),
				Col[string]("name").Eq("x"),
				Col[string]("name").Like("x%"),
				Col[int]("age").In(1, 2, 3, 4),
				Or(Col[string]("email").Eq("a"), Col[string]("email").Eq("b")),
			).
			buildSQL()
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkUpdateBuildAssignments assigns every kind of value an UPDATE sets.
func BenchmarkUpdateBuildAssignments(b *testing.B) {
	sess := mockSession{d: sqlgen.SQLite}
	b.ReportAllocs()
	for b.Loop() {
		up, err := Update[tuser](sess).
			Set(Col[string]("name").To("x"), Col[string]("email").ToRaw("lower(email)"), Col[int]("age").Inc(1)).
			Filter(Col[int64]("id").Eq(1)).
			resolved()
		if err != nil {
			b.Fatal(err)
		}
		if _, _, err := up.Build(sqlgen.SQLite); err != nil {
			b.Fatal(err)
		}
	}
}

// bulkSession is a session whose bulk copy encodes every row and drops it.
type bulkSession struct{ mockSession }

func (s bulkSession) Querier() liteorm.Querier { return s }

func (bulkSession) CopyFrom(_ context.Context, _ string, _ []string, src liteorm.RowSource) (int64, error) {
	n := int64(0)
	for ; src.Next(); n++ {
		if _, err := src.Values(); err != nil {
			return n, err
		}
	}
	return n, src.Err()
}

type benchPlain struct {
	ID     int64
	Name   string
	Role   string
	Active bool
	Score  int64
}

// benchDefaults is benchPlain with a key that is written when it is set, and defaults.
type benchDefaults struct {
	ID     int64 `orm:"id,omitzero"`
	Name   string
	Role   string `orm:"role,default:member,omitzero"`
	Active bool   `orm:"active,default:true,omitzero"`
	Score  int64  `orm:"score,default:(next_score()),omitzero"`
}

// BenchmarkInsertMany covers the Go side of a bulk insert: by the backend's bulk copy, for
// a model without defaults and for one whose rows leave the same columns out.
func BenchmarkInsertMany(b *testing.B) {
	sess := bulkSession{mockSession{d: sqlgen.Postgres}}
	for _, n := range []int{1, 10_000} {
		b.Run(fmt.Sprintf("plain/%d", n), func(b *testing.B) {
			benchInsertMany(b, sess, make([]benchPlain, n))
		})
		b.Run(fmt.Sprintf("defaults/%d", n), func(b *testing.B) {
			vs := make([]benchDefaults, n)
			for i := range vs {
				vs[i].Name = "x"
			}
			benchInsertMany(b, sess, vs)
		})
	}
}

func benchInsertMany[T any](b *testing.B, sess liteorm.Session, vs []T) {
	repo := NewRepo[T](sess)
	b.ReportAllocs()
	for b.Loop() {
		if err := repo.InsertMany(b.Context(), vs); err != nil {
			b.Fatal(err)
		}
	}
}
