package orm

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/dialect"
	"liteorm.org/internal/sqlgen"
)

// noPanic runs f and turns a panic into a test failure naming op.
func noPanic(t *testing.T, op string, f func() error) error {
	t.Helper()
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("%s panicked: %v", op, p)
			}
		}()
		err = f()
	}()
	return err
}

// Unlinking and counting with a nil owner or a nil target is an error, as
// linking is, and nothing is written.
func TestAssociationNilOwnerOrTarget(t *testing.T) {
	ctx := context.Background()
	owner := &elAuthor{ID: 1}
	cases := []struct {
		name string
		want string
		run  func(*recordSession) error
	}{
		{"Detach nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			return Detach[elAuthor, elTag](ctx, s, nil, "Tags", &elTag{ID: 1})
		}},
		{"Detach nil target", "target 1 is a nil *orm.elTag", func(s *recordSession) error {
			return Detach(ctx, s, owner, "Tags", &elTag{ID: 1}, nil)
		}},
		{"Delete nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, nil, "Posts")
			if err != nil {
				return err
			}
			return a.Detach(ctx, &elPost{ID: 1})
		}},
		{"Detach nothing from nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, nil, "Posts")
			if err != nil {
				return err
			}
			return a.Detach(ctx)
		}},
		{"Attach nothing to nil owner with the function", "nil *orm.elAuthor", func(s *recordSession) error {
			return Attach[elAuthor, elTag](ctx, s, nil, "Tags")
		}},
		{"Attach nothing to nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elTag](s, nil, "Tags")
			if err != nil {
				return err
			}
			return a.Attach(ctx)
		}},
		{"Delete nil target", "target 0 is a nil *orm.elPost", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, owner, "Posts")
			if err != nil {
				return err
			}
			return a.Detach(ctx, nil)
		}},
		{"Delete m2m nil target", "target 0 is a nil *orm.elTag", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elTag](s, owner, "Tags")
			if err != nil {
				return err
			}
			return a.Detach(ctx, nil)
		}},
		{"Clear nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elPost](s, nil, "Posts")
			if err != nil {
				return err
			}
			return a.Clear(ctx)
		}},
		{"Count nil owner", "nil *orm.elAuthor", func(s *recordSession) error {
			a, err := AssociationOf[elAuthor, elTag](s, nil, "Tags")
			if err != nil {
				return err
			}
			_, err = a.Count(ctx)
			return err
		}},
	}
	for _, c := range cases {
		s := &recordSession{d: sqlgen.SQLite}
		err := noPanic(t, c.name, func() error { return c.run(s) })
		if err == nil || !strings.HasPrefix(err.Error(), "orm: ") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want an orm error containing %q", c.name, err, c.want)
		}
		if len(s.stmts) != 0 {
			t.Errorf("%s: wrote %q", c.name, s.stmts)
		}
	}
}

// NeStamps holds auto timestamps; NeSearchBase holds the key and an embedding.
type NeStamps struct {
	CreatedAt time.Time  `orm:"created_at,autocreatetime"`
	UpdatedAt *time.Time `orm:"updated_at,autoupdatetime"`
}

type neStamped struct {
	ID   int64
	Name string
	*NeStamps
}

func (neStamped) TableName() string { return "ne_stamped" }

type NeSearchBase struct {
	ID  int64
	Emb []float32 `orm:"-" vec:"dim=2;sync=hooks"`
}

type neSearch struct {
	*NeSearchBase
	Title string
}

func (neSearch) TableName() string { return "ne_search" }

// syncDialect is SQLite with a recording hook-mode sidecar syncer.
type syncDialect struct {
	dialect.Dialect
	upserts int
}

func (d *syncDialect) UpsertSearchRowSQL(dialect.SearchSpec, any, any) ([]dialect.SearchStmt, error) {
	d.upserts++
	return nil, nil
}

func (d *syncDialect) DeleteSearchRowSQL(dialect.SearchSpec, any) ([]dialect.SearchStmt, error) {
	return nil, nil
}

// A nil embedded pointer that holds auto timestamps is allocated and stamped
// on Create and Update, so the row carries the stamp.
func TestNilEmbeddedAutoTimesAreStamped(t *testing.T) {
	ctx := context.Background()
	s := &recordSession{d: sqlgen.SQLite}
	repo := NewRepo[neStamped](s)
	v := &neStamped{Name: "a"}
	if err := noPanic(t, "Create", func() error { return repo.Create(ctx, v) }); err != nil {
		t.Fatal(err)
	}
	if v.NeStamps == nil || v.CreatedAt.IsZero() || v.UpdatedAt == nil {
		t.Fatalf("after Create: embed %+v, want it allocated and stamped", v.NeStamps)
	}
	if args := s.args[0]; len(args) != 3 || args[1] == nil || args[2] == nil {
		t.Errorf("insert args = %#v, want the stamps bound", args)
	}

	u := &neStamped{ID: 1, Name: "b"}
	if err := noPanic(t, "Update", func() error { return repo.Update(ctx, u) }); err != nil {
		t.Fatal(err)
	}
	if u.NeStamps == nil || u.UpdatedAt == nil {
		t.Errorf("after Update: embed %+v, want updated_at stamped", u.NeStamps)
	}
}

// Hook-mode vector sync on a model whose key and embedding sit in a nil
// embedded pointer does not panic; there is no embedding to sync.
func TestNilEmbeddedSearchSync(t *testing.T) {
	ctx := context.Background()
	d := &syncDialect{Dialect: sqlgen.SQLite}
	s := &recordSession{d: d}
	v := &neSearch{Title: "t"}
	err := noPanic(t, "syncSearchUpsert", func() error {
		return syncSearchUpsert(ctx, s, reflect.ValueOf(v).Elem(), rowWrite{}, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.upserts != 0 {
		t.Errorf("synced %d rows, want none for an absent embedding", d.upserts)
	}
	err = noPanic(t, "syncSearchDelete", func() error {
		ss, err := SchemaOf[neSearch]()
		if err != nil {
			return err
		}
		return syncSearchDelete(ctx, s, ss, reflect.ValueOf(v).Elem())
	})
	if err != nil {
		t.Fatal(err)
	}
}
