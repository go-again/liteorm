package orm

import (
	"context"
	"reflect"
	"strings"
	"sync"

	liteorm "liteorm.org"
	"liteorm.org/internal/scan"
)

// Event is the handle passed to a hook: the executing session and the typed
// model. A hook's error is returned by the operation that fired it, which
// stops there: a Before hook's error leaves the row unwritten.
type Event[T any] struct {
	Sess  liteorm.Session // the session the operation runs on: a transaction when it runs in one
	Model *T              // the model being written or read; a Before hook's changes to it are written
	// Columns is the set of columns the write touches — the resolved write set
	// after any Select/Omit. It is populated on the create and update paths
	// (Create, Update, Upsert, CreateInBatches, UpsertInBatches, CreateWithRelations, and
	// Restore's soft-delete column followed by its autoupdatetime columns) so a hook can see what is being
	// written, and is nil on read and delete hooks. It is read-only advisory:
	// mutating it does not change which columns are written.
	Columns []string
}

// Hook interfaces. A model opts in by implementing the ones it needs on *T:
//
//	func (u *User) BeforeCreate(ctx context.Context, ev *orm.Event[User]) error { ... }
//
// Hooks are found by a runtime type assertion on *T, so a method whose
// signature does not match its interface exactly is not a hook and is never
// called. Pin each hook with a compile-time assertion so a wrong signature fails
// the build:
//
//	var _ orm.BeforeCreateHook[User] = (*User)(nil)
//
// BeforeSave/AfterSave fire on both Create and Update (around the more specific
// Before/AfterCreate / Before/AfterUpdate); AfterFind fires after a read
// hydrates a row, on the orm repository read paths.
type (
	// BeforeCreateHook fires before a row is inserted (Create, CreateInBatches,
	// CreateWithRelations, Upsert, UpsertInBatches, and the insert of Save and
	// FirstOrCreate), after BeforeSave.
	BeforeCreateHook[T any] interface {
		BeforeCreate(ctx context.Context, ev *Event[T]) error
	}
	// AfterCreateHook fires after a row is inserted, before AfterSave.
	AfterCreateHook[T any] interface {
		AfterCreate(ctx context.Context, ev *Event[T]) error
	}
	// BeforeUpdateHook fires before a row is updated (Update, Updates, Restore
	// and the update of Save), after BeforeSave.
	BeforeUpdateHook[T any] interface {
		BeforeUpdate(ctx context.Context, ev *Event[T]) error
	}
	// AfterUpdateHook fires after a row is updated, before AfterSave.
	AfterUpdateHook[T any] interface {
		AfterUpdate(ctx context.Context, ev *Event[T]) error
	}
	// BeforeDeleteHook fires before a row is deleted by Delete or ForceDelete,
	// a soft delete included.
	BeforeDeleteHook[T any] interface {
		BeforeDelete(ctx context.Context, ev *Event[T]) error
	}
	// AfterDeleteHook fires after a row is deleted by Delete or ForceDelete, a
	// soft delete included.
	AfterDeleteHook[T any] interface {
		AfterDelete(ctx context.Context, ev *Event[T]) error
	}
	// BeforeSaveHook fires before every insert and update, before the
	// create- or update-specific hook (BeforeCreate or BeforeUpdate).
	BeforeSaveHook[T any] interface {
		BeforeSave(ctx context.Context, ev *Event[T]) error
	}
	// AfterSaveHook fires after every insert and update, after the create- or
	// update-specific hook (AfterCreate or AfterUpdate).
	AfterSaveHook[T any] interface {
		AfterSave(ctx context.Context, ev *Event[T]) error
	}
	// AfterFindHook fires after a read hydrates a row (Get, GetByKeys, First,
	// Find, FindInBatches, and a row FirstOrCreate or FirstOrInit finds). It must not issue a read
	// of the same type T through ev.Sess (e.g. orm.NewRepo[T](ev.Sess).Get) —
	// that re-enters AfterFind and recurses without bound.
	AfterFindHook[T any] interface {
		AfterFind(ctx context.Context, ev *Event[T]) error
	}
)

