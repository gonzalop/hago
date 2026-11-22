package scene

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

const goldenCtx = "01J0000000000000000000000A"

type goldenStep struct {
	Step   json.RawMessage
	Error  string
	Status int
	Body   json.RawMessage
	File   *string
	Logs   []string
	Events json.RawMessage
	States json.RawMessage
	Calls  json.RawMessage
}

type goldenCase struct {
	Name, YAML string
	Files      map[string]string
	Restore    [][]json.RawMessage
	Steps      []goldenStep
}

var mockServices = map[string][]string{
	"alarm_control_panel": {"alarm_arm_away", "alarm_arm_custom_bypass", "alarm_arm_home", "alarm_arm_night", "alarm_arm_vacation", "alarm_disarm", "alarm_trigger"},
	"automation":          {"turn_on", "turn_off"},
	"climate":             {"set_hvac_mode", "set_temperature", "set_preset_mode", "set_swing_mode", "set_swing_horizontal_mode", "set_fan_mode", "set_humidity"},
	"counter":             {"set_value"},
	"cover":               {"open_cover", "close_cover", "set_cover_position", "open_cover_tilt", "close_cover_tilt", "set_cover_tilt_position"},
	"fan":                 {"turn_on", "turn_off", "set_percentage", "set_preset_mode", "set_direction", "oscillate"},
	"humidifier":          {"turn_on", "turn_off", "set_mode", "set_humidity"},
	"input_boolean":       {"turn_on", "turn_off"},
	"input_datetime":      {"set_datetime"},
	"input_number":        {"set_value"},
	"input_select":        {"set_options", "select_option"},
	"input_text":          {"set_value"},
	"light":               {"turn_on", "turn_off"},
	"lock":                {"lock", "unlock", "open"},
	"number":              {"set_value"},
	"select":              {"select_option"},
	"switch":              {"turn_on", "turn_off"},
	"text":                {"set_value"},
	"timer":               {"start", "pause", "cancel"},
	"vacuum":              {"start", "return_to_base", "stop", "pause", "set_fan_speed"},
	"water_heater":        {"turn_on", "turn_off", "set_operation_mode", "set_temperature", "set_away_mode"},
}

type capture struct {
	mu    sync.Mutex
	dir   string
	lines []string
}

func (c *capture) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	name := "?"
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			name = a.Value.String()
		}
		return true
	})
	level := "WARNING"
	if r.Level >= slog.LevelError {
		level = "ERROR"
	}
	c.mu.Lock()
	c.lines = append(c.lines, level+" "+name+": "+strings.ReplaceAll(r.Message, c.dir, "<config>"))
	c.mu.Unlock()
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }
func (c *capture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lines
	c.lines = nil
	return out
}

var reStrEnum = regexp.MustCompile(`<SceneServiceArgument\.[A-Z_]+: '([^']+)'>`)

func normalizeErr(s string) string {
	s = reStrEnum.ReplaceAllString(s, "'$1'")
	const reloadPfx = "Failed to reload the Home Assistant scene platform configuration - "
	if strings.HasPrefix(s, reloadPfx) {
		return reloadPfx + "<yaml-error>"
	}
	return s
}

func sortJSONList(t *testing.T, l *pyval.List) []string {
	t.Helper()
	out := make([]string, len(l.Items))
	for i, it := range l.Items {
		out[i] = dumps(t, it)
	}
	slices.Sort(out)
	return out
}

