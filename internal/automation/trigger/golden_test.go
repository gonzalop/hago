package trigger

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Elevation() float64           { return 0 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

const goldenCtx = "01J0000000000000000000000A"

// pending are cases hago answers differently on purpose: light has only
// new-style triggers (5i).
var pending = map[string]bool{"new style only": true}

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
	if e, ok := err.(*core.HomeAssistantError); ok {
		return "HomeAssistantError: " + e.Msg
	}
	return err.Error()
}

var triggerLoggers = []string{"homeassistant.components.homeassistant.triggers", "homeassistant.components.template.trigger",
	"homeassistant.helpers.trigger"}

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
	v := cv.New(template.NewProductionEnv(h, testConfig{}, nil))
	cond := &condition.Env{Hass: h, Config: func() condition.Config { return testConfig{} }}
	e := &Env{Hass: h, Cond: cond, CV: func() *cv.V { return v }}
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
		case has(step, "set"):
			setAll(get(step, "set"), ctx)
		case has(step, "delete"):
			h.States.Remove(get(step, "delete").(string), ctx)
		case has(step, "event"):
			ev := get(step, "event").(*pyval.List).Items
			if err := h.Bus.Fire(ev[0].(string), ev[1].(*pyval.Dict), core.OriginLocal, ctx); err != nil {
				t.Fatal(err)
			}
		case has(step, "advance"):
			f, _ := pyval.AsFloat(get(step, "advance"))
			haNow = haNow.Add(time.Duration(f * float64(time.Second)))
			clock.Jump(haNow.Add(500 * time.Millisecond).Sub(clock.Now()))
		case has(step, "remove"):
			if remove != nil {
				remove()
				remove = nil
			}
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
