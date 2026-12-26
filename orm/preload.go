package orm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
	"liteorm.org/query"
)

// preload is a relation path that a Repo view loads with its rows.
type preload struct {
	path string
	opts []LoadOption
}

// Preload returns a Repo view whose reads load the relation at path with the rows they
// return. path and opts are those of Preloader.With: a relation field's Go name, or
// several separated by dots for the relations of related rows.
//
//	group, err := orm.NewRepo[UserGroup](db).
//		Preload("Users", orm.LoadOrderBy("username")).
//		Preload("Users.Roles").
//		Get(ctx, id)
//
// It applies to Find, First, Get, GetByKeys, FindInBatches (batch by batch) and a row that
// FirstOrCreate or FirstOrInit finds. Count, Exists and the writes ignore it, so the row
// FirstOrCreate inserts is as the caller filled it. For rows read another way, by a join of
// the query package for one, use a Preloader.
//
// A read runs one more query for each relation, on the same session, whatever the number
// of rows; one that several paths go through is loaded once. The queries see one state of
// the database only in a transaction whose isolation level gives that. When one of them
// fails, the read returns its error and no rows.
//
// The view's conditions, soft-delete scope, order, paging and row lock are those of its
// own rows. Related rows that are soft-deleted are left out unless opts has
// LoadIncludeDeleted, on a view with IncludeDeleted too. Related rows are not locked.
//
// The AfterFind hook of a row runs once its relations are there, and the related rows'
// hooks before it (see AfterFindHook).
//
// A path that names no relation is an error before anything is read. So is a scope that
// projects columns without the one a relation of the view joins on, since the relation
// would come back empty.
func (r *Repo[T]) Preload(path string, opts ...LoadOption) *Repo[T] {
	c := *r
	c.preloads = append(slices.Clone(r.preloads), preload{path, opts})
	return &c
}

// preloader returns the Preloader of the view's relations.
func (r *Repo[T]) preloader() *Preloader[T] {
	p := NewPreloader[T](r.sess)
	for _, l := range r.preloads {
		p.With(l.path, l.opts...)
	}
	return p
}

// preloadPlan returns the plan of the view's relations, or the error of a Preload that
// names none of s, T's schema.
func (r *Repo[T]) preloadPlan(s *Schema) (*loadNode, error) {
	if slices.ContainsFunc(r.preloads, func(l preload) bool { return l.path == "" }) {
		return nil, errors.New("orm: Preload needs the name of a relation field, and got an empty one")
	}
	plan := &r.preloader().plan
	return plan, plan.check(s)
}

// rowBuilder is viewBuilder for a read whose rows the view's relations are loaded on. It
// returns the error of a Preload that names no relation, and its query fails when it
// doesn't read a column that a relation joins on.
func (r *Repo[T]) rowBuilder(upTo scopeKind) (*query.SelectBuilder[T], error) {
	if len(r.preloads) == 0 {
		return r.viewBuilder(upTo)
	}
	s, err := r.schema()
	if err != nil {
		return nil, err
	}
	plan, err := r.preloadPlan(s)
	if err != nil {
		return nil, err
	}
	view := *r
	view.sess = joinedSession{Session: r.sess, schema: s, plan: plan}
	return view.viewBuilder(upTo)
}

// joinedSession is the session of a query whose rows the relations of plan are loaded on.
// A result without a column that one of them joins on is an error.
type joinedSession struct {
	liteorm.Session
	schema *Schema
	plan   *loadNode
}

// QueryContext runs the query and checks the columns of its result.
func (s joinedSession) QueryContext(ctx context.Context, q string, args ...any) (liteorm.Rows, error) {
	rows, err := s.Session.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	cols, err := rows.Columns()
	if err == nil && len(cols) > 0 { // a query that fails as it runs may have none, and its error is in rows
		for _, c := range s.plan.next {
			if rel := s.schema.Relations[c.field]; !slices.Contains(cols, rel.OwnerKey) {
				err = fmt.Errorf("orm: Preload(%q) needs the column %q of %s, which the query doesn't read", c.field, rel.OwnerKey, s.schema.Table)
				break
			}
		}
	}
	if err != nil {
		_ = rows.Close()
		return nil, err
	}
	return rows, nil
}

// StrictScan passes on the setting of the session, as the methods after it do. The query
// front-end looks for them on the session it is given.
func (s joinedSession) StrictScan() bool {
	return scan.ModeFor(s.Session, scan.CheckExact).Check == scan.CheckExact
}

// NullAsZero passes on the setting of the session.
func (s joinedSession) NullAsZero() bool {
	return scan.ModeFor(s.Session, scan.CheckNone).NullAsZero
}

// OptionalRowLocks passes on the setting of the session.
func (s joinedSession) OptionalRowLocks() bool {
	o, ok := s.Session.(interface{ OptionalRowLocks() bool })
	return ok && o.OptionalRowLocks()
}

// loadRelations loads the view's relations onto v, a row that was read through it.
func (r *Repo[T]) loadRelations(ctx context.Context, v *T) error {
	if len(r.preloads) == 0 {
		return nil
	}
	return r.preloader().LoadOne(ctx, v)
}

// loaded loads the view's relations onto the rows of a read, and then runs their AfterFind
// hook.
func (r *Repo[T]) loaded(ctx context.Context, rows []T) error {
	if len(r.preloads) > 0 {
		if err := r.preloader().Load(ctx, rows); err != nil {
			return err
		}
	}
	if !hooksOf(reflect.TypeFor[T](), r.sess).has(hookAfterFind) {
		return nil
	}
	for i := range rows {
		if err := fireAfterFind(ctx, (*Event[T])(nil), r.sess, reflect.ValueOf(&rows[i]).Elem()); err != nil {
			return err
		}
	}
	return nil
}

// LoadOne loads every planned relation of root, a row that the caller has in hand.
//
//	client, err := query.Select[Client](tx).Filter(query.Col[string]("id").Eq(id)).ForUpdate().First(ctx)
//	…
//	err = orm.NewPreloader[Client](tx).With("AllowedGroups").LoadOne(ctx, &client)
func (p *Preloader[Root]) LoadOne(ctx context.Context, root *Root) error {
	if root == nil {
		return fmt.Errorf("orm: LoadOne: nil *%s", reflect.TypeFor[Root]().Name())
	}
	return p.plan.load(ctx, p.sess, []reflect.Value{reflect.ValueOf(root).Elem()})
}

// check returns an error for a relation of the plan that s, the schema of the rows n
// stands for, or that of a deeper level doesn't have.
func (n *loadNode) check(s *Schema) error {
	for _, c := range n.next {
		rel, ok := s.Relations[c.field]
		if !ok {
			return c.unknown(s)
		}
		if len(c.next) == 0 {
			continue
		}
		target, err := SchemaOfType(rel.Target)
		if err != nil {
			return err
		}
		if err := c.check(target); err != nil {
			return err
		}
	}
	return nil
}

// unknown is the error of n naming no relation of its parents' schema.
func (n *loadNode) unknown(parent *Schema) error {
	return fmt.Errorf("orm: %s has no relation %q (in path %q)", parent.Type.Name(), n.field, n.path)
}
