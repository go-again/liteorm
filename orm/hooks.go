package orm

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"

	liteorm "liteorm.org"
)

// Event is the handle passed to a hook: the executing session and the typed
// model. A hook's error is returned by the operation that fired it, which
// stops there: a Before hook's error leaves the row unwritten.
type Event[T any] struct {
	Sess  liteorm.Session // the session the operation runs on: a transaction when it runs in one
	Model *T              // the model being written or read, or the part of it that a hook of an embedded struct is for; a Before hook's changes to it are written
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
// A hook that a struct declares on itself also runs for every model that embeds it:
//
//	func (b *Base) BeforeCreate(ctx context.Context, ev *orm.Event[Base]) error { ... }
//
// ev.Model then points at the model's own Base, so what a Before hook writes there is
// stored. Go's promotion decides which hook runs, and for each name it is one: the
// model's own method hides that of a struct it embeds, and a less nested one a deeper one.
// A named field promotes nothing, tagged embedded or not. An embedded pointer that is nil
// is allocated for its hook.
//
// A method with a hook's name that can't be one never runs, and is logged once for each
// model at slog.LevelWarn: it has another signature or an Event of another type, or
// two structs embedded side by side have it, of which Go promotes neither. Pin each hook
// with a compile-time assertion so a wrong signature fails the build:
//
//	var _ orm.BeforeCreateHook[User] = (*User)(nil)
//
// BeforeSave/AfterSave fire on both Create and Update (around the more specific
// Before/AfterCreate / Before/AfterUpdate); AfterFind fires after a read
// hydrates a row, on the orm repository read paths and in the loads of relations.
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
	// Find, FindInBatches, and a row FirstOrCreate or FirstOrInit finds), and for each
	// related row that Load, LoadPath or a Preloader reads.
	//
	// A related row's hook runs once the relations loaded on the row are there, and before
	// the row is assigned to its parent, whose own hook ran when the parent was read. It
	// runs once for the row, whatever the number of parents: each gets a copy of the
	// finished row. What a hook put behind a pointer, a slice or a map is shared by the
	// copies, and a pointer to the row that the hook kept is to none of them.
	//
	// The hook must not issue a read that comes back to the same type T through ev.Sess
	// (e.g. orm.NewRepo[T](ev.Sess).Get, or a Load of a relation whose own AfterFind loads
	// a T) — that re-enters AfterFind and recurses without bound. A query it runs, runs
	// for every row: a relation is loaded with one query by the caller of the read.
	AfterFindHook[T any] interface {
		AfterFind(ctx context.Context, ev *Event[T]) error
	}
)

// hookKind is one of the hooks.
type hookKind uint8

const (
	hookBeforeSave hookKind = iota
	hookBeforeCreate
	hookBeforeUpdate
	hookBeforeDelete
	hookAfterCreate
	hookAfterUpdate
	hookAfterDelete
	hookAfterSave
	hookAfterFind
	hookKinds // how many there are
)

// hookMethods finds the method of each hook. The names are constants, so that the linker
// still drops the methods nothing calls.
var hookMethods = [hookKinds]struct {
	name string
	of   func(reflect.Type) (reflect.Method, bool)
}{
	hookBeforeSave:   {"BeforeSave", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("BeforeSave") }},
	hookBeforeCreate: {"BeforeCreate", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("BeforeCreate") }},
	hookBeforeUpdate: {"BeforeUpdate", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("BeforeUpdate") }},
	hookBeforeDelete: {"BeforeDelete", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("BeforeDelete") }},
	hookAfterCreate:  {"AfterCreate", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("AfterCreate") }},
	hookAfterUpdate:  {"AfterUpdate", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("AfterUpdate") }},
	hookAfterDelete:  {"AfterDelete", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("AfterDelete") }},
	hookAfterSave:    {"AfterSave", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("AfterSave") }},
	hookAfterFind:    {"AfterFind", func(t reflect.Type) (reflect.Method, bool) { return t.MethodByName("AfterFind") }},
}