type hookFlags struct {
	beforeCreate, afterCreate, beforeUpdate, afterUpdate, beforeDelete, afterDelete bool
	beforeSave, afterSave, afterFind                                                bool
}

var hookCache sync.Map // reflect.Type -> hookFlags

// hooksFor computes (once per T) which hook interfaces *T implements, so dispatch
// is a cached lookup plus a single typed assert only when a hook is present — no
// reflection, no signature-string compare, no repeated failed asserts.
func hooksFor[T any]() hookFlags {
	t := reflect.TypeFor[T]()
	if h, ok := hookCache.Load(t); ok {
		return h.(hookFlags)
	}
	var z *T
	h := hookFlags{
		beforeCreate: impl[BeforeCreateHook[T]](z),
		afterCreate:  impl[AfterCreateHook[T]](z),
		beforeUpdate: impl[BeforeUpdateHook[T]](z),
		afterUpdate:  impl[AfterUpdateHook[T]](z),
		beforeDelete: impl[BeforeDeleteHook[T]](z),
		afterDelete:  impl[AfterDeleteHook[T]](z),
		beforeSave:   impl[BeforeSaveHook[T]](z),
		afterSave:    impl[AfterSaveHook[T]](z),
		afterFind:    impl[AfterFindHook[T]](z),
	}
	actual, _ := hookCache.LoadOrStore(t, h)
	return actual.(hookFlags)
}

func impl[I any](z any) bool { _, ok := z.(I); return ok }

func fireBeforeCreate[T any](ctx context.Context, ev *Event[T]) error {
	h := hooksFor[T]()
	if h.beforeSave {
		if err := any(ev.Model).(BeforeSaveHook[T]).BeforeSave(ctx, ev); err != nil {
			return err
		}
	}
	if h.beforeCreate {
		return any(ev.Model).(BeforeCreateHook[T]).BeforeCreate(ctx, ev)
	}
	return nil
}
func fireAfterCreate[T any](ctx context.Context, ev *Event[T]) error {
	h := hooksFor[T]()
	if h.afterCreate {
		if err := any(ev.Model).(AfterCreateHook[T]).AfterCreate(ctx, ev); err != nil {
			return err
		}
	}
	if h.afterSave {
		if err := any(ev.Model).(AfterSaveHook[T]).AfterSave(ctx, ev); err != nil {
			return err
		}
	}
	return syncSearchUpsert(ctx, ev.Sess, reflect.ValueOf(ev.Model).Elem())
}
func fireBeforeUpdate[T any](ctx context.Context, ev *Event[T]) error {
	h := hooksFor[T]()
	if h.beforeSave {
		if err := any(ev.Model).(BeforeSaveHook[T]).BeforeSave(ctx, ev); err != nil {
			return err
		}
	}
	if h.beforeUpdate {
		return any(ev.Model).(BeforeUpdateHook[T]).BeforeUpdate(ctx, ev)
	}
	return nil
}
func fireAfterUpdate[T any](ctx context.Context, ev *Event[T]) error {
	h := hooksFor[T]()
	if h.afterUpdate {
		if err := any(ev.Model).(AfterUpdateHook[T]).AfterUpdate(ctx, ev); err != nil {
			return err
		}
	}
	if h.afterSave {
		if err := any(ev.Model).(AfterSaveHook[T]).AfterSave(ctx, ev); err != nil {
			return err
		}
	}
	return syncSearchUpsert(ctx, ev.Sess, reflect.ValueOf(ev.Model).Elem())
}

// fireAfterFindPtr runs the AfterFind hook on a single hydrated row, if T has one.
func fireAfterFindPtr[T any](ctx context.Context, sess liteorm.Session, v *T) error {
	if !hooksFor[T]().afterFind {
		return nil
	}
	return any(v).(AfterFindHook[T]).AfterFind(ctx, &Event[T]{Sess: sess, Model: v})
}

