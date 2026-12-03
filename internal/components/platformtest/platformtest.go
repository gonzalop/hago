// Package platformtest replays the base-platform goldens recorded by
// tools/golden/platform_<domain>.py against a hago domain package.
//
// A domain test supplies a Factory that builds its entity from a Spec and
// implements Settable to apply "_attr_" values by name; entity methods
// the golden records (async_turn_on, ...) call Recorder.Invoke.
package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// Spec is an entity spec of the golden (see platform_common.py).
type Spec struct {
	Name        *string
	UniqueID    *string
	Attrs       *pyval.Dict
	Description *pyval.Dict
	Methods     map[string]*pyval.Dict
	Raise       map[string]string
	Properties  *pyval.Dict
	// Class is the entity's "class", for a domain with several.
	Class string
}

// Settable is implemented by the domain's golden entity: set one _attr_
// by name (without the prefix), returning false for an unknown name. It is
// called inside the entity's Mutate.
type Settable interface {
	entity.Entity
	SetAttr(name string, value any) bool
}

// MethodCaller is implemented by a golden entity whose scenarios call
// entity methods directly ("method" steps). It is called inside the
// entity's Mutate.
type MethodCaller interface {
	CallMethod(name string, args []any) error
}

// Factory builds the domain entity for a spec. rec records method calls.
type Factory func(t *testing.T, spec Spec, rec *Recorder) Settable

// Recorder records entity method calls for one entity.
type Recorder struct {
	index int
	spec  Spec
	log   *callLog
	t     *testing.T
	// Entity is the entity the recorder belongs to (set by Replay).
	Entity Settable
}

type callLog struct {
	mu    sync.Mutex
	calls []call
}

type call struct {
	index  int
	method string
	args   any
}

// Invoke records a method call, then raises the spec's error for it or
// applies its effects and writes the state, as the recorder does in HA.
// args is the kwargs dict (or a positional list).
func (r *Recorder) Invoke(method string, args any) error {
	if args == nil {
		args = pyval.NewDict()
	}
	r.log.mu.Lock()
	r.log.calls = append(r.log.calls, call{r.index, method, args})
	r.log.mu.Unlock()
	if msg, ok := r.spec.Raise[method]; ok {
		return &core.HomeAssistantError{Msg: msg}
	}
	if eff := r.spec.Methods[method]; eff != nil {
		Set(r.t, r.Entity, eff)
	}
	entity.WriteState(r.Entity)
	return nil
}

// Set applies _attr_ values by name inside the entity's Mutate.
func Set(t *testing.T, e Settable, attrs *pyval.Dict) {
	t.Helper()
	e.EntityBase().Mutate(func() {
		for i := range attrs.Len() {
			k, v := attrs.At(i)
			name := k.(string)
			if !SetBaseAttr(&e.EntityBase().Attr, name, v) && !e.SetAttr(name, v) {
				t.Errorf("unknown attribute %q", name)
			}
		}
	})
}

// SetBaseAttr sets the Entity _attr_ shared by all domains.
func SetBaseAttr(a *entity.Attr, name string, v any) bool {
	switch name {
	case "available":
		a.Available = entity.Set(pyval.Truthy(v))
	case "device_class":
		a.DeviceClass = entity.Set(OptStr(v))
	case "icon":
		a.Icon = entity.Set(OptStr(v))
	case "entity_category":
		a.EntityCategory = entity.Set(OptStr(v))
	case "unit_of_measurement":
		a.UnitOfMeasurement = entity.Set(OptStr(v))
	case "assumed_state":
		a.AssumedState = pyval.Truthy(v)
	case "supported_features":
		n := Int(v)
		a.SupportedFeatures = &n
	case "translation_key":
		a.TranslationKey = entity.Set(OptStr(v))
	case "extra_state_attributes":
		d, _ := v.(*pyval.Dict)
		a.ExtraStateAttributes = entity.Set(d)
	case "entity_picture":
		a.EntityPicture = OptStr(v)
	case "attribution":
		a.Attribution = OptStr(v)
	case "has_entity_name":
		a.HasEntityName = entity.Set(pyval.Truthy(v))
	default:
		return false
	}
	return true
}

