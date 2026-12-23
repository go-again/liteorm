package query

import (
	"testing"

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
			OrderBy(OrderExpr("id DESC")).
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
			Set(Col[string]("name").To("x"), Col[string]("email").ToExpr("lower(email)"), Col[int]("age").Inc(1)).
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
