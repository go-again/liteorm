package changeset_test

import (
	"context"
	"fmt"
	"testing"

	liteorm "liteorm.org"
	"liteorm.org/dialect/sqlite/changeset"
	"liteorm.org/query"
)

// TestConflictTypesAndActions: each kind of conflict reaches the handler as its
// own ConflictType, and the action the handler returns decides the outcome.
func TestConflictTypesAndActions(t *testing.T) {
	ctx := context.Background()
	src := openUsers(t)
	for _, q := range []string{`INSERT INTO users (id, name) VALUES (1, 'a')`, `INSERT INTO users (id, name) VALUES (2, 'b')`} {
		if _, err := src.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// One change of each kind: an insert of id 3, an update of id 1, a delete of id 2.
	cs, err := changeset.Capture(ctx, src, nil, func(ctx context.Context, s liteorm.Session) error {
		for _, q := range []string{
			`INSERT INTO users (id, name) VALUES (3, 'c')`,
			`UPDATE users SET name = 'a2' WHERE id = 1`,
			`DELETE FROM users WHERE id = 2`,
		} {
			if _, err := s.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The destination already has id 3, has id 1 with other values, and lacks id 2.
	dst := openUsers(t)
	for _, q := range []string{`INSERT INTO users (id, name) VALUES (1, 'other')`, `INSERT INTO users (id, name) VALUES (3, 'z')`} {
		if _, err := dst.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[changeset.ConflictType]bool{}
	err = changeset.Apply(ctx, dst, cs, changeset.WithConflictHandler(func(ct changeset.ConflictType) changeset.ConflictAction {
		seen[ct] = true
		if ct == changeset.ConflictNotFound {
			return changeset.ActionOmit
		}
		return changeset.ActionReplace
	}))
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, ct := range []changeset.ConflictType{changeset.ConflictData, changeset.ConflictNotFound, changeset.ConflictRowExists} {
		if !seen[ct] {
			t.Errorf("handler never saw %v (saw %v)", ct, seen)
		}
	}
	for id, want := range map[int64]string{1: "a2", 3: "c"} {
		u, err := query.NewRepo[User](dst).Get(ctx, id)
		if err != nil || u.Name != want {
			t.Errorf("id %d = %+v, %v; want %q after ActionReplace", id, u, err, want)
		}
	}

	// ActionAbort, and an action outside the set, roll the whole apply back.
	for _, action := range []changeset.ConflictAction{changeset.ActionAbort, changeset.ConflictAction(9)} {
		dst := openUsers(t)
		if _, err := dst.ExecContext(ctx, `INSERT INTO users (id, name) VALUES (3, 'z')`); err != nil {
			t.Fatal(err)
		}
		err := changeset.Apply(ctx, dst, cs, changeset.WithConflictHandler(func(changeset.ConflictType) changeset.ConflictAction { return action }))
		if err == nil {
			t.Errorf("%v: apply succeeded, want an error", action)
		}
		if n := count(t, dst); n != 1 {
			t.Errorf("%v: destination has %d rows, want the 1 it started with", action, n)
		}
	}
}

func TestConflictStrings(t *testing.T) {
	for v, want := range map[fmt.Stringer]string{
		changeset.ConflictData:       "data",
		changeset.ConflictNotFound:   "not-found",
		changeset.ConflictRowExists:  "row-exists",
		changeset.ConflictConstraint: "constraint",
		changeset.ConflictForeignKey: "foreign-key",
		changeset.ConflictType(7):    "ConflictType(7)",
		changeset.ActionOmit:         "omit",
		changeset.ActionReplace:      "replace",
		changeset.ActionAbort:        "abort",
		changeset.ConflictAction(-1): "ConflictAction(-1)",
	} {
		if got := v.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", v, got, want)
		}
	}
}
