package scan

import (
	"reflect"
	"sync/atomic"
)

// LiveRowsConflictFunc reports the soft-delete column of model t when cols are
// exactly the columns of one of t's live-rows-only unique indexes (a unique
// index of a soft-delete model, which constrains only the rows not deleted),
// and "" otherwise.
type LiveRowsConflictFunc func(t reflect.Type, cols []string) string

// liveRowsConflict is the resolver the orm front-end installs: index
// declarations and soft delete are orm concepts, while both front-ends' upserts
// need the answer to target such an index.
var liveRowsConflict atomic.Pointer[LiveRowsConflictFunc]

// SetLiveRowsConflict installs the resolver LiveRowsConflictColumn consults.
func SetLiveRowsConflict(f LiveRowsConflictFunc) { liveRowsConflict.Store(&f) }

// LiveRowsConflictColumn returns the soft-delete column that limits an upsert
// conflict target on cols of model t (see LiveRowsConflictFunc), or "" when
// cols match no live-rows-only unique index or no resolver is installed.
func LiveRowsConflictColumn(t reflect.Type, cols []string) string {
	f := liveRowsConflict.Load()
	if f == nil || len(cols) == 0 {
		return ""
	}
	return (*f)(t, cols)
}