// modelHook is one hook of a model, the zero value for one it doesn't have.
type modelHook struct {
	fn    reflect.Value // the method, with the model's pointer as its receiver
	event reflect.Type  // the Event the method takes
	index []int         // the embedded struct that event is for, nil for the model itself
	own   any           // fn as a func(*T, context.Context, *Event[T]) error for a hook of the model itself, else nil
}

// modelHooks are the hooks of a model type.
type modelHooks [hookKinds]modelHook

// has reports whether the model has the hook k.
func (h *modelHooks) has(k hookKind) bool { return h[k].event != nil }

// hasAfterCreate reports whether a hook runs after a create.
func (h *modelHooks) hasAfterCreate() bool { return h.has(hookAfterCreate) || h.has(hookAfterSave) }

var hookCache sync.Map // reflect.Type -> *modelHooks

// hooksOf returns the hooks of the model type t, found once. The first call logs the
// methods of t that look like hooks and never run to the logger of sess.
func hooksOf(t reflect.Type, sess liteorm.Session) *modelHooks {
	if h, ok := hookCache.Load(t); ok {
		return h.(*modelHooks)
	}
	h, dead := findHooks(t)
	actual, found := hookCache.LoadOrStore(t, h)
	if !found {
		for _, d := range dead {
			sess.Logger().LogAttrs(context.Background(), slog.LevelWarn, "orm: a method named like a hook never runs",
				slog.String("model", t.String()), slog.String("method", d.name), slog.String("reason", d.reason))
		}
	}
	return actual.(*modelHooks)
}

// deadHook is a method with the name of a hook that never runs for a model.
type deadHook struct{ name, reason string }

func findHooks(t reflect.Type) (*modelHooks, []deadHook) {
	h, dead := new(modelHooks), []deadHook(nil)
	for k, method := range hookMethods {
		reason := ""
		if m, ok := method.of(reflect.PointerTo(t)); !ok {
			if from := unpromoted(t, method.of, nil); len(from) > 1 {
				reason = fmt.Sprintf("the embedded %s have it at one depth, so Go promotes none of them; declare it on the model", strings.Join(from, " and "))
			}
		} else if ev, model := eventOf(m.Type); ev == nil {
			reason = fmt.Sprintf("a hook is a func(context.Context, *orm.Event[%s]) error, and this is a %s", t.Name(), methodType(m.Type))
		} else if model == t {
			h[k] = modelHook{fn: m.Func, event: ev, own: m.Func.Interface()}
		} else if index, why := embeddedFor(t, model, method.of); why != "" {
			reason = why
		} else {
			h[k] = modelHook{fn: m.Func, event: ev, index: index}
		}
		if reason != "" {
			dead = append(dead, deadHook{method.name, reason})
		}
	}
	return h, dead
}

var (
	contextType  = reflect.TypeFor[context.Context]()
	errorType    = reflect.TypeFor[error]()
	eventPkgPath = reflect.TypeFor[Event[struct{}]]().PkgPath()
)

// eventOf returns the Event type that m takes and the type of its model, when m, the type
// of a method with its receiver, is func(receiver, context.Context, *Event[model]) error,
// and nil otherwise.
func eventOf(m reflect.Type) (event, model reflect.Type) {
	if m.NumIn() != 3 || m.NumOut() != 1 || m.In(1) != contextType || m.Out(0) != errorType || m.In(2).Kind() != reflect.Pointer {
		return nil, nil
	}
	ev := m.In(2).Elem()
	if ev.PkgPath() != eventPkgPath || !strings.HasPrefix(ev.Name(), "Event[") {
		return nil, nil
	}
	f, ok := ev.FieldByName("Model")
	if !ok || f.Type.Kind() != reflect.Pointer {
		return nil, nil
	}
	return ev, f.Type.Elem()
}

// methodType renders m, the type of a method with its receiver, without the receiver.
func methodType(m reflect.Type) string {
	return reflect.FuncOf(slices.Collect(m.Ins())[1:], slices.Collect(m.Outs()), m.IsVariadic()).String()
}