func logsMatch(got, want []string) bool {
	// Drop annotatedyaml.loader errors HA logs inside its YAML loader
	// (hago returns the parse error without logging it twice).
	want = slices.DeleteFunc(slices.Clone(want), func(s string) bool {
		return strings.HasPrefix(s, "ERROR annotatedyaml.loader:")
	})
	if len(got) != len(want) {
		return false
	}
	strip := func(s string) string {
		if _, rest, ok := strings.Cut(s, " ?: "); ok {
			lvl, _, _ := strings.Cut(s, " ")
			return lvl + " " + rest
		}
		lvl, rest, _ := strings.Cut(s, " ")
		_, msg, _ := strings.Cut(rest, ": ")
		return lvl + " " + msg
	}
	gs := make([]string, len(got))
	ws := make([]string, len(want))
	for i := range got {
		gs[i] = strip(got[i])
		ws[i] = strip(want[i])
	}
	slices.Sort(gs)
	slices.Sort(ws)
	return slices.Equal(gs, ws)
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyval.JSONDumps(v, pyval.JSONOptions{Indent: -1})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fromJSON(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func writeRestoreState(t *testing.T, dir string, gc goldenCase) {
	items := []any{}
	for _, r := range gc.Restore {
		items = append(items, map[string]any{
			"state": map[string]any{
				"entity_id": r[0], "state": r[1], "attributes": r[2],
				"last_changed": "2026-06-14T12:00:00+00:00", "last_reported": "2026-06-14T12:00:00+00:00",
				"last_updated": "2026-06-14T12:00:00+00:00",
				"context":      map[string]any{"id": goldenCtx, "parent_id": nil, "user_id": nil},
			},
			"extra_data": nil,
			"last_seen":  "2026-06-15T12:00:00+00:00",
		})
	}
	b, err := json.Marshal(map[string]any{"version": 1, "minor_version": 1, "key": entity.RestoreStorageKey, "data": items})
	if err != nil {
		t.Fatal(err)
	}
	stDir := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(stDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stDir, entity.RestoreStorageKey), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sceneStates(h *core.Hass) *pyval.Dict {
	all := h.States.All(Domain)
	sort.Slice(all, func(i, j int) bool { return all[i].EntityID < all[j].EntityID })
	d := pyval.NewDict()
	for _, s := range all {
		_ = d.Set(s.EntityID, pyval.DictOf("state", s.State, "attributes", s.Attributes))
	}
	return d
}

func processSceneConfig(ctx context.Context, in *Integration, cfg *config.Config) error {
	docs := metadata.Documentation(Domain)
	for _, it := range cfg.PerPlatform(Domain) {
		wrapped := HassDomainValidator(it.Config)
		v, err := schema.PlatformSchemaBase.Validate(wrapped)
		if err != nil {
			in.m.Hass().Log.Error(cfg.SchemaErrorAt(err, it.Path, Domain, docs))
			continue
		}
		vd := v.(*pyval.Dict)
		p, _ := vd.GetStr("platform")
		plat, _ := p.(string)
		if !metadata.Integration(plat) {
			in.m.Hass().Log.Error("Platform error: " + Domain + " - Integration '" + plat + "' not found.")
			continue
		}
		if plat != HassDomain {
			continue
		}
		pv, err := ValidatePlatform(vd)
		if err != nil {
			in.m.Hass().Log.Error(cfg.SchemaErrorAt(err, it.Path, Domain, docs))
			continue
		}
		if err := in.AddConfig(ctx, pv.(*pyval.Dict)); err != nil {
			return err
		}
	}
	return nil
}

func TestIntegrationGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/scene/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []goldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, gc := range cases {
		t.Run(gc.Name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, body := range gc.Files {
				p := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(gc.YAML), 0o600); err != nil {
				t.Fatal(err)
			}
			if len(gc.Restore) > 0 {
				writeRestoreState(t, dir, gc)
			}
			logs := &capture{dir: dir}
			log := slog.New(logs)
			clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
			noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
			h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
			reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			m := entity.NewManager(h, reg, entity.Options{Log: log})
			if len(gc.Restore) > 0 {
				if err := m.LoadRestoreState(false); err != nil {
					t.Fatal(err)
				}
			}

			var callsMu sync.Mutex
			calls := pyval.NewList()
			for dom, svcs := range mockServices {
				for _, svc := range svcs {
					d, s := dom, svc
					h.Services.Register(d, s, &core.Service{
						Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
							callsMu.Lock()
							calls.Items = append(calls.Items, pyval.NewList(d, s, call.Data.Copy()))
							callsMu.Unlock()
							return nil, nil
						},
					})
				}
			}

			load := func() (*config.Config, error) { return config.Load(dir, log) }
			cfg, err := load()
			if err != nil {
				t.Fatal(err)
			}
			in := SetupIntegration(IntegrationOptions{Entities: m, Load: load})
			if err := processSceneConfig(context.Background(), in, cfg); err != nil {
				t.Fatal(err)
			}
			view := in.Editor(reg.Entities)

			var evMu sync.Mutex
			events := pyval.NewList()
			ctxIDs := map[string]bool{}
			for _, typ := range []string{EventSceneReloaded, "test_event"} {
				unsub, err := h.Bus.Listen(typ, func(e *core.Event) {
					evMu.Lock()
					desc := e.Context != nil && (ctxIDs[e.Context.ID] || ctxIDs[e.Context.ParentID])
					events.Items = append(events.Items, pyval.DictOf("type", e.Type, "data", e.Data, "descends", desc))
					evMu.Unlock()
				}, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer unsub()
			}

			h.Start()
			defer h.Stop(context.Background())

			check := func(idx int, gs goldenStep, errText *string, status int, body any, file *string) {
				t.Helper()
				if gs.Error != "" {
					if errText == nil {
						t.Errorf("step %d: expected error %q, got none", idx, gs.Error)
					} else if normalizeErr(*errText) != normalizeErr(gs.Error) {
						t.Errorf("step %d error:\n got %q\nwant %q", idx, *errText, gs.Error)
					}
				} else if errText != nil {
					t.Errorf("step %d: unexpected error %q", idx, *errText)
				}
				if gs.Status != 0 {
					if status != gs.Status {
						t.Errorf("step %d status: got %d, want %d", idx, status, gs.Status)
					}
					if got, want := dumps(t, body), dumps(t, fromJSON(t, gs.Body)); got != want {
						t.Errorf("step %d body:\n got %s\nwant %s", idx, got, want)
					}
				}
				if gs.File != nil {
					if file == nil {
						t.Errorf("step %d: expected file, got none", idx)
					} else if *file != *gs.File {
						t.Errorf("step %d file:\n got %q\nwant %q", idx, *file, *gs.File)
					}
				}

				gotLogs := logs.take()
				if !logsMatch(gotLogs, gs.Logs) {
					t.Errorf("step %d logs:\n got %q\nwant %q", idx, gotLogs, gs.Logs)
				}
				evMu.Lock()
				evGot := events
				events = pyval.NewList()
				evMu.Unlock()
				if got, want := dumps(t, evGot), dumps(t, fromJSON(t, gs.Events)); got != want {
					t.Errorf("step %d events:\n got %s\nwant %s", idx, got, want)
				}
				if got, want := dumps(t, sceneStates(h)), dumps(t, fromJSON(t, gs.States)); got != want {
					t.Errorf("step %d states:\n got %s\nwant %s", idx, got, want)
				}
				callsMu.Lock()
				gotCalls := calls
				calls = pyval.NewList()
				callsMu.Unlock()
				// HA's async_reproduce_state gathers domains concurrently, so sort across domains.
				if got, want := sortJSONList(t, gotCalls), sortJSONList(t, fromJSON(t, gs.Calls).(*pyval.List)); !slices.Equal(got, want) {
					t.Errorf("step %d calls:\n got %v\nwant %v", idx, got, want)
				}
			}

			check(0, gc.Steps[0], nil, 0, nil, nil)

			ctx := context.Background()
			for i, gs := range gc.Steps[1:] {
				var stepMap map[string]json.RawMessage
				_ = json.Unmarshal(gs.Step, &stepMap)
				hctx := &core.Context{ID: goldenCtx}
				evMu.Lock()
				ctxIDs = map[string]bool{goldenCtx: true}
				evMu.Unlock()
				var errText *string
				var status int
				var body any
				var file *string

				switch {
				case stepMap["set"] != nil:
					args := fromJSON(t, stepMap["set"]).(*pyval.List).Items
					attrs := pyval.NewDict()
					if len(args) > 2 {
						attrs, _ = args[2].(*pyval.Dict)
					}
					if err := h.States.Set(args[0].(string), args[1].(string), attrs, core.SetOptions{Context: hctx}); err != nil {
						s := err.Error()
						errText = &s
					}
				case stepMap["call"] != nil:
					args := fromJSON(t, stepMap["call"]).(*pyval.List).Items
					var data *pyval.Dict
					if d, ok := args[2].(*pyval.Dict); ok {
						data = d
					}
					if _, err := h.Services.Call(ctx, args[0].(string), args[1].(string), data, core.CallOptions{Blocking: true, Context: hctx}); err != nil {
						s := err.Error()
						if sv, ok := errors.AsType[*core.ServiceValidationError](err); ok && sv.TranslationKey != "" {
							s = core.Translate(sv.TranslationDomain, "exceptions", sv.TranslationKey, sv.Placeholders)
						}
						errText = &s
					}
				case stepMap["advance"] != nil:
					var secs float64
					_ = json.Unmarshal(stepMap["advance"], &secs)
					clk.Advance(time.Duration(secs * float64(time.Second)))
				case stepMap["reload"] != nil:
					var y string
					_ = json.Unmarshal(stepMap["reload"], &y)
					if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(y), 0o600); err != nil {
						t.Fatal(err)
					}
					if _, err := h.Services.Call(ctx, Domain, ServiceReload, pyval.NewDict(), core.CallOptions{Blocking: true, Context: hctx}); err != nil {
						s := err.Error()
						errText = &s
					}
				case stepMap["edit"] != nil:
					args := fromJSON(t, stepMap["edit"]).(*pyval.List).Items
					method, key := args[0].(string), args[1].(string)
					switch method {
					case http.MethodGet:
						status, body, err = view.Get(h, key)
					case http.MethodPost:
						status, body, err = view.Post(h, key, strings.NewReader(args[2].(string)))
					case http.MethodDelete:
						status, body, err = view.Delete(h, key)
					}
					if err != nil {
						t.Fatal(err)
					}
					h.BlockTillDone()
					if b, err := os.ReadFile(view.File(h)); err == nil {
						s := string(b)
						file = &s
					}
				}
				h.BlockTillDone()
				_ = slices.Clone([]string{})
				check(i+1, gs, errText, status, body, file)
			}
		})
	}
}
