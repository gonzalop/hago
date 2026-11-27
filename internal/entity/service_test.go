package entity

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

type lamp struct {
	Toggle
	mu    sync.Mutex
	calls []string
}

func (l *lamp) record(s string) {
	l.mu.Lock()
	l.calls = append(l.calls, s)
	l.mu.Unlock()
}

func newLamp(name string, features int64) *lamp {
	l := &lamp{}
	l.Attr.Name = Str(name)
	l.Attr.ShouldPoll = Set(false)
	l.Attr.SupportedFeatures = &features
	return l
}

func call(t *testing.T, h *core.Hass, domain, service string, data *pyval.Dict, ret bool) (*pyval.Dict, error) {
	t.Helper()
	return h.Services.Call(context.Background(), domain, service, data, core.CallOptions{Blocking: true, ReturnResponse: ret})
}

func TestEntityServiceCall(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	a, b, off := newLamp("A", 1), newLamp("B", 3), newLamp("Off", 3)
	off.Attr.Available = Set(false)
	if err := c.AddEntities(context.Background(), []Entity{a, b, off}, false); err != nil {
		t.Fatal(err)
	}
	c.RegisterEntityService("flash", Service{
		Fields:           []schema.Field{schema.F(schema.Optional("times"), schema.Int)},
		RequiredFeatures: []int64{2},
		SupportsResponse: core.ResponseOptional,
		Func: func(_ context.Context, ent Entity, call *core.ServiceCall) (any, error) {
			l := ent.(*lamp)
			l.record(dumps(t, call.Data))
			return pyval.DictOf("ok", true), nil
		},
	})

	// Indirectly unsupported entities are skipped; explicitly referenced
	// ones raise service_not_supported.
	resp, err := call(t, e.hass, "light", "flash", pyval.DictOf("entity_id", MatchAll, "times", int64(2)), true)
	if err != nil {
		t.Fatal(err)
	}
	if got := dumps(t, resp); got != `{"light.b":{"ok":true}}` {
		t.Fatalf("response %s", got)
	}
	if b.calls[0] != `{"times":2}` || len(a.calls) != 0 || len(off.calls) != 0 {
		t.Fatalf("calls a=%v b=%v off=%v", a.calls, b.calls, off.calls)
	}
	_, err = call(t, e.hass, "light", "flash", pyval.DictOf("entity_id", "light.a"), false)
	var sve *core.ServiceValidationError
	if !errors.As(err, &sve) || err.Error() != "Entity light.a does not support action light.flash" {
		t.Fatalf("explicit unsupported: %v", err)
	}
	// Unavailable and unknown entities match nothing; asking for a response
	// is then an error.
	_, err = call(t, e.hass, "light", "flash", pyval.DictOf("entity_id", "light.off, light.nope"), true)
	if err == nil || err.Error() != "Service call requested response data but did not match any entities" {
		t.Fatalf("no match with response: %v", err)
	}
	if _, err := call(t, e.hass, "light", "flash", pyval.DictOf("entity_id", "light.off"), false); err != nil {
		t.Fatalf("no match without response: %v", err)
	}
	// Schema errors come from the entity service schema.
	if _, err := call(t, e.hass, "light", "flash", pyval.DictOf("times", int64(1)), false); err == nil {
		t.Fatal("missing target accepted")
	}
}

type pollLamp struct {
	lamp
	updates int
}

func (p *pollLamp) Update(context.Context) error {
	p.updates++
	return nil
}

func TestEntityServicePollsAfterCall(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	p := &pollLamp{}
	p.Attr.Name = Str("P")
	if err := c.AddEntities(context.Background(), []Entity{p}, false); err != nil {
		t.Fatal(err)
	}
	ctx := core.NewContext("", "")
	c.RegisterEntityService("turn_on", Service{
		Func: func(_ context.Context, ent Entity, _ *core.ServiceCall) (any, error) {
			Apply(ent, func() { ent.(*pollLamp).AttrIsOn = new(true) })
			return nil, nil
		},
	})
	if _, err := e.hass.Services.Call(context.Background(), "light", "turn_on", pyval.DictOf("entity_id", "light.p"), core.CallOptions{Blocking: true, Context: ctx}); err != nil {
		t.Fatal(err)
	}
	if p.updates != 1 {
		t.Fatalf("updates after call = %d", p.updates)
	}
	s := e.hass.States.Get("light.p")
	if s.State != StateOn || s.Context == nil || s.Context.ID != ctx.ID {
		t.Fatalf("state %s context %v", s.State, s.Context)
	}
}