// embeddedFor returns the index path of the least nested struct of the type model that t
// embeds and that has the method of, whose event is for model. why says what keeps the
// method from running when there is none.
func embeddedFor(t, model reflect.Type, of func(reflect.Type) (reflect.Method, bool)) (index []int, why string) {
	type embed struct {
		t     reflect.Type
		index []int
	}
	seen := map[reflect.Type]bool{t: true}
	for level := []embed{{t: t}}; len(level) > 0; {
		var next, found []embed
		for _, e := range level {
			for i := range e.t.NumField() {
				st, ok := embeddedStruct(e.t.Field(i))
				if !ok || seen[st] {
					continue
				}
				m, ok := of(reflect.PointerTo(st))
				if !ok {
					continue
				}
				if _, forModel := eventOf(m.Type); forModel != model {
					continue
				}
				in := embed{st, append(slices.Clone(e.index), i)}
				if st == model {
					found = append(found, in)
				}
				next = append(next, in)
			}
		}
		switch {
		case len(found) > 1:
			return nil, fmt.Sprintf("the model embeds more than one %s at one depth, and the event is for one", model)
		case len(found) == 1:
			return found[0].index, ""
		}
		for _, e := range next {
			seen[e.t] = true
		}
		level = next
	}
	return nil, fmt.Sprintf("its event is for %s, which the model neither is nor embeds with this method", model)
}

