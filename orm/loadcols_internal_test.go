package orm

import (
	"context"
	"database/sql"
	"testing"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

type elAuthor struct {
	ID    int64
	Name  string
	Posts []elPost  `orm:"fk:author_id"`
	Bio   *elBio    `orm:"fk:author_id"`
	Toys  []elToy   `orm:"polymorphic:Owner"`
	Tags  []elTag   `orm:"many2many:el_author_tags"`
	Notes []elNoted `orm:"fk:author_id"`
}

func (elAuthor) TableName() string { return "el_authors" }

type elPost struct {
	ID       int64
	AuthorID int64  `orm:"author_id"`
	Title    string `orm:"title"`
	Draft    string `orm:"draft,writeonly"`
}

func (elPost) TableName() string { return "el_posts" }

type elBio struct {
	ID       int64
	AuthorID int64  `orm:"author_id"`
	Text     string `orm:"text"`
	Private  string `orm:"private,writeonly"`
}

func (elBio) TableName() string { return "el_bios" }

type elToy struct {
	ID        int64
	OwnerID   int64  `orm:"owner_id"`
	OwnerType string `orm:"owner_type"`
	Label     string `orm:"label,writeonly"`
}

func (elToy) TableName() string { return "el_toys" }

type elTag struct {
	ID    int64
	Name  string `orm:"name"`
	Token string `orm:"token,writeonly"`
}

func (elTag) TableName() string { return "el_tags" }

// elNoted is soft-deleted, so its load also carries the scope predicate.
type elNoted struct {
	ID        int64
	AuthorID  int64        `orm:"author_id"`
	Body      string       `orm:"body"`
	DeletedAt sql.NullTime `orm:"deleted_at,soft_delete"`
}

func (elNoted) TableName() string { return "el_noted" }

type elComment struct {
	ID     int64
	PostID int64   `orm:"post_id"`
	Post   *elPost `orm:"fk:post_id"`
}

func (elComment) TableName() string { return "el_comments" }

// An eager load selects the columns a read of the target fills, as Repo reads
// do: a write-only field is left out, and so is any column of the table the
// model does not map.
func TestLoadSelectsReadColumns(t *testing.T) {
	ctx := context.Background()
	authors := []elAuthor{{ID: 1}, {ID: 2}}
	cases := []struct {
		d    dialect.Dialect
		load func(sess *recordSession) error
		want string
	}{
		{sqlgen.SQLite, func(s *recordSession) error { return Load[elAuthor, elPost](ctx, s, authors, "Posts") },
			`SELECT "el_posts"."id", "el_posts"."author_id", "el_posts"."title" FROM "el_posts" WHERE "author_id" IN (?, ?)`},
		{sqlgen.SQLite, func(s *recordSession) error { return Load[elAuthor, elBio](ctx, s, authors, "Bio") },
			`SELECT "el_bios"."id", "el_bios"."author_id", "el_bios"."text" FROM "el_bios" WHERE "author_id" IN (?, ?)`},
		{sqlgen.SQLite, func(s *recordSession) error { return Load[elAuthor, elToy](ctx, s, authors, "Toys") },
			`SELECT "el_toys"."id", "el_toys"."owner_id", "el_toys"."owner_type" FROM "el_toys" WHERE "owner_id" IN (?, ?) AND "owner_type" = ?`},
		{sqlgen.SQLite, func(s *recordSession) error { return Load[elAuthor, elNoted](ctx, s, authors, "Notes") },
			`SELECT "el_noted"."id", "el_noted"."author_id", "el_noted"."body", "el_noted"."deleted_at" FROM "el_noted" WHERE "author_id" IN (?, ?) AND "deleted_at" IS NULL`},
		{sqlgen.SQLite, func(s *recordSession) error {
			return Load[elComment, elPost](ctx, s, []elComment{{ID: 1, PostID: 7}}, "Post")
		}, `SELECT "el_posts"."id", "el_posts"."author_id", "el_posts"."title" FROM "el_posts" WHERE "id" IN (?)`},
		{sqlgen.SQLite, func(s *recordSession) error { return Load[elAuthor, elTag](ctx, s, authors, "Tags") },
			`SELECT "j"."el_author_id" AS "__k", "el_tags"."id", "el_tags"."name" FROM "el_tags" JOIN "el_author_tags" AS "j" ON "j"."el_tag_id" = "el_tags"."id" WHERE "j"."el_author_id" IN (?, ?)`},
		{sqlgen.MSSQL, func(s *recordSession) error { return Load[elAuthor, elTag](ctx, s, authors, "Tags") },
			`SELECT [j].[el_author_id] AS [__k], [el_tags].[id], [el_tags].[name] FROM [el_tags] JOIN [el_author_tags] AS [j] ON [j].[el_tag_id] = [el_tags].[id] WHERE [j].[el_author_id] IN (@p1, @p2)`},
		{sqlgen.Postgres, func(s *recordSession) error { return Load[elAuthor, elPost](ctx, s, authors, "Posts") },
			`SELECT "el_posts"."id", "el_posts"."author_id", "el_posts"."title" FROM "el_posts" WHERE "author_id" IN ($1, $2)`},
	}
	for _, c := range cases {
		sess := &recordSession{d: c.d}
		if err := c.load(sess); err != nil {
			t.Errorf("%s load: %v", c.d.Name(), err)
			continue
		}
		if len(sess.stmts) != 1 || sess.stmts[0] != c.want {
			t.Errorf("%s load:\n got %q\nwant %q", c.d.Name(), sess.stmts, c.want)
		}
	}
}

// LoadPath selects the read columns at every segment.
func TestLoadPathSelectsReadColumns(t *testing.T) {
	sess := &recordSession{d: sqlgen.SQLite}
	if err := LoadPath(context.Background(), sess, []elComment{{ID: 1, PostID: 7}}, "Post"); err != nil {
		t.Fatal(err)
	}
	want := `SELECT "el_posts"."id", "el_posts"."author_id", "el_posts"."title" FROM "el_posts" WHERE "id" IN (?)`
	if len(sess.stmts) != 1 || sess.stmts[0] != want {
		t.Errorf("got %q\nwant %q", sess.stmts, want)
	}
}
