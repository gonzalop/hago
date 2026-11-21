package platformtest

// Replay of the extended goldens written by platform_sensor.py's run_ext
// (sensor and number): pre-registered entities, registry option and unit
// system steps, and per step the registry entries and the domain's log.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

// ExtOptions configure ReplayExt.
type ExtOptions struct {
	// UnitSystem sets the instance's unit system (a scenario's "units",
	// before the component is set up). With update set it is a
	// {"unit_system": key} step, which also refreshes suggested units.
	UnitSystem func(env *Env, key string, update bool)
}

type extRegistry struct {
	UniqueID          string          `json:"unique_id"`
	ObjectID          *string         `json:"object_id"`
	UnitOfMeasurement *string         `json:"unit_of_measurement"`
	Options           json.RawMessage `json:"options"`
}

type extStep struct {
	Step        json.RawMessage   `json:"step"`
	Error       *string           `json:"error"`
	Translation json.RawMessage   `json:"translation"`
	Calls       []json.RawMessage `json:"calls"`
	States      json.RawMessage   `json:"states"`
	Registry    json.RawMessage   `json:"registry"`
	Logs        [][2]string       `json:"logs"`
	Issues      json.RawMessage   `json:"issues"`
}

type extScenario struct {
	Name     string            `json:"name"`
	Units    *string           `json:"units"`
	Registry []extRegistry     `json:"registry"`
	Seed     json.RawMessage   `json:"seed"`
	Entities []json.RawMessage `json:"entities"`
	Steps    []extStep         `json:"steps"`
}

