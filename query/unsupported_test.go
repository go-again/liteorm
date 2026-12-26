package query

import (
	"errors"
	"reflect"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect"
	"liteorm.org/internal/scan"
	"liteorm.org/internal/sqlgen"
)

// TestUnsupportedFeatureErrors: a statement needing a SQL feature the dialect
// lacks fails with an error that names the dialect and the feature and matches
// liteorm.ErrUnsupported.
func TestUnsupportedFeatureErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		msg  string
	}{
		{"returning", checkReturning(sqlgen.MySQL), "query: RETURNING is not supported by the mysql dialect"},
		{"clause", gateFeatures(dialect.FeatDistinctOn, sqlgen.SQLite), "query: DISTINCT ON is not supported by the sqlite dialect"},
		{"predicate", checkPred(reflect.TypeFor[tuser](), Predicate{feat: dialect.FeatArray, render: And().render}, scan.FieldsOfType(reflect.TypeFor[tuser]()), sqlgen.SQLite), "query: predicate requires a SQL feature the sqlite dialect does not support"},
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
