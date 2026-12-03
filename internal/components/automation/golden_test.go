package automation

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

const goldenCtx = "01J0000000000000000000000A"

type goldenStep struct {
	Step    json.RawMessage
	Error   string
	Status  int
	Body    json.RawMessage
	File    *string
	Logs    []string
	Events  json.RawMessage
	States  json.RawMessage
	Issues  json.RawMessage
	Configs json.RawMessage
}

type goldenCase struct {
	Name, YAML string
	Files      map[string]string
	Restore    [][]json.RawMessage
	Steps      []goldenStep
}

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

// capture collects warnings and errors as "LEVEL logger: message", the
// config dir as <config>; a record without a logger attribute is
// "LEVEL ?: message" and matches any logger.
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

// uuidID is an id the automation editor made (uuid4().hex).
var uuidID = regexp.MustCompile(`id: [0-9a-f]{32}\n`)

// serviceNotFound is the message of ServiceNotFound; HA's goldens have
// its translation key (no translations are loaded there).
var serviceNotFound = regexp.MustCompile(`Action \S+ not found$`)

// logsMatch compares logs, a "?" logger matching any.
func logsMatch(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		got[i] = serviceNotFound.ReplaceAllString(got[i], "service_not_found")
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

// TestGolden replays testdata/golden/automation/component.json
// (tools/golden/run.sh automation).
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/automation/component.json")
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
	return pyval.Repr(fromJSON(t, json.RawMessage(mustJSON(t, jsonable(v)))))
}

var domains = []string{Domain, scriptcomp.Domain}