func TestPlatformEntityServiceAndBatched(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	p := c.YAMLPlatform("hue", 0, nil, nil)
	other := c.YAMLPlatform("lifx", 0, nil, nil)
	h1, h2, l1 := newLamp("H1", 0), newLamp("H2", 0), newLamp("L1", 0)
	_ = p.AddEntities(context.Background(), []Entity{h1, h2}, false, nil)
	_ = other.AddEntities(context.Background(), []Entity{l1}, false, nil)
	var got []string
	p.RegisterEntityService("blink", Service{
		Batched: func(_ context.Context, es []Entity, _ *core.ServiceCall) (*pyval.Dict, error) {
			for _, en := range es {
				got = append(got, en.EntityBase().EntityID())
			}
			return nil, nil
		},
	})
	if _, err := call(t, e.hass, "hue", "blink", pyval.DictOf("entity_id", MatchAll), false); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"light.h1", "light.h2"}) {
		t.Fatalf("batched entities %v", got)
	}
}

func TestExtractFromService(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	a, b := newLamp("A", 0), newLamp("B", 0)
	_ = c.AddEntities(context.Background(), []Entity{a, b}, false)
	call := &core.ServiceCall{Data: pyval.DictOf("entity_id", pyval.NewList("light.b", "light.zzz"))}
	got := c.ExtractFromService(call, true)
	if len(got) != 1 || got[0] != Entity(b) {
		t.Fatalf("extracted %v", got)
	}
	all := c.ExtractFromService(&core.ServiceCall{Data: pyval.DictOf("entity_id", MatchAll, "exclude", pyval.DictOf("entity_id", pyval.NewList("light.a")))}, true)
	if len(all) != 1 || all[0] != Entity(b) {
		t.Fatalf("all minus excluded %v", all)
	}
}

func TestEntityServiceUsers(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	l := newLamp("A", 0)
	if err := c.AddEntities(context.Background(), []Entity{l}, false); err != nil {
		t.Fatal(err)
	}
	run := func(_ context.Context, ent Entity, _ *core.ServiceCall) (any, error) {
		ent.(*lamp).record("ran")
		return nil, nil
	}
	c.RegisterEntityService("admin", Service{AdminOnly: true, Func: run})
	c.RegisterEntityService("any", Service{Func: run})
	e.m.SetUserLookup(func(uid string) (bool, bool, func(string) bool) { return uid != "ghost", uid == "root", nil })
	as := func(service, uid string) error {
		_, err := e.hass.Services.Call(context.Background(), "light", service, pyval.DictOf("entity_id", "light.a"),
			core.CallOptions{Blocking: true, Context: &core.Context{UserID: uid}})
		return err
	}
	for _, tc := range []struct {
		service, uid string
		unknown, ok  bool
	}{
		{"admin", "", false, true}, {"admin", "root", false, true}, {"admin", "bob", false, false},
		{"admin", "ghost", true, false}, {"any", "bob", false, true}, {"any", "ghost", true, false},
	} {
		err := as(tc.service, tc.uid)
		ua, isUA := errors.AsType[*core.Unauthorized](err)
		switch {
		case tc.ok && err != nil, !tc.ok && !isUA, isUA && (ua.UserID != "") != tc.unknown:
			t.Errorf("%s as %q: %v", tc.service, tc.uid, err)
		}
	}
	if len(l.calls) != 3 {
		t.Fatalf("calls %v", l.calls)
	}
}

