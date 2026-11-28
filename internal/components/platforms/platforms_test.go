package platforms_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/persistentnotification"
	"github.com/gonzalop/hago/internal/components/platforms"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

type capture struct {
	mu    sync.Mutex
	lines []string
}

func (c *capture) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *capture) Handle(_ context.Context, r slog.Record) error {
	lv := map[slog.Level]string{slog.LevelWarn: "WARNING", slog.LevelError: "ERROR"}[r.Level]
	c.mu.Lock()
	c.lines = append(c.lines, lv+" "+r.Message)
	c.mu.Unlock()
	return nil
}
func (c *capture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *capture) WithGroup(string) slog.Handler      { return c }

type testConfig struct{}

func (testConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (testConfig) Units() *units.System         { return units.Metric }
func (testConfig) TimeZone() string             { return "US/Pacific" }

type goldenCase struct {
	Name          string
	YAML          string
	Logs          [][3]string
	Issues        json.RawMessage
	Notifications json.RawMessage
	Components    []string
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

// TestGolden replays testdata/golden/platforms/cases.json
// (tools/golden/platform_cases.py, run.sh config). The log lines are
// compared sorted: HA sets the platforms up as concurrent tasks.
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/platforms/cases.json")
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
			if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(gc.YAML), 0o600); err != nil {
				t.Fatal(err)
			}
			logs := &capture{}
			log := slog.New(logs)
			clk := core.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
			h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
			noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
			reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			m := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
			load := func() (*config.Config, error) { return config.Load(dir, log) }
			cfg, err := load()
			if err != nil {
				t.Fatal(err)
			}
			// As bootstrap: the template integration first when it has a
			// section, else when a platform needs it.
			var comps []string
			templateUp := false
			setupTemplate := func() error {
				if templateUp {
					return nil
				}
				templateUp = true
				ti, err := templatecomp.Setup(context.Background(), templatecomp.Options{Entities: m,
					Templates: template.NewProductionEnv(h, testConfig{}, m), Config: cfg, Load: load})
				if err != nil {
					return err
				}
				comps = append(append(comps, templatecomp.Domain), ti.Components...)
				return nil
			}
			if templatecomp.HasConfig(cfg) {
				if err := setupTemplate(); err != nil {
					t.Fatal(err)
				}
			}
			notes := persistentnotification.New(h)
			added, err := platforms.Setup(platforms.Options{Entities: m, Config: cfg, Issues: reg.Issues, Log: log,
				NotifySetupError: notes.NotifySetupError, Template: setupTemplate})
			if err != nil {
				t.Fatal(err)
			}
			comps = append(comps, added...)

			want := make([]string, len(gc.Logs))
			for i, l := range gc.Logs {
				want[i] = l[0] + " " + l[2]
			}
			got := slices.Clone(logs.lines)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("logs:\n got %q\nwant %q", got, want)
			}

			issues := pyval.NewList()
			for _, i := range reg.Issues.List() {
				if i.Domain != "homeassistant" {
					continue
				}
				issues.Items = append(issues.Items, pyval.DictOf("issue_id", i.IssueID, "issue_domain", *i.IssueDomain,
					"is_fixable", i.IsFixable != nil && *i.IsFixable, "learn_more_url", *i.LearnMoreURL, "severity", *i.Severity,
					"translation_key", *i.TranslationKey, "translation_placeholders", i.TranslationPlaceholders))
			}
			// The domains set up concurrently in HA: the issue order varies.
			sortByID := func(l *pyval.List) *pyval.List {
				slices.SortFunc(l.Items, func(a, b any) int {
					x, _ := a.(*pyval.Dict).GetStr("issue_id")
					y, _ := b.(*pyval.Dict).GetStr("issue_id")
					return strings.Compare(x.(string), y.(string))
				})
				return l
			}
			if got, want := dumps(t, sortByID(issues)), dumps(t, sortByID(fromJSON(t, gc.Issues).(*pyval.List))); got != want {
				t.Errorf("issues:\n got %s\nwant %s", got, want)
			}

			gotNotes := pyval.NewDict()
			all := notes.All()
			for i := range all.Len() {
				id, n := all.At(i)
				title, _ := n.(*pyval.Dict).GetStr("title")
				msg, _ := n.(*pyval.Dict).GetStr("message")
				_ = gotNotes.Set(id, pyval.DictOf("title", title, "message", msg))
			}
			if got, want := dumps(t, gotNotes), dumps(t, fromJSON(t, gc.Notifications)); got != want {
				t.Errorf("notifications:\n got %s\nwant %s", got, want)
			}

			var gotComps []string
			for _, c := range comps {
				if strings.Contains(c, ".") || c == templatecomp.Domain || platforms.Domains[c] != nil {
					gotComps = append(gotComps, c)
				}
			}
			slices.Sort(gotComps)
			if !slices.Equal(gotComps, gc.Components) {
				t.Errorf("components:\n got %q\nwant %q", gotComps, gc.Components)
			}
		})
	}
}

// TestSceneHassDomain checks that a scene entry without a platform is a
// homeassistant scene (_hass_domain_validator) validated against its
// PLATFORM_SCHEMA.
func TestSceneHassDomain(t *testing.T) {
	dir := t.TempDir()
	yaml := "scene:\n  - name: Movie\n    entities:\n      light.tv: \"on\"\n  - platform: nope\n"
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, slog.New(&capture{}))
	if err != nil {
		t.Fatal(err)
	}
	entries := platforms.Check(cfg, "scene")
	if len(entries) != 2 || entries[0].Kind != platforms.Valid || entries[0].Platform != "homeassistant" ||
		entries[1].Kind != platforms.NotFound {
		t.Fatalf("entries %+v", entries)
	}
	states, _ := entries[0].Config.GetStr("states")
	l, ok := states.(*pyval.List)
	if !ok || len(l.Items) != 1 {
		t.Fatalf("states %v", states)
	}
	d, ok := l.Items[0].(*pyval.Dict)
	if !ok || pyval.Str(must(d.GetStr("name"))) != "Movie" {
		t.Fatalf("states item %v", l.Items[0])
	}
}

func TestSwitchLightPlatform(t *testing.T) {
	dir := t.TempDir()
	yaml := "light:\n  - platform: switch\n    name: Tree Lights\n    entity_id: switch.tree\n  - platform: switch\n    entity_id: light.not_a_switch\nsensor:\n  - platform: switch\n"
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, slog.New(&capture{}))
	if err != nil {
		t.Fatal(err)
	}
	lightEntries := platforms.Check(cfg, "light")
	if len(lightEntries) != 2 || lightEntries[0].Kind != platforms.Valid || lightEntries[1].Kind != platforms.Invalid {
		t.Fatalf("light entries %+v", lightEntries)
	}
	sensorEntries := platforms.Check(cfg, "sensor")
	if len(sensorEntries) != 1 || sensorEntries[0].Kind != platforms.NoModule {
		t.Fatalf("sensor entries %+v", sensorEntries)
	}
}

func must(v any, _ bool) any { return v }
