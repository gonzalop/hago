package templatecomp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

type goldenStep struct {
	Step   json.RawMessage
	Error  string
	Logs   []string
	States map[string]struct {
		State      string
		Attributes json.RawMessage
	}
}

type goldenCase struct {
	Name, YAML string
	Inputs     [][]string
	Steps      []goldenStep
	// Restore are [entity_id, state, attributes, extra_data] a previous
	// run saved; Restored the states before the start.
	Restore  [][]json.RawMessage
	Restored *goldenStep
}

// writeRestoreState writes the core.restore_state of gc.Restore, as
// mock_restore_cache_with_extra_data stores it.
func writeRestoreState(t *testing.T, dir string, gc goldenCase) {
	items := []any{}
	for _, r := range gc.Restore {
		items = append(items, map[string]any{
			"state": map[string]any{
				"entity_id": r[0], "state": r[1], "attributes": r[2],
				"last_changed": "2026-06-14T12:00:00+00:00", "last_reported": "2026-06-14T12:00:00+00:00",
				"last_updated": "2026-06-14T12:00:00+00:00",
				"context":      map[string]any{"id": "01J0000000000000000000000A", "parent_id": nil, "user_id": nil},
			},
			"extra_data": r[3],
			"last_seen":  "2026-06-15T12:00:00+00:00",
		})
	}
	b, err := json.Marshal(map[string]any{"version": 1, "minor_version": 1, "key": entity.RestoreStorageKey, "data": items})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, entity.RestoreStorageKey), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// capture collects the messages of warnings and errors.
type capture struct {
	mu   sync.Mutex
	msgs []string
}

func (c *capture) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	msg := r.Message
	if os.Getenv("HAGO_LOG_ATTRS") != "" {
		r.Attrs(func(a slog.Attr) bool { msg += " " + a.String(); return true })
	}
	msg = loopEvent.ReplaceAllString(msg, "processing event: <event>, skipping")
	c.msgs = append(c.msgs, msg)
	c.mu.Unlock()
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

func (c *capture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.msgs
	c.msgs = nil
	return out
}

// loopEvent is the event repr of a loop warning, which has random
// context ids.
var loopEvent = regexp.MustCompile(`processing event: <Event .*>, skipping`)

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Elevation() float64           { return 0 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

// TestGolden replays testdata/golden/template_integration/cases.json
// (tools/golden/run.sh templates).
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/template_integration/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []goldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, gc := range cases {
		t.Run(gc.Name, func(t *testing.T) { replay(t, gc) })
	}
}

func replay(t *testing.T, gc goldenCase) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.YAMLFile)
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(gc.YAML)
	if gc.Restore != nil {
		writeRestoreState(t, dir, gc)
	}
	logs := &capture{}
	log := slog.New(logs)
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	inputs := map[string]bool{"sensor.missing": true}
	for _, in := range gc.Inputs {
		inputs[in[0]] = true
		if err := h.States.Set(in[0], in[1], nil, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	if gc.Restore != nil {
		if err := m.LoadRestoreState(false); err != nil {
			t.Fatal(err)
		}
	}
	env := template.NewProductionEnv(h, testConfig{}, m)
	eng := script.Shared(h)
	eng.SetEntities(reg.Entities)
	eng.SetManager(m)
	eng.SetConfig(testConfig{})
	eng.SetCV(cv.New(env))
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := Setup(ctx, Options{Entities: m, Templates: env, Config: cfg, Load: load}); err != nil {
		t.Fatal(err)
	}
	check := func(where, errText string, gs goldenStep) {
		if errText != gs.Error {
			t.Errorf("%s: error %q, want %q", where, errText, gs.Error)
		}
		if got := logs.take(); !slices.Equal(got, gs.Logs) {
			t.Errorf("%s: logs\n got %q\nwant %q", where, got, gs.Logs)
		}
		var ids []string
		for _, st := range h.States.All() {
			if !inputs[st.EntityID] {
				ids = append(ids, st.EntityID)
			}
		}
		slices.Sort(ids)
		var want []string
		for id := range gs.States {
			want = append(want, id)
		}
		slices.Sort(want)
		if !slices.Equal(ids, want) {
			t.Errorf("%s: entities %v, want %v", where, ids, want)
			return
		}
		for _, id := range ids {
			st := h.States.Get(id)
			w := gs.States[id]
			if st.State != w.State {
				t.Errorf("%s: %s state %q, want %q", where, id, st.State, w.State)
			}
			gotJSON, err := pyval.JSONDumps(st.Attributes, pyval.JSONOptions{Indent: -1})
			if err != nil {
				t.Fatal(err)
			}
			g, _ := pyval.FromJSON([]byte(gotJSON))
			wv, _ := pyval.FromJSON(w.Attributes)
			if pyval.Repr(g) != pyval.Repr(wv) {
				t.Errorf("%s: %s attributes\n got %s\nwant %s", where, id, pyval.Repr(g), pyval.Repr(wv))
			}
		}
	}
	if gc.Restored != nil {
		check("restored", "", *gc.Restored)
	}
	h.Start()
	for i, gs := range gc.Steps {
		var errText string
		if i > 0 {
			var step struct {
				Set     []any
				Remove  string
				Event   []json.RawMessage
				Call    []json.RawMessage
				Advance float64
				Reload  *string
			}
			if err := json.Unmarshal(gs.Step, &step); err != nil {
				t.Fatal(err)
			}
			var stepErr error
			switch {
			case step.Set != nil:
				var attrs *pyval.Dict
				if len(step.Set) > 2 {
					b, _ := json.Marshal(step.Set[2])
					v, _ := pyval.FromJSON(b)
					attrs = v.(*pyval.Dict)
				}
				stepErr = h.States.Set(step.Set[0].(string), step.Set[1].(string), attrs, core.SetOptions{})
			case step.Remove != "":
				h.States.Remove(step.Remove, nil)
			case step.Event != nil:
				var eventType string
				_ = json.Unmarshal(step.Event[0], &eventType)
				var data *pyval.Dict
				if len(step.Event) > 1 {
					v, _ := pyval.FromJSON(step.Event[1])
					data, _ = v.(*pyval.Dict)
				}
				stepErr = h.Bus.Fire(eventType, data, core.OriginLocal, nil)
			case step.Call != nil:
				var domain, service string
				_ = json.Unmarshal(step.Call[0], &domain)
				_ = json.Unmarshal(step.Call[1], &service)
				v, _ := pyval.FromJSON(step.Call[2])
				_, stepErr = h.Services.Call(ctx, domain, service, v.(*pyval.Dict), core.CallOptions{Blocking: true})
			case step.Advance != 0:
				clk.Advance(time.Duration(step.Advance * float64(time.Second)))
			case step.Reload != nil:
				write(*step.Reload)
				_, stepErr = h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true})
			}
			if sv, ok := errors.AsType[*core.ServiceValidationError](stepErr); ok {
				// The recorder loads no translations: str() is the key.
				errText = "ServiceValidationError: " + sv.TranslationKey
				if sv.TranslationKey == "service_not_supported" {
					errText = "ServiceNotSupported: " + sv.TranslationKey
				}
			} else if _, ok := errors.AsType[*schema.Invalid](stepErr); ok {
				// A service schema raises MultipleInvalid.
				errText = "MultipleInvalid: " + stepErr.Error()
			} else if stepErr != nil {
				errText = stepErr.Error()
			}
		}
		check(string(gs.Step), errText, gs)
	}
	h.Stop(ctx)
}