// A non-admin's entity service call is checked against its entity
// permissions (_get_permissible_entity_candidates): a referenced entity it
// may not control is Unauthorized, and entity_id: all selects only the
// ones it may control. Admins are not checked.
func TestEntityServicePermissions(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	a, b := newLamp("A", 0), newLamp("B", 0)
	if err := c.AddEntities(context.Background(), []Entity{a, b}, false); err != nil {
		t.Fatal(err)
	}
	c.RegisterEntityService("any", Service{Func: func(_ context.Context, ent Entity, _ *core.ServiceCall) (any, error) {
		ent.(*lamp).record("ran")
		return nil, nil
	}})
	e.m.SetUserLookup(func(uid string) (bool, bool, func(string) bool) {
		return true, uid == "root", func(id string) bool { return id == "light.a" }
	})
	as := func(uid string, target any) error {
		_, err := e.hass.Services.Call(context.Background(), "light", "any", pyval.DictOf("entity_id", target),
			core.CallOptions{Blocking: true, Context: &core.Context{UserID: uid}})
		return err
	}
	runs := func() (int, int) {
		na, nb := len(a.calls), len(b.calls)
		a.calls, b.calls = nil, nil
		return na, nb
	}
	for _, tc := range []struct {
		uid    string
		target any
		denied string
		na, nb int
	}{
		{"ro", "light.a", "", 1, 0},
		{"ro", "light.b", "light.b", 0, 0},
		{"ro", pyval.NewList("light.a", "light.b"), "light.b", 0, 0},
		{"ro", MatchAll, "", 1, 0},
		{"root", "light.b", "", 0, 1},
		{"root", MatchAll, "", 1, 1},
	} {
		err := as(tc.uid, tc.target)
		ua, isUA := errors.AsType[*core.Unauthorized](err)
		switch {
		case tc.denied == "" && err != nil:
			t.Errorf("%s on %v: %v", tc.uid, tc.target, err)
		case tc.denied != "" && (!isUA || ua.EntityID != tc.denied || ua.Permission != "control"):
			t.Errorf("%s on %v: %v, want Unauthorized for %s control", tc.uid, tc.target, err, tc.denied)
		}
		if na, nb := runs(); na != tc.na || nb != tc.nb {
			t.Errorf("%s on %v ran A %d, B %d times; want %d, %d", tc.uid, tc.target, na, nb, tc.na, tc.nb)
		}
	}
}

type proxyLamp struct {
	lamp
	mu       sync.Mutex
	proxied  []string
	lastData *pyval.Dict
	reply    map[string]any
}

func (p *proxyLamp) ProxyEntityService(_ context.Context, targets []Entity, call *core.ServiceCall) (*pyval.Dict, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.proxied = nil
	out := pyval.NewDict()
	for _, t := range targets {
		id := t.EntityBase().EntityID()
		p.proxied = append(p.proxied, id)
		if call.ReturnResponse {
			if v, ok := p.reply[id]; ok {
				_ = out.Set(id, v)
			}
		}
	}
	p.lastData = call.Data
	if !call.ReturnResponse {
		return nil, nil
	}
	return out, nil
}

func TestEntityServiceProxyTargetSplitting(t *testing.T) {
	e := newEnv(t, nil)
	c := e.m.NewComponent("light", 0)
	native := newLamp("Native", 0)
	proxied := &proxyLamp{
		reply: map[string]any{"light.remote": pyval.DictOf("source", "sidecar")},
	}
	proxied.Attr.Name = Str("Remote")
	if err := c.AddEntities(context.Background(), []Entity{native, proxied}, false); err != nil {
		t.Fatal(err)
	}

	c.RegisterEntityService("split_ping", Service{
		Fields:           []schema.Field{schema.F(schema.Optional("msg"), schema.Str)},
		SupportsResponse: core.ResponseOptional,
		RawData:          true,
		Func: func(_ context.Context, ent Entity, call *core.ServiceCall) (any, error) {
			msg, _ := call.Data.GetStr("msg")
			ent.(*lamp).record(msg.(string))
			return pyval.DictOf("source", "native", "msg", msg), nil
		},
	})

	resp, err := e.hass.Services.Call(
		context.Background(),
		"light",
		"split_ping",
		pyval.DictOf("entity_id", MatchAll, "msg", "hello"),
		core.CallOptions{Blocking: true, ReturnResponse: true},
	)
	if err != nil {
		t.Fatalf("Services.Call failed: %v", err)
	}
	if !slices.Equal(native.calls, []string{"hello"}) {
		t.Fatalf("native calls = %v, want [hello]", native.calls)
	}
	if !slices.Equal(proxied.proxied, []string{"light.remote"}) {
		t.Fatalf("proxied targets = %v, want [light.remote]", proxied.proxied)
	}
	if _, hasEntityField := proxied.lastData.GetStr(KeyEntityID); hasEntityField {
		t.Fatal("proxy received unstripped entity_id field")
	}
	nVal, _ := resp.GetStr("light.native")
	pVal, _ := resp.GetStr("light.remote")
	if nSrc, _ := nVal.(*pyval.Dict).GetStr("source"); nSrc != "native" {
		t.Fatalf("native response = %v", nVal)
	}
	if pSrc, _ := pVal.(*pyval.Dict).GetStr("source"); pSrc != "sidecar" {
		t.Fatalf("proxy response = %v", pVal)
	}
}