// BaseDescription builds the shared EntityDescription fields of a spec;
// rest receives the domain's own keys.
func BaseDescription(t *testing.T, d *pyval.Dict, rest func(key string, v any) bool) *entity.Description {
	t.Helper()
	desc := &entity.Description{}
	for i := range d.Len() {
		k, v := d.At(i)
		switch k.(string) {
		case "key":
			desc.Key, _ = v.(string)
		case "device_class":
			desc.DeviceClass = OptStr(v)
		case "icon":
			desc.Icon = OptStr(v)
		case "entity_category":
			desc.EntityCategory = OptStr(v)
		case "translation_key":
			desc.TranslationKey = OptStr(v)
		case "unit_of_measurement":
			desc.UnitOfMeasurement = OptStr(v)
		case "has_entity_name":
			desc.HasEntityName = pyval.Truthy(v)
		case "name":
			desc.Name = entity.Set(OptStr(v))
		case "entity_registry_enabled_default":
			desc.DisabledByDefault = !pyval.Truthy(v)
		case "force_update":
			desc.ForceUpdate = pyval.Truthy(v)
		default:
			if rest == nil || !rest(k.(string), v) {
				t.Errorf("unknown description field %q", k)
			}
		}
	}
	return desc
}

// OptStr converts a JSON value to *string (nil for null).
func OptStr(v any) *string {
	if v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

// Int converts a JSON number to int64.
func Int(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

// OptFloat converts a JSON number to *float64 (nil for null).
func OptFloat(v any) *float64 {
	switch x := v.(type) {
	case int64:
		f := float64(x)
		return &f
	case float64:
		return &x
	}
	return nil
}

// OptBool converts a JSON value to *bool (nil for null).
func OptBool(v any) *bool {
	if v == nil {
		return nil
	}
	b := pyval.Truthy(v)
	return &b
}

type goldenStep struct {
	Step     json.RawMessage `json:"step"`
	Error    *string         `json:"error"`
	Response json.RawMessage `json:"response"`
	Calls    []json.RawMessage
	States   json.RawMessage `json:"states"`
}

type goldenScenario struct {
	Name     string            `json:"name"`
	Entities []json.RawMessage `json:"entities"`
	Steps    []goldenStep      `json:"steps"`
}

func parseSpec(t *testing.T, raw json.RawMessage) Spec {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*pyval.Dict)
	var s Spec
	get := func(k string) any { x, _ := d.GetStr(k); return x }
	if x := get("name"); x != nil {
		s.Name = OptStr(x)
	}
	if x := get("unique_id"); x != nil {
		s.UniqueID = OptStr(x)
	}
	s.Attrs, _ = get("attrs").(*pyval.Dict)
	if s.Attrs == nil {
		s.Attrs = pyval.NewDict()
	}
	s.Class, _ = get("class").(string)
	s.Description, _ = get("description").(*pyval.Dict)
	s.Properties, _ = get("properties").(*pyval.Dict)
	s.Methods = map[string]*pyval.Dict{}
	if m, ok := get("methods").(*pyval.Dict); ok {
		for i := range m.Len() {
			k, v := m.At(i)
			eff, _ := v.(*pyval.Dict)
			s.Methods[k.(string)] = eff
		}
	}
	s.Raise = map[string]string{}
	if m, ok := get("raise").(*pyval.Dict); ok {
		for i := range m.Len() {
			k, v := m.At(i)
			s.Raise[k.(string)] = pyval.Str(v)
		}
	}
	return s
}

// Env is the instance a scenario runs in.
type Env struct {
	Hass  *core.Hass
	Reg   *registry.Registries
	M     *entity.Manager
	Clock *core.ManualClock
}

// NewEnv returns a started instance with an entity manager.
func NewEnv(t *testing.T) *Env {
	t.Helper()
	return newEnvIn(t, t.TempDir())
}

func newEnvIn(t *testing.T, dir string) *Env {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	h.Start()
	m := entity.NewManager(h, reg, entity.Options{Translator: func(string, string, string) map[string]string { return nil }})
	return &Env{Hass: h, Reg: reg, M: m, Clock: clk}
}

// Replay runs every scenario of testdata/golden/platform/<domain>.json.
// setup creates the domain's component (with its services).
func Replay(t *testing.T, domain string, setup func(m *entity.Manager) *entity.Component, factory Factory) {
	raw, err := os.ReadFile("../../../testdata/golden/platform/" + domain + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var scenarios []goldenScenario
	if err := json.Unmarshal(raw, &scenarios); err != nil {
		t.Fatal(err)
	}
	for _, sc := range scenarios {
		t.Run(sc.Name, func(t *testing.T) { replay(t, domain, sc, setup, factory) })
	}
}

func replay(t *testing.T, domain string, sc goldenScenario, setup func(m *entity.Manager) *entity.Component, factory Factory) {
	env := NewEnv(t)
	comp := setup(env.M)
	log := &callLog{}
	var ents []Settable
	for i, raw := range sc.Entities {
		spec := parseSpec(t, raw)
		rec := &Recorder{index: i, spec: spec, log: log, t: t}
		e := factory(t, spec, rec)
		rec.Entity = e
		b := e.EntityBase()
		b.Attr.ShouldPoll = entity.Set(false)
		if spec.Name != nil {
			b.Attr.Name = entity.Set(spec.Name)
		}
		b.Attr.UniqueID = spec.UniqueID
		Set(t, e, spec.Attrs)
		ents = append(ents, e)
	}
	list := make([]entity.Entity, len(ents))
	for i, e := range ents {
		list[i] = e
	}
	ctx := context.Background()
	if err := comp.AddEntities(ctx, list, false); err != nil {
		t.Fatal(err)
	}
	for n, st := range sc.Steps {
		log.mu.Lock()
		log.calls = nil
		log.mu.Unlock()
		var resp *pyval.Dict
		var stepErr error
		label := fmt.Sprintf("step %d %s", n, st.Step)
		if string(st.Step) != "null" {
			sv, err := pyval.FromJSON(st.Step)
			if err != nil {
				t.Fatal(err)
			}
			step := sv.(*pyval.Dict)
			if x, ok := step.GetStr("set"); ok {
				l := x.(*pyval.List)
				e := ents[Int(l.Items[0])]
				Set(t, e, l.Items[1].(*pyval.Dict))
				entity.WriteState(e)
			} else if x, ok := step.GetStr("write"); ok {
				entity.WriteState(ents[Int(x)])
			} else if x, ok := step.GetStr("method"); ok {
				l := x.(*pyval.List)
				e := ents[Int(l.Items[0])]
				c, ok := e.(MethodCaller)
				if !ok {
					t.Fatalf("%s: entity is not a MethodCaller", label)
				}
				e.EntityBase().Mutate(func() { stepErr = c.CallMethod(l.Items[1].(string), l.Items[2].(*pyval.List).Items) })
				if stepErr == nil {
					entity.WriteState(e)
				}
			} else if x, ok := step.GetStr("options"); ok {
				l := x.(*pyval.List)
				opts, _ := l.Items[2].(*pyval.Dict)
				_, stepErr = env.Reg.Entities.UpdateEntityOptions(ents[Int(l.Items[0])].EntityBase().EntityID(), l.Items[1].(string), opts)
			} else if x, ok := step.GetStr("call"); ok {
				l := x.(*pyval.List)
				data, _ := l.Items[2].(*pyval.Dict)
				ret := len(l.Items) > 3 && pyval.Truthy(l.Items[3])
				resp, stepErr = env.Hass.Services.Call(ctx, l.Items[0].(string), l.Items[1].(string), data, core.CallOptions{Blocking: true, ReturnResponse: ret})
			}
		}
		checkError(t, label, stepErr, st.Error)
		if len(st.Response) > 0 && st.Error == nil {
			compareJSON(t, label+" response", resp, st.Response)
		}
		checkCalls(t, label, log, st.Calls)
		all := env.Hass.States.All(domain)
		sort.Slice(all, func(i, j int) bool { return all[i].EntityID < all[j].EntityID })
		states := pyval.NewDict()
		for _, s := range all {
			_ = states.Set(s.EntityID, pyval.DictOf("state", s.State, "attributes", s.Attributes))
		}
		compareJSON(t, label+" states", states, st.States)
	}
}

func checkError(t *testing.T, label string, got error, want *string) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s: unexpected error %v", label, got)
	case want != nil && got == nil:
		t.Errorf("%s: no error, want %q", label, *want)
	case want != nil:
		_, msg, _ := strings.Cut(*want, ": ")
		if _, ok := errors.AsType[*core.ServiceValidationError](got); ok {
			// Translated messages are compared by key elsewhere.
			return
		}
		if errors.Is(got, entity.ErrNotImplemented) && strings.HasPrefix(*want, "NotImplementedError") {
			return
		}
		// HA's test instance has no translations: the message is the key.
		if tr, ok := errors.AsType[*core.TranslatedError](got); ok {
			if tr.Tr.Key != msg {
				t.Errorf("%s: error key %q, want %q", label, tr.Tr.Key, msg)
			}
			return
		}
		// A Python exception carries its class, as the golden does.
		if pe, ok := errors.AsType[*pyval.Error](got); ok {
			if pe.Error() != *want {
				t.Errorf("%s: error %q, want %q", label, pe.Error(), *want)
			}
			return
		}
		if got.Error() != msg {
			t.Errorf("%s: error %q, want %q", label, got.Error(), msg)
		}
	}
}

