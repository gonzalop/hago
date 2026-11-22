package script

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

const goldenDir = "../../../testdata/golden/script/"

func parseYAML(t *testing.T, src string) any {
	t.Helper()
	if src == "" {
		return nil
	}
	v, err := (&hayaml.Loader{}).Parse("case.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	out, err := hayaml.ToPy(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// enc is script_cases.py's enc (and enc_run for the run variables).
func enc(v any) any {
	switch x := v.(type) {
	case *core.State:
		return pyval.DictOf("!state", pyval.NewList(x.EntityID, x.State, enc(x.Attributes)))
	case *core.Event:
		data := x.Data
		if data == nil {
			data = pyval.NewDict()
		}
		return pyval.DictOf("!event", pyval.NewList(x.Type, enc(data), x.Context.ID == goldenCtx))
	case pyval.DateTime:
		iso := x.IsoFormat("T") // isoformat(timespec="seconds")
		return pyval.DictOf("!dt", iso[:19]+iso[len(iso)-6:])
	case *cv.Template:
		return pyval.DictOf("!template", x.Src)
	case *cv.ScriptVariables:
		return pyval.DictOf("!vars", enc(x.Vars))
	case pyval.TimeDelta:
		return pyval.DictOf("!timedelta", x.TotalSeconds())
	case pyval.Time:
		return pyval.DictOf("!time", x.PyStr())
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(pyval.Str(k), enc(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, enc(item))
		}
		return out
	}
	return v
}

func jsonRepr(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	if len(raw) == 0 {
		return "None"
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return pyval.Repr(v)
}

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Elevation() float64           { return 0 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

// errString is the recorder's str() of an error: an Invalid's message,
// else "<class>: <message>".
func errString(err error) string {
	switch e := err.(type) {
	case *core.HomeAssistantError:
		return "HomeAssistantError: " + e.Msg
	case *core.InvalidDeviceAutomationConfig:
		return "InvalidDeviceAutomationConfig: " + e.Msg
	}
	return err.Error()
}

func TestValidateActionsGolden(t *testing.T) {
	h := core.New(core.Options{})
	v := cv.New(template.NewProductionEnv(h, testConfig{}, nil))
	e := NewEngine(h, v, nil)
	e.SetConfig(testConfig{})
	reg := registry.New(h, registry.Options{})
	da := &deviceautomation.Env{
		Hass:       h,
		Registries: func() *registry.Registries { return reg },
		Cond:       e.Cond,
		Trig:       e.Trig,
		CV:         func() *cv.V { return e.CV },
	}
	deviceautomation.Setup(da, nil)
	e.Validators.Device = da.ValidateAction
	e.Validators.RunDevice = da.CallAction
	var cases []struct {
		Name, YAML   string
		Static, Full *struct {
			Value json.RawMessage
			Error string
		}
	}
	raw, err := os.ReadFile(goldenDir + "schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if c.Full == nil {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			static, err := v.Script(parseYAML(t, c.YAML))
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.ValidateActions(static.(*pyval.List))
			gotErr := ""
			if err != nil {
				gotErr = errString(err)
			}
			match := gotErr == c.Full.Error
			if match && err == nil {
				match = pyval.Repr(enc(got)) == jsonRepr(t, c.Full.Value)
			}
			if !match {
				var gotV any
				if got != nil {
					gotV = enc(got)
				}
				t.Errorf("got %s / %q, want %s / %q", pyval.Repr(gotV), gotErr, jsonRepr(t, c.Full.Value), c.Full.Error)
			}
		})
	}
}

type runStep struct {
	Step       json.RawMessage
	Calls      []json.RawMessage
	Events     []json.RawMessage
	Logs       []string
	Results    []json.RawMessage
	Running    int
	LastAction *string `json:"last_action"`
}

type runCase struct {
	Name, Sequence string
	Options        struct {
		Mode        string
		MaxExceeded string `json:"max_exceeded"`
		Max         int
		Variables   string
	}
	Services map[string]string
	Steps    []runStep
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	var name string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			name = a.Value.String()
		}
		return true
	})
	if !strings.HasPrefix(name, "homeassistant.helpers.script") && !strings.HasPrefix(name, "homeassistant.helpers.trigger") &&
		!strings.HasPrefix(name, "homeassistant.components.homeassistant.triggers") && !strings.HasPrefix(name, "homeassistant.components.template.trigger") {
		return nil
	}
	level := map[slog.Level]string{slog.LevelDebug: "DEBUG", slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING",
		slog.LevelError: "ERROR", levelCritical: "CRITICAL"}[r.Level]
	c.mu.Lock()
	c.lines = append(c.lines, level+" "+name+": "+r.Message)
	c.mu.Unlock()
	return nil
}
func (c *logCapture) WithAttrs(as []slog.Attr) slog.Handler { return &attrHandler{c, as} }
func (c *logCapture) WithGroup(string) slog.Handler         { return c }