// LoadExt reads testdata/golden/platform/<name>.json into v.
func LoadExt(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile("../../../testdata/golden/platform/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// logCapture is a slog handler keeping the records of one domain logger
// (and the entity platform's "Error adding entity" errors, which HA logs
// with the component's logger).
type logCapture struct {
	mu      sync.Mutex
	logger  string
	records [][2]string
	attrs   []slog.Attr
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	if r.Level < slog.LevelWarn {
		return nil
	}
	mine := strings.HasPrefix(r.Message, "Error adding entity ")
	check := func(a slog.Attr) bool {
		if a.Key == "logger" && a.Value.String() == c.logger {
			mine = true
		}
		return true
	}
	for _, a := range c.attrs {
		check(a)
	}
	r.Attrs(check)
	if !mine {
		return nil
	}
	level := "WARNING"
	if r.Level >= slog.LevelError {
		level = "ERROR"
	}
	c.mu.Lock()
	c.records = append(c.records, [2]string{level, r.Message})
	c.mu.Unlock()
	return nil
}

func (c *logCapture) WithAttrs(as []slog.Attr) slog.Handler {
	return &logView{c, append(append([]slog.Attr{}, c.attrs...), as...)}
}

func (c *logCapture) WithGroup(string) slog.Handler { return c }

type logView struct {
	c     *logCapture
	attrs []slog.Attr
}

func (v *logView) Enabled(context.Context, slog.Level) bool { return true }

func (v *logView) Handle(ctx context.Context, r slog.Record) error {
	r2 := r.Clone()
	r2.AddAttrs(v.attrs...)
	return v.c.Handle(ctx, r2)
}

func (v *logView) WithAttrs(as []slog.Attr) slog.Handler {
	return &logView{v.c, append(append([]slog.Attr{}, v.attrs...), as...)}
}

func (v *logView) WithGroup(string) slog.Handler { return v }

func (c *logCapture) take() [][2]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.records
	c.records = nil
	return r
}

func newEnvLog(t *testing.T, log *slog.Logger) *Env {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: "2026.12.0.dev0", Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	h.Start()
	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	return &Env{Hass: h, Reg: reg, M: m, Clock: clk}
}

// ReplayExt runs the "scenarios" of testdata/golden/platform/<name>.json
// written by run_ext.
func ReplayExt(t *testing.T, name, domain string, setup func(m *entity.Manager) *entity.Component, factory Factory, o ExtOptions) {
	var g struct {
		Scenarios []extScenario `json:"scenarios"`
	}
	LoadExt(t, name, &g)
	if len(g.Scenarios) == 0 {
		t.Fatal("no scenarios")
	}
	for _, sc := range g.Scenarios {
		t.Run(sc.Name, func(t *testing.T) { replayExt(t, domain, sc, setup, factory, o) })
	}
}

// ErrorString renders an error as the golden recorder does:
// "<Python exception class>: <message>".
func ErrorString(err error) string {
	var pe *pyval.Error
	var ve *core.ServiceValidationError
	var he *core.HomeAssistantError
	var iv *schema.Invalid
	switch {
	case errors.As(err, &iv):
		return "MultipleInvalid: " + iv.Error()
	case errors.As(err, &pe):
		return pe.Error()
	case errors.As(err, &ve):
		return "ServiceValidationError: " + ve.Error()
	case errors.As(err, &he):
		return "HomeAssistantError: " + he.Error()
	case errors.Is(err, entity.ErrNotImplemented):
		return "NotImplementedError: "
	}
	return fmt.Sprintf("%T: %v", err, err)
}

func replayExt(t *testing.T, domain string, sc extScenario, setup func(m *entity.Manager) *entity.Component, factory Factory, o ExtOptions) {
	capture := &logCapture{logger: "homeassistant.components." + domain}
	env := newEnvLog(t, slog.New(capture))
	if sc.Units != nil && o.UnitSystem != nil {
		o.UnitSystem(env, *sc.Units, false)
	}
	comp := setup(env.M)
	if len(sc.Seed) > 0 {
		v, _ := pyval.FromJSON(sc.Seed)
		d := v.(*pyval.Dict)
		for i := range d.Len() {
			k, st := d.At(i)
			setState(t, env, pyval.NewList(k, get(st, "state"), get(st, "attributes")))
		}
	}
	er := env.Reg.Entities
	for _, r := range sc.Registry {
		c := registry.EntityCreate{UnitOfMeasurement: registry.Set(r.UnitOfMeasurement)}
		if r.ObjectID != nil {
			c.SuggestedObjectID = registry.Set(r.ObjectID)
		}
		entry, err := er.GetOrCreate(domain, domain, r.UniqueID, c)
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Options) > 0 {
			v, _ := pyval.FromJSON(r.Options)
			d := v.(*pyval.Dict)
			for i := range d.Len() {
				k, opts := d.At(i)
				od, _ := opts.(*pyval.Dict)
				if _, err := er.UpdateEntityOptions(entry.EntityID, k.(string), od); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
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
		label := fmt.Sprintf("step %d %s", n, st.Step)
		var stepErr error
		if n > 0 {
			log.mu.Lock()
			log.calls = nil
			log.mu.Unlock()
			sv, err := pyval.FromJSON(st.Step)
			if err != nil {
				t.Fatal(err)
			}
			step := sv.(*pyval.Dict)
			if x, ok := step.GetStr("set"); ok {
				l := x.(*pyval.List)
				e := ents[Int(l.Items[0])]
				Set(t, e, l.Items[1].(*pyval.Dict))
				stepErr = entity.WriteStateErr(e)
			} else if x, ok := step.GetStr("write"); ok {
				stepErr = entity.WriteStateErr(ents[Int(x)])
			} else if x, ok := step.GetStr("options"); ok {
				l := x.(*pyval.List)
				opts, _ := l.Items[2].(*pyval.Dict)
				_, stepErr = er.UpdateEntityOptions(ents[Int(l.Items[0])].EntityBase().EntityID(), l.Items[1].(string), opts)
			} else if x, ok := step.GetStr("unit_system"); ok {
				o.UnitSystem(env, x.(string), true)
			} else if x, ok := step.GetStr("state"); ok {
				setState(t, env, x.(*pyval.List))
			} else if x, ok := step.GetStr("remove"); ok {
				env.Hass.States.Remove(x.(string), nil)
			} else if x, ok := step.GetStr("call"); ok {
				l := x.(*pyval.List)
				data, _ := l.Items[2].(*pyval.Dict)
				_, stepErr = env.Hass.Services.Call(ctx, l.Items[0].(string), l.Items[1].(string), data, core.CallOptions{Blocking: true})
			} else {
				t.Fatalf("%s: unknown step", label)
			}
		}
		checkExtError(t, label, stepErr, st)
		checkCalls(t, label, log, st.Calls)
		all := env.Hass.States.All(domain)
		sort.Slice(all, func(i, j int) bool { return all[i].EntityID < all[j].EntityID })
		states := pyval.NewDict()
		for _, s := range all {
			_ = states.Set(s.EntityID, pyval.DictOf("state", s.State, "attributes", s.Attributes))
		}
		compareJSON(t, label+" states", states, st.States)
		regs := pyval.NewDict()
		entries := er.List()
		sort.Slice(entries, func(i, j int) bool { return entries[i].EntityID < entries[j].EntityID })
		for _, e := range entries {
			if e.Domain() != domain {
				continue
			}
			var u any
			if e.UnitOfMeasurement != nil {
				u = *e.UnitOfMeasurement
			}
			opts := e.Options
			if opts == nil {
				opts = pyval.NewDict()
			}
			_ = regs.Set(e.EntityID, pyval.DictOf("unit_of_measurement", u, "options", opts))
		}
		compareJSON(t, label+" registry", regs, st.Registry)
		if len(st.Issues) > 0 {
			compareJSON(t, label+" issues", issuesSnapshot(env, domain), st.Issues)
		}
		got := capture.take()
		if fmt.Sprint(got) != fmt.Sprint(st.Logs) {
			t.Errorf("%s: logs\n got %q\nwant %q", label, got, st.Logs)
		}
	}
}

func checkExtError(t *testing.T, label string, got error, st extStep) {
	t.Helper()
	switch {
	case st.Error == nil && got != nil:
		t.Errorf("%s: unexpected error %v", label, got)
	case st.Error != nil && got == nil:
		t.Errorf("%s: no error, want %q", label, *st.Error)
	case st.Error != nil:
		var ve *core.ServiceValidationError
		if errors.As(got, &ve) && len(st.Translation) > 0 {
			ph := pyval.NewDict()
			keys := make([]string, 0, len(ve.Placeholders))
			for k := range ve.Placeholders {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				_ = ph.Set(k, ve.Placeholders[k])
			}
			wv, _ := pyval.FromJSON(st.Translation)
			wl := wv.(*pyval.List)
			wph := pyval.NewDict()
			if d, ok := wl.Items[2].(*pyval.Dict); ok {
				ks := make([]string, 0, d.Len())
				for i := range d.Len() {
					k, _ := d.At(i)
					ks = append(ks, k.(string))
				}
				sort.Strings(ks)
				for _, k := range ks {
					v, _ := d.GetStr(k)
					_ = wph.Set(k, pyval.Str(v))
				}
			}
			g := pyval.NewList(ve.TranslationDomain, ve.TranslationKey, ph)
			w := pyval.NewList(wl.Items[0], wl.Items[1], wph)
			gb, _ := pyval.Orjson(g)
			wb, _ := pyval.Orjson(w)
			if string(gb) != string(wb) {
				t.Errorf("%s: translation\n got %s\nwant %s", label, gb, wb)
			}
			return
		}
		if s := ErrorString(got); s != *st.Error {
			t.Errorf("%s: error\n got %q\nwant %q", label, s, *st.Error)
		}
	}
}

func get(v any, k string) any {
	x, _ := v.(*pyval.Dict).GetStr(k)
	return x
}

// setState is a {"state": [entity_id, state, attrs]} step.
func setState(t *testing.T, env *Env, l *pyval.List) {
	t.Helper()
	attrs, _ := l.Items[2].(*pyval.Dict)
	if err := env.Hass.States.Set(l.Items[0].(string), l.Items[1].(string), attrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
}

// issuesSnapshot is the domain's active issues, registry ids in issue ids
// replaced by {entity_id}.
func issuesSnapshot(env *Env, domain string) *pyval.Dict {
	ids := map[string]string{}
	for _, e := range env.Reg.Entities.List() {
		ids[e.ID] = e.EntityID
	}
	type kv struct {
		id string
		v  *pyval.Dict
	}
	var out []kv
	for _, i := range env.Reg.Issues.List() {
		if i.Domain != domain || !i.Active {
			continue
		}
		id := i.IssueID
		for rid, eid := range ids {
			id = strings.ReplaceAll(id, rid, "{"+eid+"}")
		}
		ph := i.TranslationPlaceholders
		if ph == nil {
			ph = pyval.NewDict()
		}
		out = append(out, kv{id, pyval.DictOf("translation_key", ptr(i.TranslationKey), "translation_placeholders", ph,
			"severity", ptr(i.Severity), "is_fixable", ptr(i.IsFixable))})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].id < out[b].id })
	d := pyval.NewDict()
	for _, x := range out {
		_ = d.Set(x.id, x.v)
	}
	return d
}

func ptr[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
