package trigger

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/components/persistentnotification"
	"github.com/gonzalop/hago/internal/components/webhook"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

// testConfig is the core config; a location step moves it.
type testConfig struct {
	mu       sync.Mutex
	lat, lon float64
}

func newTestConfig() *testConfig { return &testConfig{lat: 32.87336, lon: -117.22743} }

func (c *testConfig) Location() (float64, float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lat, c.lon
}
func (*testConfig) Elevation() float64   { return 0 }
func (*testConfig) Units() *units.System { return units.Metric }
func (*testConfig) TimeZone() string     { return "US/Pacific" }

const goldenCtx = "01J0000000000000000000000A"

// pending are cases hago answers differently on purpose.
var pending = map[string]bool{}

func parseYAML(t *testing.T, src string) any {
	t.Helper()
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

// enc is script_cases.py's enc_run.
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
	case pyval.StrEnum:
		return x.Value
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

func fromJSON(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func errString(err error) string {
	switch e := err.(type) {
	case *core.HomeAssistantError:
		return "HomeAssistantError: " + e.Msg
	case *core.InvalidDeviceAutomationConfig:
		return "InvalidDeviceAutomationConfig: " + e.Msg
	}
	return err.Error()
}

var triggerLoggers = []string{"homeassistant.components.homeassistant.triggers", "homeassistant.components.template.trigger",
	"homeassistant.helpers.trigger", "homeassistant.components.sun.trigger", "homeassistant.components.zone.trigger",
	"homeassistant.components.geo_location.trigger", "homeassistant.components.persistent_notification.trigger"}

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
	if !slices.ContainsFunc(triggerLoggers, func(p string) bool { return strings.HasPrefix(name, p) }) {
		return nil
	}
	level := map[slog.Level]string{slog.LevelDebug: "DEBUG", slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING",
		slog.LevelError: "ERROR"}[r.Level]
	c.add(level + " " + name + ": " + r.Message)
	return nil
}
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) add(line string) {
	c.mu.Lock()
	c.lines = append(c.lines, line)
	c.mu.Unlock()
}

func (c *logCapture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lines
	c.lines = nil
	return out
}

var levelNames = map[slog.Level]string{slog.LevelDebug: "DEBUG", slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING", slog.LevelError: "ERROR"}

type triggerCase struct {
	Name, YAML string
	Variables  json.RawMessage
	States     json.RawMessage
	Validated  json.RawMessage
	Error      string
	Attached   *bool
	InitLogs   []string `json:"init_logs"`
	Steps      []struct {
		Step  json.RawMessage
		Calls json.RawMessage
		Logs  []string
	}
}

func TestTriggersGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/script/triggers.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []triggerCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if pending[c.Name] {
				t.Skip("pending")
			}
			replayTrigger(t, c)
		})
	}
}

func logsRepr(l []string) string {
	items := make([]any, len(l))
	for i, s := range l {
		items[i] = s
	}
	return pyval.Repr(pyval.NewList(items...))
}

