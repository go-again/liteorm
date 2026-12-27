package orm

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"

	"liteorm.org/internal/sqlgen"
)

// heCall is a hook that ran, with the address of the event it got.
type heCall struct {
	name string
	ev   any
}

var heCalls []heCall

func heRan(name string, ev any) error {
	heCalls = append(heCalls, heCall{name, ev})
	return nil
}

// heDoc declares every hook itself, one of them on the value.
type heDoc struct {
	ID    int64
	Title string
}

func (*heDoc) BeforeSave(_ context.Context, ev *Event[heDoc]) error { return heRan("BeforeSave", ev) }
func (*heDoc) AfterSave(_ context.Context, ev *Event[heDoc]) error  { return heRan("AfterSave", ev) }
func (*heDoc) BeforeCreate(_ context.Context, ev *Event[heDoc]) error {
	return heRan("BeforeCreate", ev)
}
func (*heDoc) AfterCreate(_ context.Context, ev *Event[heDoc]) error { return heRan("AfterCreate", ev) }
func (*heDoc) BeforeUpdate(_ context.Context, ev *Event[heDoc]) error {
	return heRan("BeforeUpdate", ev)
}
func (d heDoc) AfterUpdate(_ context.Context, ev *Event[heDoc]) error {
	return heRan("AfterUpdate of "+d.Title, ev)
}
func (*heDoc) BeforeDelete(_ context.Context, ev *Event[heDoc]) error {
	return heRan("BeforeDelete", ev)
}
func (*heDoc) AfterDelete(_ context.Context, ev *Event[heDoc]) error { return heRan("AfterDelete", ev) }

// TestHooksShareAnEvent: the hooks of one row in one call run in order with one event, and
// each row of a batch has its own.
func TestHooksShareAnEvent(t *testing.T) {
	ctx := t.Context()
	repo := NewRepo[heDoc](keySession{sqlgen.SQLite, 1})
	doc := &heDoc{ID: 1, Title: "a"}
	for _, c := range []struct {
		verb   string
		run    func() error
		want   string
		events int
	}{
		{"Create", func() error { return repo.Create(ctx, doc) }, "BeforeSave BeforeCreate AfterCreate AfterSave", 1},
		{"Update", func() error { return repo.Update(ctx, doc) }, "BeforeSave BeforeUpdate AfterUpdate of a AfterSave", 1},
		{"Delete", func() error { return repo.Delete(ctx, doc) }, "BeforeDelete AfterDelete", 1},
		{"CreateInBatches", func() error {
			return NewRepo[heDoc](keySession{sqlgen.SQLite, 2}).CreateInBatches(ctx, []*heDoc{{Title: "a"}, {Title: "b"}}, 10)
		}, "BeforeSave BeforeCreate BeforeSave BeforeCreate AfterCreate AfterSave AfterCreate AfterSave", 2},
	} {
		heCalls = nil
		if err := c.run(); err != nil {
			t.Fatalf("%s: %v", c.verb, err)
		}
		var names []string
		var events []any
		for _, call := range heCalls {
			names = append(names, call.name)
			if !slices.Contains(events, call.ev) {
				events = append(events, call.ev)
			}
		}
		if got := strings.Join(names, " "); got != c.want {
			t.Errorf("%s ran %s, want %s", c.verb, got, c.want)
		}
		if len(events) != c.events {
			t.Errorf("%s made %d events, want %d", c.verb, len(events), c.events)
		}
	}
}

type (
	// HePart is embedded and has a hook with an event of its own.
	HePart struct{ Part string }
	// heMixed has hooks of its own around that of HePart.
	heMixed struct {
		ID int64
		HePart
	}
)

func (p *HePart) BeforeCreate(_ context.Context, ev *Event[HePart]) error {
	return heRan(fmt.Sprintf("part %v %T", ev.Columns, ev.Sess), ev)
}

func (m *heMixed) BeforeSave(_ context.Context, ev *Event[heMixed]) error {
	ev.Columns = []string{"changed"}
	ev.Sess = &recordSession{d: sqlgen.SQLite}
	return nil
}

func (m *heMixed) AfterCreate(_ context.Context, ev *Event[heMixed]) error {
	return heRan(fmt.Sprintf("own %v %T", ev.Columns, ev.Sess), ev)
}

// TestHookChangesTheEvent: the hooks that follow see what one did to the event, also that
// of an embedded struct, whose event is another.
func TestHookChangesTheEvent(t *testing.T) {
	heCalls = nil
	if err := NewRepo[heMixed](keySession{sqlgen.SQLite, 1}).Create(t.Context(), &heMixed{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"part [changed] *orm.recordSession", "own [changed] *orm.recordSession"}
	if len(heCalls) != 2 || heCalls[0].name != want[0] || heCalls[1].name != want[1] {
		t.Errorf("ran %v, want %v", heCalls, want)
	}
}

type (
	// HeByPointer and HeByValue have hooks for the model that embeds them, on a pointer
	// and on the value.
	HeByPointer struct{ Key string }
	HeByValue   struct{ Note string }

	heNil struct {
		ID int64
		*HeByPointer
	}
	heNilValue struct {
		ID int64
		*HeByValue
	}
)

func (p *HeByPointer) BeforeDelete(_ context.Context, ev *Event[heNil]) error {
	return heRan(fmt.Sprintf("nil %t of %d", p == nil, ev.Model.ID), ev)
}

func (HeByValue) BeforeDelete(_ context.Context, ev *Event[heNilValue]) error {
	return heRan("value", ev)
}

// TestHookPromotedThroughNil: a hook for the model that a nil embedded pointer promotes
// runs with that nil receiver, and one on the value panics.
func TestHookPromotedThroughNil(t *testing.T) {
	ctx, sess := t.Context(), keySession{sqlgen.SQLite, 1}
	heCalls = nil
	if err := NewRepo[heNil](sess).Delete(ctx, &heNil{ID: 5}); err != nil {
		t.Fatal(err)
	}
	if len(heCalls) != 1 || heCalls[0].name != "nil true of 5" {
		t.Errorf("ran %v, want the hook with a nil receiver", heCalls)
	}
	if runtime.GOOS == "windows" {
		return // go.dev/issue/81238: recovering from a nil dereference can end the process
	}
	defer func() {
		if p := recover(); !strings.Contains(fmt.Sprint(p), "nil pointer") {
			t.Errorf("a hook on a nil value panicked with %v, want a nil pointer's", p)
		}
	}()
	_ = NewRepo[heNilValue](sess).Delete(ctx, &heNilValue{ID: 5})
}