type attrHandler struct {
	c  *logCapture
	as []slog.Attr
}

func (a *attrHandler) Enabled(context.Context, slog.Level) bool { return true }
func (a *attrHandler) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(a.as...)
	return a.c.Handle(ctx, r)
}
func (a *attrHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &attrHandler{a.c, append(slices.Clone(a.as), as...)}
}
func (a *attrHandler) WithGroup(string) slog.Handler { return a }

func (c *logCapture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lines
	c.lines = nil
	return out
}

// valueError is the mock service's ValueError("bad").
type valueError struct{}

func (valueError) Error() string { return "bad" }

// pyErr is f"{type(err).__name__}: {err}".
func pyErr(err error) string {
	name := "Exception"
	switch e := err.(type) {
	case *core.HomeAssistantError, *core.TranslatedError:
		name = "HomeAssistantError"
	case *core.ServiceNotFound:
		name = "ServiceNotFound"
	case *core.ServiceValidationError:
		name = "ServiceValidationError"
	case *template.Error:
		name = "TemplateError"
	case *schema.Invalid:
		name = "Invalid"
	case valueError:
		name = "ValueError"
	case condition.Error:
		name = condition.ClassName(e)
	}
	if errors.Is(err, ErrCancelled) {
		return "CancelledError"
	}
	return name + ": " + err.Error()
}

const goldenCtx = "01J0000000000000000000000A"

func TestRunsGolden(t *testing.T) {
	raw, err := os.ReadFile(goldenDir + "runs.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []runCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) { replayRun(t, c) })
	}
}

var mockServices = map[string]string{"test.ok": "ok", "test.resp": "response", "test.only": "only", "test.none": "none",
	"test.error": "error", "test.unexpected": "unexpected", "test.slow": "sleep 10"}