func checkCalls(t *testing.T, label string, log *callLog, want []json.RawMessage) {
	t.Helper()
	log.mu.Lock()
	got := append([]call{}, log.calls...)
	log.mu.Unlock()
	// Calls of different entities run concurrently in hago; compare them
	// per entity, in order.
	sort.SliceStable(got, func(i, j int) bool { return got[i].index < got[j].index })
	gl := pyval.NewList()
	for _, c := range got {
		gl.Items = append(gl.Items, pyval.NewList(int64(c.index), c.method, c.args))
	}
	wl := pyval.NewList()
	for _, w := range want {
		v, _ := pyval.FromJSON(w)
		wl.Items = append(wl.Items, v)
	}
	sort.SliceStable(wl.Items, func(i, j int) bool {
		return Int(wl.Items[i].(*pyval.List).Items[0]) < Int(wl.Items[j].(*pyval.List).Items[0])
	})
	g, _ := pyval.Orjson(normalize(gl))
	w, _ := pyval.Orjson(wl)
	if string(g) != string(w) {
		t.Errorf("%s: calls\n got %s\nwant %s", label, g, w)
	}
}

// normalize converts tuples to lists and NaN to "NaN", as the recorder's
// jsonable does.
func normalize(v any) any {
	switch x := v.(type) {
	case pyval.Tuple:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = normalize(it)
		}
		return pyval.NewList(out...)
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, it := range x.Items {
			out[i] = normalize(it)
		}
		return pyval.NewList(out...)
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, normalize(val))
		}
		return out
	case float64:
		if x != x {
			return "NaN"
		}
	}
	return v
}

func compareJSON(t *testing.T, label string, got any, want json.RawMessage) {
	t.Helper()
	g, err := pyval.Orjson(normalize(got))
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	wv, err := pyval.FromJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := pyval.Orjson(wv)
	if string(g) != string(w) {
		t.Errorf("%s:\n got %s\nwant %s", label, g, w)
	}
}
