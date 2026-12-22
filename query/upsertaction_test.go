package query

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

type upsertActionRow struct {
	ID    int64
	Slug  string
	Title string
}

// TestUpsertActionPrintsToken: an UpsertAction formats as its token.
func TestUpsertActionPrintsToken(t *testing.T) {
	if got := fmt.Sprint(UpsertDoUpdate, " ", UpsertDoNothing); got != "do-update do-nothing" {
		t.Errorf("UpsertDoUpdate, UpsertDoNothing print as %q", got)
	}
}

// TestOnConflictSpecAction: OnConflict defaults to UpsertDoUpdate, DoNothing
// sets UpsertDoNothing and clears any update columns, and DoUpdate keeps the
// update action.
func TestOnConflictSpecAction(t *testing.T) {
	if a := OnConflict("slug").Action; a != UpsertDoUpdate {
		t.Errorf("OnConflict action = %d, want UpsertDoUpdate", a)
	}
	if a := OnConflict("slug").DoUpdate("title").Action; a != UpsertDoUpdate {
		t.Errorf("DoUpdate action = %d, want UpsertDoUpdate", a)
	}
	oc := OnConflict("slug").DoUpdate("title").DoNothing()
	if oc.Action != UpsertDoNothing || len(oc.Update) != 0 {
		t.Errorf("DoUpdate then DoNothing = %+v, want UpsertDoNothing with no update columns", oc)
	}
}

// TestRepoUpsertDoNothingSQL: DoNothing renders ON CONFLICT DO NOTHING.
func TestRepoUpsertDoNothingSQL(t *testing.T) {
	fs := &fakeSession{d: sqlgen.SQLite}
	v := &upsertActionRow{Slug: "s", Title: "t"}
	if err := NewRepo[upsertActionRow](fs).Upsert(context.Background(), v, OnConflict("slug").DoNothing()); err != nil {
		t.Fatal(err)
	}
	want := `INSERT INTO "upsert_action_row" ("slug", "title") VALUES (?, ?) ON CONFLICT ("slug") DO NOTHING RETURNING "id"`
	if got := fs.queries[0]; got != want {
		t.Errorf("upsert:\n got %s\nwant %s", got, want)
	}
}

// TestRepoUpsertDoNothingWithUpdateColumns: a hand-built spec that both
// ignores the conflict and names update columns is an error, and nothing runs.
func TestRepoUpsertDoNothingWithUpdateColumns(t *testing.T) {
	fs := &fakeSession{d: sqlgen.SQLite}
	v := &upsertActionRow{Slug: "s", Title: "t"}
	oc := OnConflictSpec{Columns: []string{"slug"}, Update: []string{"title"}, Action: UpsertDoNothing}
	err := NewRepo[upsertActionRow](fs).Upsert(context.Background(), v, oc)
	if err == nil || !strings.Contains(err.Error(), "DO NOTHING") {
		t.Errorf("err = %v, want a DO NOTHING with update columns error", err)
	}
	if len(fs.queries) != 0 {
		t.Errorf("statements ran: %q", fs.queries)
	}
}
