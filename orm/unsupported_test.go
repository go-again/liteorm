package orm

import (
	"context"
	"errors"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// bareDialect is SQLite without any optional capability: only the methods of
// dialect.Dialect are promoted.
type bareDialect struct{ dialect.Dialect }

// noRunQuerier fails the test if a statement reaches it: every call below must
// be refused before any SQL runs.
type noRunQuerier struct{ t *testing.T }

func (q noRunQuerier) QueryContext(context.Context, string, ...any) (liteorm.Rows, error) {
	q.t.Fatal("a statement ran")
	return nil, nil
}

func (q noRunQuerier) ExecContext(context.Context, string, ...any) (liteorm.Result, error) {
	q.t.Fatal("a statement ran")
	return nil, nil
}

// TestUnsupportedCapabilityErrors: an operation the dialect lacks the
// capability or the feature for fails with an error that names the dialect and
// matches liteorm.ErrUnsupported.
func TestUnsupportedCapabilityErrors(t *testing.T) {
	ctx := context.Background()
	sess := liteorm.New(noRunQuerier{t}, bareDialect{sqlgen.SQLite})
	_, tablesErr := IntrospectTables(ctx, sess)
	_, colsErr := IntrospectColumns(ctx, sess, "t")
	_, ixErr := IntrospectIndexes(ctx, sess, "t")
	_, ixDefErr := IntrospectIndexDefinitions(ctx, sess, "t")
	s, err := SchemaOf[ixSoftDelete]()
	if err != nil {
		t.Fatal(err)
	}
	_, adoptErr := planAdoptions(ctx, sess, []adoptTarget{{s: s, extra: []string{"old_ix_soft"}}})
	spec := indexSpec{Name: "ux", Table: "t", Columns: []string{"email"}, Unique: true, Where: `"deleted_at" IS NULL`}
	noIndexFeat := sqlgen.SQLite.Features() &^ (dialect.FeatPartialIndex | dialect.FeatFunctionalIndex)
	_, neitherErr := createIndexSQL(featureDialect{sqlgen.SQLite, noIndexFeat}, spec)
	spec.Where = `"email" <> ''`
	_, noPartialErr := createIndexSQL(featureDialect{sqlgen.SQLite, noIndexFeat | dialect.FeatFunctionalIndex}, spec)
	for _, tc := range []struct {
		name string
		err  error
		msg  string
	}{
		{"IntrospectTables", tablesErr, `orm: dialect "sqlite" does not support table listing`},
		{"IntrospectColumns", colsErr, `orm: dialect "sqlite" does not support introspection`},
		{"IntrospectIndexes", ixErr, `orm: dialect "sqlite" does not support index introspection`},
		{"IntrospectIndexDefinitions", ixDefErr, `orm: dialect "sqlite" does not support index definition introspection`},
		{"adopt", adoptErr, `orm: cannot adopt previous tables: dialect "sqlite" cannot list tables`},
		{"index predicate", neitherErr, `orm: index "ux" on "t" has predicate "\"deleted_at\" IS NULL", but this sqlite server has neither partial nor functional indexes`},
		{"partial index", noPartialErr, `orm: index "ux" on "t" has predicate "\"email\" <> ''", but sqlite has no partial indexes`},
	} {
		if tc.err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		if !errors.Is(tc.err, liteorm.ErrUnsupported) {
			t.Errorf("%s: %v does not match liteorm.ErrUnsupported", tc.name, tc.err)
		}
		if tc.err.Error() != tc.msg {
			t.Errorf("%s: message = %q, want %q", tc.name, tc.err, tc.msg)
		}
	}
}