func replayRun(t *testing.T, c runCase) {
	logs := &logCapture{}
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{Clock: clk, Timers: clk, Log: slog.New(logs)})
	env := template.NewProductionEnv(h, testConfig{}, nil)
	v := cv.New(env)
	e := NewEngine(h, v, nil)
	e.SetConfig(testConfig{})

	var mu sync.Mutex
	var calls, events []string
	var results []string
	services := map[string]string{}
	maps.Copy(services, mockServices)
	maps.Copy(services, c.Services)
	for name, behavior := range services {
		domain, svc, _ := strings.Cut(name, ".")
		supports := core.ResponseNone
		switch behavior {
		case "response":
			supports = core.ResponseOptional
		case "only":
			supports = core.ResponseOnly
		}
		h.Services.Register(domain, svc, &core.Service{SupportsResponse: supports,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				mu.Lock()
				calls = append(calls, pyval.Repr(pyval.DictOf("service", name, "data", enc(call.Data),
					"context", call.Context.ID == goldenCtx)))
				mu.Unlock()
				if rest, ok := strings.CutPrefix(behavior, "sleep "); ok {
					var sec float64
					fmt.Sscan(rest, &sec)
					done := core.NewFuture()
					cancel := h.CallLater(time.Duration(sec*float64(time.Second)), func(time.Time) { done.Set() })
					defer cancel()
					stop := core.NewFuture()
					context.AfterFunc(ctx, func() { stop.Set() })
					h.Wait(ctx, done, stop)
				}
				switch behavior {
				case "error":
					return nil, &core.HomeAssistantError{Msg: "boom"}
				case "unexpected":
					return nil, valueError{}
				case "response", "only":
					return pyval.DictOf("echo", enc(call.Data)), nil
				}
				return nil, nil
			}})
	}
	ignored := func(typ string) bool {
		return typ == core.EventStateChanged || typ == "service_registered" || strings.HasPrefix(typ, "homeassistant_") ||
			strings.HasPrefix(typ, "core_config") || typ == "component_loaded"
	}
	if _, err := h.Bus.Listen(core.MatchAll, func(ev *core.Event) {
		if ignored(ev.Type) {
			return
		}
		mu.Lock()
		events = append(events, pyval.Repr(pyval.DictOf("type", ev.Type, "data", enc(ev.Data),
			"context", ev.Context != nil && ev.Context.ID == goldenCtx)))
		mu.Unlock()
	}, nil); err != nil {
		t.Fatal(err)
	}
	h.Start()
	h.BlockTillDone()

	seqV, err := v.Script(parseYAML(t, c.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	seq, err := e.ValidateActions(seqV.(*pyval.List))
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Mode: c.Options.Mode, Max: c.Options.Max, MaxExceeded: strings.ToUpper(c.Options.MaxExceeded)}
	if c.Options.Variables != "" {
		sv, err := v.ScriptVariables(parseYAML(t, c.Options.Variables))
		if err != nil {
			t.Fatal(err)
		}
		o.Variables = sv.(*cv.ScriptVariables)
	}
	s := e.New(seq, "Test Name", "test", o)
	logs.take()
	ctx := context.Background()
	runs := 0
	for _, gs := range c.Steps {
		var step struct {
			Run     json.RawMessage
			Advance float64
			Stop    bool
			Set     []string
			Fire    []json.RawMessage
		}
		if err := json.Unmarshal(gs.Step, &step); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		calls, events, results = nil, nil, nil
		mu.Unlock()
		switch {
		case step.Run != nil:
			runs++
			n := runs
			var vars *pyval.Dict
			if string(step.Run) != "null" {
				x, _ := pyval.FromJSON(step.Run)
				vars = x.(*pyval.Dict)
			}
			h.Go(ctx, func(ctx context.Context) {
				res, err := s.Run(ctx, vars, &core.Context{ID: goldenCtx}, nil)
				var out any
				if err != nil {
					out = pyval.DictOf("run", int64(n), "error", pyErr(err))
				} else {
					var r any
					if res != nil {
						conv := res.ConversationResponse
						if conv == Undefined {
							conv = "!undefined"
						}
						vars := res.Variables.Copy()
						vars.Delete("context")
						r = pyval.DictOf("conversation_response", conv, "service_response", enc(res.ServiceResponse), "variables", enc(vars))
					}
					out = pyval.DictOf("run", int64(n), "result", r)
				}
				mu.Lock()
				results = append(results, pyval.Repr(out))
				mu.Unlock()
			})
		case step.Advance != 0:
			clk.Advance(time.Duration(step.Advance * float64(time.Second)))
		case step.Stop:
			s.Stop(ctx)
		case step.Set != nil:
			if err := h.States.Set(step.Set[0], step.Set[1], nil, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
		case step.Fire != nil:
			var typ string
			if err := json.Unmarshal(step.Fire[0], &typ); err != nil {
				t.Fatal(err)
			}
			data, _ := pyval.FromJSON(step.Fire[1])
			if err := h.Bus.Fire(typ, data.(*pyval.Dict), core.OriginLocal, &core.Context{ID: goldenCtx}); err != nil {
				t.Fatal(err)
			}
		}
		h.BlockTillDone()
		where := string(gs.Step)
		mu.Lock()
		slices.Sort(results)
		gotCalls, gotEvents, gotResults := calls, events, results
		mu.Unlock()
		cmp := func(what string, got []string, want []json.RawMessage) {
			w := make([]string, len(want))
			for i, x := range want {
				w[i] = jsonRepr(t, x)
			}
			if what == "results" {
				slices.Sort(w)
			}
			if !slices.Equal(got, w) {
				t.Errorf("%s: %s\n got %q\nwant %q", where, what, got, w)
			}
		}
		cmp("calls", gotCalls, gs.Calls)
		cmp("events", gotEvents, gs.Events)
		cmp("results", gotResults, gs.Results)
		if got := logs.take(); !slices.Equal(got, gs.Logs) {
			t.Errorf("%s: logs\n got %q\nwant %q", where, got, gs.Logs)
		}
		if s.Runs() != gs.Running {
			t.Errorf("%s: runs %d, want %d", where, s.Runs(), gs.Running)
		}
		la := s.LastAction()
		if (la == nil) != (gs.LastAction == nil) || (la != nil && *la != *gs.LastAction) {
			t.Errorf("%s: last_action %v, want %v", where, deref(la), deref(gs.LastAction))
		}
	}
	s.Unload(ctx)
	h.BlockTillDone()
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