func replayTrigger(t *testing.T, c triggerCase) {
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clock := core.NewManualClock(start)
	logs := &logCapture{}
	h := core.New(core.Options{Clock: clock, Timers: clock, Log: slog.New(logs)})
	loc, err := time.LoadLocation("US/Pacific")
	if err != nil {
		t.Fatal(err)
	}
	h.SetTimeZone(loc)
	config := newTestConfig()
	v := cv.New(template.NewProductionEnv(h, config, nil))
	cond := &condition.Env{Hass: h, Config: func() condition.Config { return config }}
	e := &Env{Hass: h, Cond: cond, CV: func() *cv.V { return v }}
	notifications := persistentnotification.New(h)
	e.SetNotifications(notifications.Subscribe)
	webhooks := webhook.New(h)
	e.SetWebhooks(Webhooks{Register: func(domain, name, id string, hd WebhookHandler, localOnly bool, methods []string) error {
		return webhooks.Register(domain, name, id, hd, localOnly, methods)
	}, Unregister: webhooks.Unregister})
	ctx := &core.Context{ID: goldenCtx, UserID: "u1"}
	setAll := func(states any, hctx *core.Context) {
		d := states.(*pyval.Dict)
		for i := range d.Len() {
			id, x := d.At(i)
			pair := x.(*pyval.List).Items
			attrs, _ := pair[1].(*pyval.Dict)
			if err := h.States.Set(id.(string), pair[0].(string), attrs, core.SetOptions{Context: hctx}); err != nil {
				t.Fatal(err)
			}
		}
	}
	setAll(fromJSON(t, c.States), nil)
	h.BlockTillDone()

	static, err := v.Trigger(parseYAML(t, c.YAML))
	var validated *pyval.List
	if err == nil {
		validated, err = e.ValidateList(static.(*pyval.List))
	}
	if err != nil {
		if got := errString(err); got != c.Error {
			t.Fatalf("validation error %q, want %q", got, c.Error)
		}
		return
	}
	if c.Error != "" {
		t.Fatalf("validated, want error %q", c.Error)
	}
	if got, want := pyval.Repr(enc(validated)), pyval.Repr(fromJSON(t, c.Validated)); got != want {
		t.Errorf("validated %s\nwant      %s", got, want)
	}

	var mu sync.Mutex
	var calls []any
	action := func(vars *pyval.Dict, hctx *core.Context) {
		mu.Lock()
		calls = append(calls, pyval.DictOf("vars", enc(vars), "context", hctx != nil && hctx.ID == goldenCtx))
		mu.Unlock()
	}
	logCB := func(level slog.Level, msg string) { logs.add(levelNames[level] + " " + msg) }
	var variables map[string]any
	if vd, ok := fromJSON(t, c.Variables).(*pyval.Dict); ok {
		variables = cv.VarsMap(vd)
	}
	remove, err := e.Initialize(validated, action, "test", "Test Name", logCB, variables)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	h.BlockTillDone()
	if c.Attached != nil && (remove != nil) != *c.Attached {
		t.Errorf("attached %v, want %v", remove != nil, *c.Attached)
	}
	// The log_cb lines come first in the recorder.
	sortLogs := func(l []string) []string {
		var cb, other []string
		for _, s := range l {
			if strings.Contains(strings.SplitN(s, " ", 3)[1], ":") {
				other = append(other, s)
			} else {
				cb = append(cb, s)
			}
		}
		return append(cb, other...)
	}
	if got, want := logsRepr(sortLogs(logs.take())), logsRepr(c.InitLogs); got != want {
		t.Errorf("init logs %s\nwant      %s", got, want)
	}
	// async_fire_time_changed fires the timers due within the next 0.5 s
	// and reports that time; the clock runs 0.5 s ahead after the first
	// advance to match.
	haNow := start
	for n, st := range c.Steps {
		step := fromJSON(t, st.Step).(*pyval.Dict)
		mu.Lock()
		calls = nil
		mu.Unlock()
		switch {
		case step.HasStr("set"):
			setAll(step.Value("set"), ctx)
		case step.HasStr("delete"):
			h.States.Remove(step.Value("delete").(string), ctx)
		case step.HasStr("event"):
			ev := step.Value("event").(*pyval.List).Items
			if err := h.Bus.Fire(ev[0].(string), ev[1].(*pyval.Dict), core.OriginLocal, ctx); err != nil {
				t.Fatal(err)
			}
		case step.HasStr("advance"):
			f, _ := pyval.AsFloat(step.Value("advance"))
			haNow = haNow.Add(time.Duration(f * float64(time.Second)))
			clock.Jump(haNow.Add(500 * time.Millisecond).Sub(clock.Now()))
		case step.HasStr("remove"):
			if remove != nil {
				remove()
				remove = nil
			}
		case step.HasStr("location"):
			loc := step.Value("location").(*pyval.List).Items
			lat, _ := pyval.AsFloat(loc[0])
			lon, _ := pyval.AsFloat(loc[1])
			config.mu.Lock()
			config.lat, config.lon = lat, lon
			config.mu.Unlock()
			if err := h.Bus.Fire(core.EventCoreConfigUpdate, pyval.DictOf("latitude", lat, "longitude", lon), core.OriginLocal, nil); err != nil {
				t.Fatal(err)
			}
		case step.HasStr("notify"):
			args := step.Value("notify").(*pyval.List).Items
			if args[0] == "create" {
				var title *string
				if s, ok := args[2].(string); ok {
					title = &s
				}
				notifications.Create(args[1].(string), title, args[3].(string))
			} else {
				notifications.Dismiss(args[1].(string))
			}
		case step.HasStr("webhook"):
			args := step.Value("webhook").(*pyval.List).Items
			target := "/api/webhook/" + args[0].(string)
			if q := args[4].(string); q != "" {
				target += "?" + q
			}
			r := httptest.NewRequest(args[1].(string), target, strings.NewReader(args[3].(string)))
			if ct := args[2].(string); ct != "" {
				r.Header.Set("Content-Type", ct)
			}
			r = httpapi.WithInfo(r, &httpapi.RequestInfo{Remote: netip.MustParseAddr("127.0.0.1")})
			webhooks.Handle(r, args[0].(string), "golden (127.0.0.1)")
		}
		h.BlockTillDone()
		mu.Lock()
		got := pyval.Repr(pyval.NewList(calls...))
		mu.Unlock()
		if want := pyval.Repr(fromJSON(t, st.Calls)); got != want {
			t.Errorf("step %d %s: calls %s\nwant %s", n, st.Step, got, want)
		}
		if got, want := logsRepr(sortLogs(logs.take())), logsRepr(st.Logs); got != want {
			t.Errorf("step %d %s: logs %s\nwant %s", n, st.Step, got, want)
		}
	}
	if remove != nil {
		remove()
	}
}