// embeddedStruct returns the struct type that Go promotes methods of through sf: that of an
// anonymous field, through a pointer that can be allocated.
func embeddedStruct(sf reflect.StructField) (reflect.Type, bool) {
	t := sf.Type
	if !sf.Anonymous || t.Kind() == reflect.Pointer && !sf.IsExported() {
		return nil, false
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t, t.Kind() == reflect.Struct
}

// unpromoted returns the names of the structs embedded side by side, in t or in one it
// embeds, that have the method of although t doesn't. around are the types it is nested in.
func unpromoted(t reflect.Type, of func(reflect.Type) (reflect.Method, bool), around []reflect.Type) []string {
	around = append(around, t)
	var names []string
	var deeper []reflect.Type
	for sf := range t.Fields() {
		st, ok := embeddedStruct(sf)
		if !ok || slices.Contains(around, st) {
			continue
		}
		if _, ok := of(reflect.PointerTo(st)); ok {
			names = append(names, sf.Name)
		} else {
			deeper = append(deeper, st)
		}
	}
	for _, st := range deeper {
		if len(names) > 1 {
			break
		}
		names = unpromoted(st, of, around)
	}
	return names
}

// run calls the hook of the model value rv, for an operation on sess that writes the
// columns cols. It does nothing for a hook the model doesn't have.
func (h *modelHook) run(ctx context.Context, sess liteorm.Session, rv reflect.Value, cols []string) error {
	if h.event == nil {
		return nil
	}
	ev := reflect.New(h.event)
	ev.Elem().FieldByName("Sess").Set(reflect.ValueOf(&sess).Elem())
	ev.Elem().FieldByName("Model").Set(embeddedPointer(rv, h.index))
	ev.Elem().FieldByName("Columns").Set(reflect.ValueOf(slices.Clone(cols)))
	out := h.fn.Call([]reflect.Value{rv.Addr(), reflect.ValueOf(&ctx).Elem(), ev})
	err, _ := reflect.TypeAssert[error](out[0])
	return err
}

// embeddedPointer returns a pointer to the struct at the index path index in rv, to rv
// itself for an empty one, allocating the embedded pointers on the path that are nil.
func embeddedPointer(rv reflect.Value, index []int) reflect.Value {
	if len(index) > 0 {
		if rv = allocFieldByIndex(rv, index); rv.Kind() == reflect.Pointer {
			if rv.IsNil() {
				rv.Set(reflect.New(rv.Type().Elem()))
			}
			return rv
		}
	}
	// Not rv.Addr(): reflect gives no access to the embedded field of an unexported type.
	return reflect.NewAt(rv.Type(), rv.Addr().UnsafePointer())
}

// hookEvent is an *Event[T] whose T isn't known at compile time. Of a nil one only of is
// called.
type hookEvent interface {
	// of returns a new event of the type for model, a *T.
	of(sess liteorm.Session, model any, columns []string) hookEvent
	// call runs own, a hook that T declares itself, with the event.
	call(ctx context.Context, own any) error
}

func (*Event[T]) of(sess liteorm.Session, model any, columns []string) hookEvent {
	return &Event[T]{sess, model.(*T), columns}
}

func (ev *Event[T]) call(ctx context.Context, own any) error {
	return own.(func(*T, context.Context, *Event[T]) error)(ev.Model, ctx, ev)
}

// operation is one write or read of a model with its hooks, which share an event. What
// they change in it is for the hooks that follow: the operation goes on with its own
// session, model and columns.
type operation struct {
	hooks   *modelHooks
	event   hookEvent // the event of the model's own hooks, once started
	started bool      // one of them has run or is running; until then event is nil
	sess    liteorm.Session
	model   reflect.Value
	columns []string
}

// newOperation starts one on the model value rv that writes the columns cols. event is a
// nil *Event[T] for the type T of rv.
func newOperation(event hookEvent, sess liteorm.Session, rv reflect.Value, cols []string) operation {
	return operation{hooks: hooksOf(rv.Type(), sess), event: event, sess: sess, model: rv, columns: cols}
}

// fire runs the hook k of the model, if it has it. One of an embedded struct goes through
// reflection, since its event's type isn't known here.
func (o *operation) fire(ctx context.Context, k hookKind) error {
	hook := &o.hooks[k]
	if hook.event == nil {
		return nil
	}
	if hook.own != nil {
		if !o.started {
			o.event, o.started = o.event.of(o.sess, o.model.Addr().Interface(), slices.Clone(o.columns)), true
		}
		return o.event.call(ctx, hook.own)
	}
	if !o.started {
		return hook.run(ctx, o.sess, o.model, o.columns)
	}
	ev := reflect.ValueOf(o.event).Elem()
	sess, _ := reflect.TypeAssert[liteorm.Session](ev.FieldByName("Sess"))
	cols, _ := reflect.TypeAssert[[]string](ev.FieldByName("Columns"))
	return hook.run(ctx, sess, ev.FieldByName("Model").Elem(), cols)
}

// writes sets the columns that the operation writes, when they turn out to be others than
// those it started with.
func (o *operation) writes(cols []string) {
	if o.columns = cols; o.started {
		reflect.ValueOf(o.event).Elem().FieldByName("Columns").Set(reflect.ValueOf(cols))
	}
}

// before runs the hooks before a write, of which k is the one for its kind.
func (o *operation) before(ctx context.Context, k hookKind) error {
	if err := o.fire(ctx, hookBeforeSave); err != nil {
		return err
	}
	return o.fire(ctx, k)
}

// afterCreate writes the search sidecars of row, what the insert did, and runs the hooks
// after it.
func (o *operation) afterCreate(ctx context.Context, row rowWrite) error {
	return o.after(ctx, hookAfterCreate, row)
}

// afterUpdate writes the search sidecars of the row and runs the hooks after the update.
func (o *operation) afterUpdate(ctx context.Context) error {
	return o.after(ctx, hookAfterUpdate, rowWrite{columns: o.columns})
}

func (o *operation) after(ctx context.Context, k hookKind, row rowWrite) error {
	var hooks func() error
	if o.hooks[k].event != nil || o.hooks[hookAfterSave].event != nil {
		hooks = func() error {
			if err := o.fire(ctx, k); err != nil {
				return err
			}
			return o.fire(ctx, hookAfterSave)
		}
	}
	return syncSearchUpsert(ctx, o.sess, o.model, row, hooks)
}

// fireAfterFind runs the AfterFind hook of the model value rv, which a read filled, if it
// has one. event is as newOperation takes it.
func fireAfterFind(ctx context.Context, event hookEvent, sess liteorm.Session, rv reflect.Value) error {
	op := newOperation(event, sess, rv, nil)
	return op.fire(ctx, hookAfterFind)
}

// fireAfterFindRelated runs the AfterFind hook of the model type t on each of rows, which
// a load of a relation read, if t has one.
func fireAfterFindRelated(ctx context.Context, sess liteorm.Session, t reflect.Type, rows []reflect.Value) error {
	h := hooksOf(t, sess)
	if !h.has(hookAfterFind) {
		return nil
	}
	for _, row := range rows {
		if err := h[hookAfterFind].run(ctx, sess, row, nil); err != nil {
			return err
		}
	}
	return nil
}