// fireAfterFind runs the AfterFind hook on each hydrated row, if T has one. It is
// a no-op (no per-row loop) for a model without the hook.
func fireAfterFind[T any](ctx context.Context, sess liteorm.Session, rows []T) error {
	if !hooksFor[T]().afterFind {
		return nil
	}
	for i := range rows {
		if err := fireAfterFindPtr(ctx, sess, &rows[i]); err != nil {
			return err
		}
	}
	return nil
}
func fireBeforeDelete[T any](ctx context.Context, ev *Event[T]) error {
	if !hooksFor[T]().beforeDelete {
		return nil
	}
	return any(ev.Model).(BeforeDeleteHook[T]).BeforeDelete(ctx, ev)
}
func fireAfterDelete[T any](ctx context.Context, ev *Event[T]) error {
	if !hooksFor[T]().afterDelete {
		return nil
	}
	return any(ev.Model).(AfterDeleteHook[T]).AfterDelete(ctx, ev)
}

// createHooks are the create hooks of a model type known only at runtime. A hook the
// model doesn't have is nil.
type createHooks struct {
	event                                            reflect.Type // the model's Event, nil without a hook
	beforeSave, beforeCreate, afterCreate, afterSave reflect.Value
}

var createHookCache scan.GenCache[reflect.Type, createHooks]

// createHooksOf returns the create hooks of the model type t: the methods of *t that
// implement BeforeCreateHook[t] and its siblings.
func createHooksOf(t reflect.Type) createHooks {
	return createHookCache.Get(t, func() (h createHooks) {
		pt := reflect.PointerTo(t)
		hook := func(m reflect.Method, ok bool) reflect.Value {
			if !ok || !isHook(m.Type, pt) {
				return reflect.Value{}
			}
			h.event = m.Type.In(2).Elem()
			return m.Func
		}
		// The names are constants, so that the linker still drops the methods nothing calls.
		h.beforeSave = hook(pt.MethodByName("BeforeSave"))
		h.beforeCreate = hook(pt.MethodByName("BeforeCreate"))
		h.afterCreate = hook(pt.MethodByName("AfterCreate"))
		h.afterSave = hook(pt.MethodByName("AfterSave"))
		return h
	})
}

var (
	contextType  = reflect.TypeFor[context.Context]()
	errorType    = reflect.TypeFor[error]()
	eventPkgPath = reflect.TypeFor[Event[struct{}]]().PkgPath()
)

// isHook reports whether m, the type of a method of model with its receiver, is
// func(model, context.Context, *Event[T]) error, where model is *T. The event of a
// method promoted from an embedded struct is that struct's, so it is no hook of model.
func isHook(m, model reflect.Type) bool {
	if m.NumIn() != 3 || m.NumOut() != 1 || m.In(1) != contextType || m.Out(0) != errorType || m.In(2).Kind() != reflect.Pointer {
		return false
	}
	ev := m.In(2).Elem()
	if ev.PkgPath() != eventPkgPath || !strings.HasPrefix(ev.Name(), "Event[") {
		return false
	}
	f, ok := ev.FieldByName("Model")
	return ok && f.Type == model
}

// newEvent returns the *Event the hooks of an insert of the columns cols of the model
// value rv get, or the zero Value when the model has none.
func (h createHooks) newEvent(sess liteorm.Session, rv reflect.Value, cols []string) reflect.Value {
	if h.event == nil {
		return reflect.Value{}
	}
	ev := reflect.New(h.event)
	ev.Elem().FieldByName("Sess").Set(reflect.ValueOf(sess))
	ev.Elem().FieldByName("Model").Set(rv.Addr())
	ev.Elem().FieldByName("Columns").Set(reflect.ValueOf(cols))
	return ev
}

// run calls the ones of hooks that the model has with ev, up to the first error.
func (h createHooks) run(ctx context.Context, ev reflect.Value, hooks ...reflect.Value) error {
	for _, hook := range hooks {
		if !hook.IsValid() {
			continue
		}
		out := hook.Call([]reflect.Value{ev.Elem().FieldByName("Model"), reflect.ValueOf(ctx), ev})
		if err, _ := reflect.TypeAssert[error](out[0]); err != nil {
			return err
		}
	}
	return nil
}
