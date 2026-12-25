package orm

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"liteorm.org/internal/sqlgen"
)

type hkBase struct{ ID, Log string }

func (b *hkBase) BeforeCreate(_ context.Context, ev *Event[hkBase]) error {
	b.ID, ev.Model.Log = "base", "written"
	return nil
}
func (hkBase) AfterSave(context.Context, *Event[hkBase]) error { return nil }

type hkMid struct {
	Before string
	hkBase
}
type hkOwn struct {
	hkBase
	Name string
}

func (o *hkOwn) BeforeCreate(context.Context, *Event[hkOwn]) error { o.ID = "own"; return nil }

// hkCalls passes the event on to the hook it hides.
type hkCalls struct {
	Name string
	hkBase
}

func (c *hkCalls) BeforeCreate(ctx context.Context, ev *Event[hkBase]) error {
	c.Name = "calls"
	return c.hkBase.BeforeCreate(ctx, ev)
}

type (
	hkDeep struct {
		Name string
		hkMid
	}
	hkNearer struct {
		hkMid // its hkBase is one level deeper
		HkOther
	}
	HkPart struct{ Part string }
	hkPtr  struct {
		Name string
		*HkPart
	}
	hkNilWritten struct {
		*HkOther
		Name string
	}
	hkNamed struct {
		Base hkBase `orm:",embedded"`
	}
	hkGeneric[T any] struct{ ID string }
	hkSelf           struct{ hkGeneric[hkSelf] }
)

func (p *HkPart) BeforeCreate(context.Context, *Event[HkPart]) error { return nil }

type HkOther struct{ Other string }

func (o *HkOther) BeforeCreate(context.Context, *Event[HkOther]) error { o.Other = "other"; return nil }

func (g *hkGeneric[T]) BeforeCreate(_ context.Context, ev *Event[T]) error {
	g.ID = reflect.TypeOf(ev.Model).Elem().Name()
	return nil
}

func TestEmbeddedHookWritesTheModel(t *testing.T) {
	run := func(v any) any {
		t.Helper()
		rv := reflect.ValueOf(v).Elem()
		h, dead := findHooks(rv.Type())
		if len(dead) > 0 {
			t.Errorf("%T: %+v", v, dead)
		}
		if err := h[hookBeforeCreate].run(t.Context(), keySession{sqlgen.SQLite, 1}, rv, nil); err != nil {
			t.Error(err)
		}
		return rv.Interface()
	}
	base := hkBase{ID: "base", Log: "written"}
	for _, tc := range []struct{ got, want any }{
		{run(new(hkMid)), hkMid{hkBase: base}},
		{run(new(hkDeep)), hkDeep{hkMid: hkMid{hkBase: base}}},
		{run(new(hkOwn)), hkOwn{hkBase: hkBase{ID: "own"}}},
		{run(new(hkCalls)), hkCalls{Name: "calls", hkBase: base}},
		{run(new(hkNearer)), hkNearer{HkOther: HkOther{"other"}}},
		{run(new(hkNilWritten)), hkNilWritten{HkOther: &HkOther{"other"}}},
		{run(new(hkPtr)), hkPtr{HkPart: new(HkPart)}},
		{run(new(hkNamed)), hkNamed{}},
		{run(new(hkSelf)), hkSelf{hkGeneric[hkSelf]{"hkSelf"}}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%T: %+v, want %+v", tc.got, tc.got, tc.want)
		}
	}
	h := hooksOf(reflect.TypeFor[hkOwn](), nil)
	if !h.has(hookAfterSave) || h[hookBeforeCreate].index != nil || h[hookAfterSave].index == nil || h.has(hookAfterFind) {
		t.Errorf("hooks of hkOwn: %+v", h)
	}
}

type (
	hkForeign struct{ ID int64 }
	hkSides   struct {
		hkBase
		HkOther
	}
	hkInside struct{ hkSides }
	hkHidden struct {
		hkBase
		BeforeCreate bool
	}
	hkLeft  struct{ hkBase }
	hkRight struct{ hkBase }
	hkTwice struct {
		hkLeft
		hkRight
	}
)

func (*hkForeign) BeforeCreate(tx *time.Time) error                        { return nil }
func (*hkForeign) BeforeSave(context.Context, *Event[hkBase]) error        { return nil }
func (*hkTwice) BeforeCreate(context.Context, *Event[hkBase]) error        { return nil }
func (*hkTwice) AfterSave(context.Context, *Event[hkTwice]) (int, error)   { return 0, nil }
func (*hkTwice) AfterFind(context.Context, Event[hkTwice]) error           { return nil }
func (*hkTwice) AfterDelete(_ context.Context, _ ...*Event[hkTwice]) error { return nil }

func TestDeadHooks(t *testing.T) {
	for _, tc := range []struct {
		t    reflect.Type
		want map[string]string // method to a part of the reason
	}{
		{reflect.TypeFor[hkForeign](), map[string]string{
			"BeforeCreate": "a hook is a func(context.Context, *orm.Event[hkForeign]) error, and this is a func(*time.Time) error",
			"BeforeSave":   "its event is for orm.hkBase",
		}},
		{reflect.TypeFor[hkSides](), map[string]string{"BeforeCreate": "the embedded hkBase and HkOther have it"}},
		{reflect.TypeFor[hkInside](), map[string]string{"BeforeCreate": "the embedded hkBase and HkOther have it"}},
		{reflect.TypeFor[hkHidden](), nil}, // a field of the model's own hides it
		{reflect.TypeFor[hkTwice](), map[string]string{
			"BeforeCreate": "more than one orm.hkBase",
			"AfterSave":    "(int, error)",
			"AfterFind":    "and this is a",
			"AfterDelete":  "...*orm.Event",
		}},
	} {
		_, dead := findHooks(tc.t)
		if len(dead) != len(tc.want) {
			t.Errorf("%s: %+v", tc.t, dead)
		}
		for _, d := range dead {
			if want := tc.want[d.name]; want == "" || !strings.Contains(d.reason, want) {
				t.Errorf("%s.%s: %q, want it to contain %q", tc.t, d.name, d.reason, want)
			}
		}
	}
}

type logSession struct {
	keySession
	log *slog.Logger
}

func (s logSession) Logger() *slog.Logger { return s.log }

type hkLogged struct{ ID int64 }

func (*hkLogged) AfterCreate(string) error { return nil }

// TestDeadHookIsLogged: once for a model, whatever the number of writes.
func TestDeadHookIsLogged(t *testing.T) {
	var buf bytes.Buffer
	repo := NewRepo[hkLogged](logSession{keySession{sqlgen.SQLite, 1}, slog.New(slog.NewTextHandler(&buf, nil))})
	for range 2 {
		if err := repo.Create(t.Context(), &hkLogged{}); err != nil {
			t.Fatal(err)
		}
	}
	got := buf.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "model=orm.hkLogged method=AfterCreate") {
		t.Errorf("log %q, want one warning about hkLogged.AfterCreate", got)
	}
}
