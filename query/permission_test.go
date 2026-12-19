package query

import (
	"context"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// permUser has fields reads never fill: an orm writeonly field, a gorm
// write-only field (->:false;<-) and a gorm field with no access at all
// (->:false).
type permUser struct {
	ID     int64
	Name   string
	Secret string `orm:"secret,writeonly"`
	Hash   string `gorm:"column:hash;->:false;<-"`
	Hidden string `gorm:"column:hidden;->:false"`
}

func (permUser) TableName() string { return "perm_users" }

var unreadableCols = []string{"secret", "hash", "hidden"}

// TestSelectOmitsUnreadableColumns: the SELECT list leaves out every field
// reads never fill, while filters, ordering and an explicit Pluck may still name
// them.
func TestSelectOmitsUnreadableColumns(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.Postgres}
	q, _, err := Select[permUser](fs).buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if want := `SELECT "perm_users"."id", "perm_users"."name" FROM "perm_users"`; q != want {
		t.Errorf("select list:\n got %s\nwant %s", q, want)
	}

	q, args, err := Select[permUser](fs).
		Filter(Col[string]("secret").Eq("s"), Col[string]("hash").Ne("h")).
		Order(Asc(Col[string]("hidden"))).buildSQL()
	if err != nil {
		t.Fatalf("filter on an unreadable column: %v", err)
	}
	if !strings.Contains(q, `WHERE "secret" = $1 AND "hash" <> $2 ORDER BY "hidden" ASC`) || len(args) != 2 {
		t.Errorf("filtered select: %s %v", q, args)
	}
	for _, c := range unreadableCols {
		if strings.Contains(q, `"perm_users"."`+c+`"`) {
			t.Errorf("select list carries unreadable %q: %s", c, q)
		}
	}

	if _, err := Pluck(ctx, Select[permUser](fs), Col[string]("secret")); err != nil {
		t.Fatalf("Pluck of an unreadable column: %v", err)
	}
	if got := fs.queries[len(fs.queries)-1]; got != `SELECT "secret" FROM "perm_users"` {
		t.Errorf("Pluck: %s", got)
	}

	q, _, err = Select[permUser](fs).From("recent").buildSQL()
	if err != nil {
		t.Fatal(err)
	}
	if want := `SELECT "recent"."id", "recent"."name" FROM "recent"`; q != want {
		t.Errorf("From:\n got %s\nwant %s", q, want)
	}
}

// TestReturningOmitsUnreadableColumns: UPDATE/DELETE ... RETURNING reads back
// the same columns a SELECT does.
func TestReturningOmitsUnreadableColumns(t *testing.T) {
	ctx := context.Background()
	fs := &fakeSession{d: sqlgen.Postgres}
	if _, err := Update[permUser](fs).Set("secret", "s").Where("id = ?", 1).Returning(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fs.queries[0]; !strings.HasSuffix(got, `RETURNING "id", "name"`) {
		t.Errorf("update returning: %s", got)
	}
	if _, err := Delete[permUser](fs).Where("id = ?", 1).Returning(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fs.queries[1]; !strings.HasSuffix(got, `RETURNING "id", "name"`) {
		t.Errorf("delete returning: %s", got)
	}
}
