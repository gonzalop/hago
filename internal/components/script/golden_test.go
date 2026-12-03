package script

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acv "github.com/gonzalop/hago/internal/automation/cv"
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
	"github.com/gonzalop/hago/internal/wsapi"
)

const goldenCtx = "01J0000000000000000000000A"

type goldenStep struct {
	Step         json.RawMessage
	Error        string
	Response     json.RawMessage
	Logs         []string
	Events       json.RawMessage
	States       json.RawMessage
	Issues       json.RawMessage
	Descriptions json.RawMessage
	Configs      json.RawMessage
}

type goldenCase struct {
	Name, YAML string
	Restore    [][]json.RawMessage
	Steps      []goldenStep
}

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

// capture collects warnings and errors as "LEVEL logger: message"; a
// record without a logger attribute is "LEVEL ?: message" and matches
// any logger.
type capture struct {
	mu    sync.Mutex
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
	c.lines = append(c.lines, level+" "+name+": "+r.Message)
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

// logsMatch compares logs, a "?" logger matching any.
func logsMatch(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] == want[i] {
			continue
		}
		level, rest, _ := strings.Cut(got[i], " ?: ")
		wl, wrest, _ := strings.Cut(want[i], " ")
		_, wmsg, ok := strings.Cut(wrest, ": ")
		if !ok || level != wl || rest != wmsg {
			return false
		}
	}
	return true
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
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, entity.RestoreStorageKey), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestGolden replays testdata/golden/script/component.json
// (tools/golden/run.sh script).
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/script/component.json")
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