func replay(t *testing.T, gc goldenCase) {
	dir := t.TempDir()
	path := filepath.Join(dir, config.YAMLFile)
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(config.YAMLFile, gc.YAML)
	for name, content := range gc.Files {
		write(name, content)
	}
	if gc.Restore != nil {
		writeRestoreState(t, dir, gc)
	}
	logs := &capture{dir: dir}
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
	for _, typ := range []string{"test_event", EventAutomationTriggered, EventAutomationReloaded} {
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
			isCtx := ev.Context != nil && ev.Context.ID == goldenCtx
			isParent := ev.Context != nil && ev.Context.ParentID == goldenCtx
			mu.Lock()
			events = append(events, pyval.DictOf("type", ev.Type, "data", data, "ctx", isCtx, "parent", isParent))
			mu.Unlock()
		}, nil)
	}
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a, err := Setup(ctx, Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	views := map[string]*configedit.View{Domain: a.Editor(reg.Entities)}
	if scriptcomp.HasConfig(cfg) {
		s, err := scriptcomp.Setup(ctx, scriptcomp.Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load})
		if err != nil {
			t.Fatal(err)
		}
		views[scriptcomp.Domain] = s.Editor(reg.Entities)
	}
	h.Start()
	h.BlockTillDone()

	check := func(where string, gs goldenStep, errText string, status int, body any, file *string) {
		t.Helper()
		if errText != gs.Error {
			t.Errorf("%s: error %q, want %q", where, errText, gs.Error)
		}
		if status != gs.Status {
			t.Errorf("%s: status %d, want %d", where, status, gs.Status)
		}
		if gs.Body != nil {
			if got, want := normalize(t, body), pyval.Repr(fromJSON(t, gs.Body)); got != want {
				t.Errorf("%s: body %s, want %s", where, got, want)
			}
		}
		if file != nil {
			s := uuidID.ReplaceAllString(*file, "id: <uuid>\n")
			file = &s
		}
		if gs.File != nil {
			s := uuidID.ReplaceAllString(*gs.File, "id: <uuid>\n")
			gs.File = &s
		}
		if (file == nil) != (gs.File == nil) || file != nil && *file != *gs.File {
			g, w := "<none>", "<none>"
			if file != nil {
				g = *file
			}
			if gs.File != nil {
				w = *gs.File
			}
			t.Errorf("%s: file\n got %s\nwant %s", where, g, w)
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
			if slices.Contains(domains, x.Domain) {
				_ = st.Set(x.EntityID, pyval.DictOf("state", x.State, "attributes", x.Attributes))
			}
		}
		if g, w := normalize(t, st), pyval.Repr(fromJSON(t, gs.States)); g != w {
			// Report the entities that differ.
			wd, _ := fromJSON(t, gs.States).(*pyval.Dict)
			gd := fromJSON(t, json.RawMessage(mustJSON(t, jsonable(st)))).(*pyval.Dict)
			keys := map[any]bool{}
			for _, d := range []*pyval.Dict{gd, wd} {
				for i := range d.Len() {
					k, _ := d.At(i)
					if keys[k] {
						continue
					}
					keys[k] = true
					gv, _ := gd.Get(k)
					wv, _ := wd.Get(k)
					if pyval.Repr(gv) != pyval.Repr(wv) {
						t.Errorf("%s: state of %s\n got %s\nwant %s", where, k, pyval.Repr(gv), pyval.Repr(wv))
					}
				}
			}
		}
		issues := pyval.NewList()
		for _, is := range reg.Issues.List() {
			if !slices.Contains(domains, is.Domain) || !is.Active {
				continue
			}
			issues.Items = append(issues.Items, pyval.DictOf("domain", is.Domain, "issue_id", is.IssueID,
				"translation_key", *is.TranslationKey, "severity", *is.Severity, "is_fixable", *is.IsFixable,
				"placeholders", is.TranslationPlaceholders))
		}
		slices.SortFunc(issues.Items, func(a, b any) int {
			key := func(x any) string {
				d, _ := x.(*pyval.Dict).GetStr("domain")
				id, _ := x.(*pyval.Dict).GetStr("issue_id")
				return pyval.Str(d) + "\x00" + pyval.Str(id)
			}
			return strings.Compare(key(a), key(b))
		})
		if g, w := normalize(t, issues), pyval.Repr(fromJSON(t, gs.Issues)); g != w {
			t.Errorf("%s: issues\n got %s\nwant %s", where, g, w)
		}
		if gs.Configs != nil {
			cf := pyval.NewDict()
			ents := a.comp.Entities()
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
	check("setup", gc.Steps[0], "", 0, nil, nil)
	for _, gs := range gc.Steps[1:] {
		var step struct {
			Call    []json.RawMessage
			Spawn   []json.RawMessage
			Fire    []json.RawMessage
			Set     []string
			Advance float64
			Reload  *string
			ID      *string
			Edit    []json.RawMessage
		}
		if err := json.Unmarshal(gs.Step, &step); err != nil {
			t.Fatal(err)
		}
		hctx := &core.Context{ID: goldenCtx}
		call := func(ctx context.Context, parts []json.RawMessage) error {
			var domain, service string
			_ = json.Unmarshal(parts[0], &domain)
			_ = json.Unmarshal(parts[1], &service)
			_, err := h.Services.Call(ctx, domain, service, fromJSON(t, parts[2]).(*pyval.Dict), core.CallOptions{Blocking: true, Context: hctx})
			return err
		}
		var stepErr error
		var status int
		var body any
		var file *string
		switch {
		case step.Call != nil:
			stepErr = call(ctx, step.Call)
		case step.Spawn != nil:
			h.Go(ctx, func(ctx context.Context) { _ = call(ctx, step.Spawn) })
		case step.Fire != nil:
			var typ string
			_ = json.Unmarshal(step.Fire[0], &typ)
			_ = h.Bus.Fire(typ, fromJSON(t, step.Fire[1]).(*pyval.Dict), core.OriginLocal, hctx)
		case step.Set != nil:
			_ = h.States.Set(step.Set[0], step.Set[1], nil, core.SetOptions{Context: hctx})
		case step.Advance != 0:
			clk.Advance(time.Duration(step.Advance * float64(time.Second)))
		case step.Reload != nil:
			if err := os.WriteFile(path, []byte(*step.Reload), 0o600); err != nil {
				t.Fatal(err)
			}
			data := pyval.NewDict()
			if step.ID != nil {
				_ = data.Set("id", *step.ID)
			}
			_, stepErr = h.Services.Call(ctx, Domain, "reload", data, core.CallOptions{Blocking: true, Context: hctx})
		case step.Edit != nil:
			var viewName, method, key string
			var reqBody *string
			_ = json.Unmarshal(step.Edit[0], &viewName)
			_ = json.Unmarshal(step.Edit[1], &method)
			_ = json.Unmarshal(step.Edit[2], &key)
			_ = json.Unmarshal(step.Edit[3], &reqBody)
			v := views[viewName]
			var err error
			switch method {
			case "GET":
				status, body, err = v.Get(h, key)
			case "POST":
				status, body, err = v.Post(h, key, strings.NewReader(*reqBody))
			case "DELETE":
				status, body, err = v.Delete(h, key)
			}
			if err != nil {
				t.Fatal(err)
			}
			h.BlockTillDone()
			if b, err := os.ReadFile(v.File(h)); err == nil {
				s := string(b)
				file = &s
			}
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
		check(string(gs.Step), gs, errText, status, body, file)
	}
	h.Stop(ctx)
}
