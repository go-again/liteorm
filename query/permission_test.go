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
		OrderBy(Asc(Col[string]("hidden"))).buildSQL()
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
	if _, err := Update[permUser](fs).Set(Col[string]("secret").To("s")).Where("id = ?", 1).Returning(ctx); err != nil {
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

// permDoc has a readonly field, a create-only field and an update-only field.
type permDoc struct {
	ID      int64
	Title   string
	Views   int    `orm:"views,readonly"`
	Born    string `gorm:"column:born;<-:create"`
	Touched string `gorm:"column:touched;<-:update"`
}

func (permDoc) TableName() string { return "perm_docs" }

// TestRepoWritesHonorPermissions: Insert and InsertMany write only the
// creatable columns, Update sets only the updatable ones, and an upsert whose
// only non-conflict column is create-only has nothing to update.
func TestRepoWritesHonorPermissions(t *testing.T) {
	ctx := context.Background()
	v := &permDoc{ID: 1, Title: "t", Views: 9, Born: "b", Touched: "u"}
	cases := []struct {
		name string
		run  func(r *Repo[permDoc]) error
		want string
	}{
		{"Insert", func(r *Repo[permDoc]) error { return r.Insert(ctx, v) },
			`INSERT INTO "perm_docs" ("id", "title", "born") VALUES (?, ?, ?)`},
		{"InsertMany", func(r *Repo[permDoc]) error { return r.InsertMany(ctx, []permDoc{*v, *v}) },
			`INSERT INTO "perm_docs" ("id", "title", "born") VALUES (?, ?, ?), (?, ?, ?)`},
		{"Update", func(r *Repo[permDoc]) error { return r.Update(ctx, v) },
			`UPDATE "perm_docs" SET "title" = ?, "touched" = ? WHERE "id" = ?`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := &fakeSession{d: sqlgen.SQLite, affected: 1}
			if err := c.run(NewRepo[permDoc](fs)); err != nil {
				t.Fatal(err)
			}
			if got := fs.queries[0]; !strings.HasPrefix(got, c.want) {
				t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
			}
		})
	}
	fs := &fakeSession{d: sqlgen.SQLite}
	if err := NewRepo[permDoc](fs).Upsert(ctx, v, OnConflict("title")); err == nil {
		t.Errorf("upsert with nothing updatable: want an error, ran %v", fs.queries)
	}
}

// TestRepoUpsertUpdatesOnlyUpdatableColumns: an upsert inserts the creatable
// columns and, by default, updates those of them that are updatable; an
// explicit update column the permissions exclude is an error.
func TestRepoUpsertUpdatesOnlyUpdatableColumns(t *testing.T) {
	ctx := context.Background()
	type permRow struct {
		ID    int64
		Slug  string
		Title string
		Views int    `orm:"views,readonly"`
		Born  string `gorm:"column:born;<-:create"`
		Edit  string `gorm:"column:edit;<-:update"`
	}
	v := &permRow{Slug: "s", Title: "t", Views: 9, Born: "b", Edit: "e"}
	fs := &fakeSession{d: sqlgen.SQLite}
	if err := NewRepo[permRow](fs).Upsert(ctx, v, OnConflict("slug")); err != nil {
		t.Fatal(err)
	}
	want := `INSERT INTO "perm_row" ("slug", "title", "born") VALUES (?, ?, ?) ON CONFLICT ("slug") DO UPDATE SET "title" = EXCLUDED."title" RETURNING "id", "views"`
	if got := fs.queries[0]; got != want {
		t.Errorf("upsert:\n got %s\nwant %s", got, want)
	}
	for _, col := range []string{"views", "born", "edit"} {
		err := NewRepo[permRow](fs).Upsert(ctx, v, OnConflict("slug").DoUpdate("title", col))
		if err == nil {
			t.Errorf("DoUpdate(%q): want an error, ran %s", col, fs.queries[len(fs.queries)-1])
		}
	}
}

// TestUpdateRefusesColumnsUpdatesDontWrite: an assignment to a primary key, or to a field
// whose permissions exclude updates, is an error before any SQL, unless the column is
// unvalidated.
func TestUpdateRefusesColumnsUpdatesDontWrite(t *testing.T) {
	ctx := context.Background()
	type member struct {
		Org  string `orm:"org,pk"`
		Name string `orm:"name,pk"`
		Role string
	}
	fs := &fakeSession{d: sqlgen.Postgres}
	docs := func(a Assignment) error {
		_, err := Update[permDoc](fs).Set(Col[string]("title").To("t"), a).Where("id = ?", 1).Exec(ctx)
		return err
	}
	members := func(a Assignment) error {
		_, err := Update[member](fs).Set(a).Where("org = ?", "x").Exec(ctx)
		return err
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"key":           {docs(Col[int64]("id").To(2)), `column "id": it is a primary key`},
		"key Inc":       {docs(Col[int64]("id").Inc(1)), `column "id": it is a primary key`},
		"composite key": {members(Col[string]("name").To("n")), `column "name": it is a primary key`},
		"readonly":      {docs(Col[int]("views").ToRaw("views + 1")), `column "views": its field is not updatable`},
		"create-only":   {docs(Col[string]("born").To("b")), `column "born": its field is not updatable`},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, c.err, c.want)
		}
	}
	if len(fs.queries) > 0 {
		t.Fatalf("ran %q", fs.queries)
	}
	for _, err := range []error{
		docs(Col[string]("touched").To("u")),
		docs(Col[int]("views").Unvalidated().To(3)),
		members(Col[string]("name").Unvalidated().To("n")),
		members(Col[string]("role").To("admin")),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}