// jsonable is the recorder's jsonable: datetimes as isoformat.
func jsonable(v any) any {
	switch x := v.(type) {
	case pyval.DateTime:
		return x.IsoFormat("T")
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(k, jsonable(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, jsonable(item))
		}
		return out
	}
	return v
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	s, err := pyval.JSONDumps(v, pyval.JSONOptions{Indent: -1})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// normalize is a value through JSON, as the recorder saw it.
func normalize(t *testing.T, v any) string {
	t.Helper()
	s, err := pyval.JSONDumps(jsonable(v), pyval.JSONOptions{Indent: -1})
	if err != nil {
		t.Fatal(err)
	}
	return pyval.Repr(fromJSON(t, json.RawMessage(s)))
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
	m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	if gc.Restore != nil {
		if err := m.LoadRestoreState(false); err != nil {
			t.Fatal(err)
		}
	}
	engine := script.Shared(h)
	engine.SetCV(acv.New(template.NewProductionEnv(h, testConfig{}, m)))
	engine.SetEntities(reg.Entities)

	var mu sync.Mutex
	events := []any{}
	for _, typ := range []string{"test_event", EventScriptStarted} {
		h.Bus.Listen(typ, func(ev *core.Event) {
			data := pyval.NewDict()
			if ev.Data != nil {
				for i := range ev.Data.Len() {
					k, v := ev.Data.At(i)
					if k == "run_id" {
						v = pyval.Truthy(v)
					}
					_ = data.Set(k, v)
				}
			}
			mu.Lock()
			events = append(events, pyval.DictOf("type", ev.Type, "data", data, "ctx", ev.Context != nil && ev.Context.ID == goldenCtx))
			mu.Unlock()
		}, nil)
	}
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := Setup(ctx, Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	h.BlockTillDone()

	check := func(where string, gs goldenStep, errText string, resp any) {
		t.Helper()
		if errText != gs.Error {
			t.Errorf("%s: error %q, want %q", where, errText, gs.Error)
		}
		if gs.Response != nil {
			if got, want := normalize(t, resp), pyval.Repr(fromJSON(t, gs.Response)); got != want {
				t.Errorf("%s: response %s, want %s", where, got, want)
			}
		}
		if got := logs.take(); !logsMatch(got, gs.Logs) {
			t.Errorf("%s: logs\n got %q\nwant %q", where, got, gs.Logs)
		}
		mu.Lock()
		got := pyval.NewList(events...)
		events = []any{}
		mu.Unlock()
		if g, w := normalize(t, got), pyval.Repr(fromJSON(t, gs.Events)); g != w {
			t.Errorf("%s: events\n got %s\nwant %s", where, g, w)
		}
		st := pyval.NewDict()
		all := h.States.All()
		slices.SortFunc(all, func(a, b *core.State) int { return strings.Compare(a.EntityID, b.EntityID) })
		for _, x := range all {
			if x.Domain == Domain {
				_ = st.Set(x.EntityID, pyval.DictOf("state", x.State, "attributes", x.Attributes))
			}
		}
		if g, w := normalize(t, st), pyval.Repr(fromJSON(t, gs.States)); g != w {
			// Report the entities that differ.
			wd, _ := fromJSON(t, gs.States).(*pyval.Dict)
			gd := fromJSON(t, json.RawMessage(mustJSON(t, jsonable(st)))).(*pyval.Dict)
			for _, d := range []*pyval.Dict{gd, wd} {
				for i := range d.Len() {
					k, _ := d.At(i)
					gv, _ := gd.Get(k)
					wv, _ := wd.Get(k)
					if pyval.Repr(gv) != pyval.Repr(wv) {
						t.Errorf("%s: state of %s\n got %s\nwant %s", where, k, pyval.Repr(gv), pyval.Repr(wv))
					}
				}
				if d == gd && gd.Len() >= wd.Len() {
					break
				}
			}
		}
		issues := pyval.NewList()
		for _, is := range reg.Issues.List() {
			if is.Domain != Domain || !is.Active {
				continue
			}
			issues.Items = append(issues.Items, pyval.DictOf("issue_id", is.IssueID, "translation_key", *is.TranslationKey,
				"severity", *is.Severity, "is_fixable", *is.IsFixable, "placeholders", is.TranslationPlaceholders))
		}
		slices.SortFunc(issues.Items, func(a, b any) int {
			x, _ := a.(*pyval.Dict).GetStr("issue_id")
			y, _ := b.(*pyval.Dict).GetStr("issue_id")
			return strings.Compare(pyval.Str(x), pyval.Str(y))
		})
		if g, w := normalize(t, issues), pyval.Repr(fromJSON(t, gs.Issues)); g != w {
			t.Errorf("%s: issues\n got %s\nwant %s", where, g, w)
		}
		if gs.Descriptions != nil {
			d, _ := wsapi.ServiceDescriptions(h).GetStr(Domain)
			if d == nil {
				d = pyval.NewDict()
			}
			if g, w := normalize(t, d), pyval.Repr(fromJSON(t, gs.Descriptions)); g != w {
				t.Errorf("%s: descriptions\n got %s\nwant %s", where, g, w)
			}
		}
		if gs.Configs != nil {
			cf := pyval.NewDict()
			ents := s.comp.Entities()
			slices.SortFunc(ents, func(a, b entity.Entity) int {
				return strings.Compare(a.EntityBase().EntityID(), b.EntityBase().EntityID())
			})
			for _, e := range ents {
				var raw any
				if r := e.(baseEntity).rawConfig(); r != nil {
					raw = r
				}
				_ = cf.Set(e.EntityBase().EntityID(), raw)
			}
			if g, w := normalize(t, cf), pyval.Repr(fromJSON(t, gs.Configs)); g != w {
				t.Errorf("%s: configs\n got %s\nwant %s", where, g, w)
			}
		}
	}
	check("setup", gc.Steps[0], "", nil)
	for _, gs := range gc.Steps[1:] {
		var step struct {
			Call     []json.RawMessage
			Spawn    []json.RawMessage
			Response bool
			Advance  float64
			Reload   *string
		}
		if err := json.Unmarshal(gs.Step, &step); err != nil {
			t.Fatal(err)
		}
		hctx := &core.Context{ID: goldenCtx}
		call := func(ctx context.Context, parts []json.RawMessage, o core.CallOptions) (*pyval.Dict, error) {
			var domain, service string
			_ = json.Unmarshal(parts[0], &domain)
			_ = json.Unmarshal(parts[1], &service)
			o.Blocking, o.Context = true, hctx
			return h.Services.Call(ctx, domain, service, fromJSON(t, parts[2]).(*pyval.Dict), o)
		}
		var stepErr error
		var resp *pyval.Dict
		switch {
		case step.Call != nil:
			resp, stepErr = call(ctx, step.Call, core.CallOptions{ReturnResponse: step.Response})
		case step.Spawn != nil:
			h.Go(ctx, func(ctx context.Context) { _, _ = call(ctx, step.Spawn, core.CallOptions{}) })
		case step.Advance != 0:
			clk.Advance(time.Duration(step.Advance * float64(time.Second)))
		case step.Reload != nil:
			write(*step.Reload)
			_, stepErr = h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true, Context: hctx})
		}
		h.BlockTillDone()
		var errText string
		if sv, ok := errors.AsType[*core.ServiceValidationError](stepErr); ok {
			errText = "ServiceValidationError: " + sv.TranslationKey
		} else if _, ok := errors.AsType[*core.ServiceNotFound](stepErr); ok {
			errText = "ServiceNotFound: service_not_found"
		} else if _, ok := errors.AsType[*schema.Invalid](stepErr); ok {
			errText = "MultipleInvalid: " + stepErr.Error()
		} else if stepErr != nil {
			errText = stepErr.Error()
		}
		check(string(gs.Step), gs, errText, resp)
	}
	h.Stop(ctx)
}
