package orm

import (
	"fmt"

	"liteorm.org/internal/capture"
	"liteorm.org/query"
)

// checkUpsertView refuses an upsert under oc through a view with conditions when it can
// update a row: the statement goes by the conflict columns alone, so the row could be one
// outside the view. verb names the caller in the error.
func (r *repoCore) checkUpsertView(verb string, oc query.OnConflictSpec) error {
	if oc.Action == query.UpsertDoNothing || len(r.readScopes) == 0 {
		return nil
	}
	q := newSelect(r.sess, r.model)
	for _, sc := range r.readScopes {
		q = sc.fn(q)
	}
	switch on, err := capture.Filtered(q, r.model); {
	case err != nil:
		return err
	case on:
		return fmt.Errorf("orm: %s on %s could update a row outside the conditions of its view: use Save, or Create and Update, on the view, or %s on a Repo without conditions", verb, r.model, verb)
	}
	return nil
}
