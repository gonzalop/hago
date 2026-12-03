package templatecomp

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
)

func setupTriggerTest(t *testing.T, yamlContent string) (*core.Hass, *core.ManualClock, *entity.Manager, *registry.Registries, *Integration, *capture, func(string)) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, config.YAMLFile)
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(yamlContent)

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
	env := template.NewProductionEnv(h, testConfig{}, m)
	eng := script.Shared(h)
	eng.SetEntities(reg.Entities)
	eng.SetManager(m)
	eng.SetConfig(testConfig{})
	eng.SetCV(acv.New(env))
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := Setup(context.Background(), Options{Entities: m, Templates: env, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Stop(context.Background()) })
	return h, clk, m, reg, in, logs, write
}

func TestTriggerConcurrentActionsReloadAndShutdown(t *testing.T) {
	h, clk, _, _, _, logs, write := setupTriggerTest(t, `
template:
  - triggers:
      - trigger: event
        event_type: my_event
    actions:
      - delay: "00:00:05"
      - variables:
          fetched: "{{ trigger.event.data.value }}"
    sensor:
      - name: Delayed
        state: "{{ fetched }}"
`)
	h.Start()
	logs.take()

	// Fire first event: waits in 5s delay.
	if err := h.Bus.Fire("my_event", pyval.DictOf("value", "first"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	if st := h.States.Get("sensor.delayed"); st == nil || st.State != core.StateUnknown {
		t.Fatalf("sensor.delayed before delay = %v, want unknown", st)
	}

	// Second concurrent trigger refused by single mode.
	if err := h.Bus.Fire("my_event", pyval.DictOf("value", "second"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	gotLogs := logs.take()
	if !slices.ContainsFunc(gotLogs, func(s string) bool { return strings.Contains(s, "Already running") }) {
		t.Fatalf("expected Already running log, got %v", gotLogs)
	}

	// First delay completes.
	clk.Advance(5 * time.Second)
	h.BlockTillDone()
	if st := h.States.Get("sensor.delayed"); st == nil || st.State != "first" {
		t.Fatalf("sensor.delayed after delay = %v, want first", st)
	}

	// Start another delayed run, then reload while it's in flight.
	if err := h.Bus.Fire("my_event", pyval.DictOf("value", "stale"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	write(`
template:
  - triggers:
      - trigger: event
        event_type: new_event
    actions:
      - delay: "00:00:05"
      - variables:
          fetched: "{{ trigger.event.data.value }}"
    sensor:
      - name: Delayed
        state: "{{ fetched }}"
`)
	if _, err := h.Services.Call(context.Background(), Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second)
	h.BlockTillDone()
	// Old delayed script was cancelled without clobbering restored "first"; old event unsubscribed.
	if st := h.States.Get("sensor.delayed"); st == nil || st.State != "first" {
		t.Fatalf("sensor.delayed after reload = %q, want \"first\"", st.State)
	}
	if err := h.Bus.Fire("my_event", pyval.DictOf("value", "ignored"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second)
	h.BlockTillDone()
	if st := h.States.Get("sensor.delayed"); st == nil || st.State != "first" {
		t.Fatalf("old event still active: %v", st)
	}

	// New event triggers, and Stop cancels in-flight script cleanly.
	if err := h.Bus.Fire("new_event", pyval.DictOf("value", "shut"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	h.Stop(context.Background())
}

func TestTriggerWithoutContextClearsContext(t *testing.T) {
	h, clk, _, _, _, _, _ := setupTriggerTest(t, `
template:
  - triggers:
      - trigger: event
        event_type: test_event
        id: with_context
      - trigger: time_pattern
        seconds: "/1"
        id: without_context
    sensor:
      - name: Ctx Sensor
        state: "{{ trigger.id }}"
`)
	h.Start()

	uctx := core.NewContext("test_user", "")
	if err := h.Bus.Fire("test_event", nil, core.OriginLocal, uctx); err != nil {
		t.Fatal(err)
	}
	st := h.States.Get("sensor.ctx_sensor")
	if st == nil || st.State != "with_context" || st.Context.ID != uctx.ID {
		t.Fatalf("got state=%v, want with_context & uctx %q", st, uctx.ID)
	}

	clk.Advance(time.Second)
	h.BlockTillDone()
	st = h.States.Get("sensor.ctx_sensor")
	if st == nil || st.State != "without_context" || st.Context.ID == uctx.ID || st.Context.UserID != "" {
		t.Fatalf("context not cleared after time_pattern: state=%v ctx=%+v", st, st.Context)
	}
}

func TestTriggerErrorsAndFormatWarnings(t *testing.T) {
	// Invalid trigger_variables (limited template) and variables errors with entity id / rename / empty.
	h, _, _, reg, _, logs, _ := setupTriggerTest(t, `
template:
  - trigger_variables:
      bad: "{{ states('sensor.foo') }}"
    triggers:
      - trigger: event
        event_type: bad_tv
    sensor:
      - name: Never
        state: "ok"
  - triggers:
      - trigger: event
        event_type: err_no_ent
    variables:
      a: "{{ 'x' * 1.5 }}"
  - triggers:
      - trigger: event
        event_type: err_with_ent
    variables:
      a: "{{ 'x' * 1.5 }}"
    sensor:
      - name: Renamed
        unique_id: uid_ren
        state: "{{ a }}"
  - triggers:
      - trigger: event
        event_type: bad_sec_actions
    actions:
      - condition: bogus
  - triggers:
      - trigger: event
        event_type: ent_bad_cond
    sensor:
      - name: Bad Cond
        state: "1"
        conditions:
          - condition: bogus
  - switch:
      - default_entity_id: switch.custom_sw
        state: "true"
        turn_on:
          - condition: bogus
        turn_off: []
  - actions:
      - event: orphan
`)
	_ = h
	h.Start()
	startLogs := logs.take()
	// Check section/entity setup errors and warnings occurred.
	if !slices.ContainsFunc(startLogs, func(s string) bool { return strings.Contains(s, "Error rendering trigger variables:") }) {
		t.Fatalf("missing trigger_variables error in %v", startLogs)
	}
	if !slices.ContainsFunc(startLogs, func(s string) bool {
		return strings.Contains(s, "Invalid template configuration found, trigger option is missing matching domain")
	}) {
		t.Fatalf("missing trigger format warning in %v", startLogs)
	}
	if !slices.ContainsFunc(startLogs, func(s string) bool {
		return strings.Contains(s, "Invalid template configuration found, action option requires a trigger")
	}) {
		t.Fatalf("missing action format warning in %v", startLogs)
	}
	if !slices.ContainsFunc(startLogs, func(s string) bool { return strings.Contains(s, "The condition for Bad Cond failed to setup:") }) {
		t.Fatalf("missing entity condition error in %v", startLogs)
	}
	if !slices.ContainsFunc(startLogs, func(s string) bool {
		return strings.Contains(s, "The 'turn_on' actions for custom_sw failed to setup:")
	}) {
		t.Fatalf("missing entity action error in %v", startLogs)
	}

	// Section without entities logs "Error rendering variables: ..."
	if err := h.Bus.Fire("err_no_ent", nil, core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	l1 := logs.take()
	if !slices.ContainsFunc(l1, func(s string) bool { return strings.Contains(s, "Error rendering variables: ") }) {
		t.Fatalf("expected variables error without entities, got %v", l1)
	}

	// Entity renamed via registry -> error logs new entity_id.
	if _, err := reg.Entities.UpdateEntity("sensor.renamed", registry.EntityUpdate{NewEntityID: registry.Set("sensor.custom_renamed")}); err != nil {
		t.Fatal(err)
	}
	if err := h.Bus.Fire("err_with_ent", nil, core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	l2 := logs.take()
	if !slices.ContainsFunc(l2, func(s string) bool {
		return strings.Contains(s, "Error rendering variables for sensor.custom_renamed: ")
	}) {
		t.Fatalf("expected variables error for sensor.custom_renamed, got %v", l2)
	}
}

func TestTriggerSectionBadActionsSkipped(t *testing.T) {
	h, _, _, _, _, logs, _ := setupTriggerTest(t, `
template:
  - unique_id: bad_sec
    triggers:
      - trigger: event
        event_type: ev
    actions:
      - condition: bogus
    sensor:
      - name: Skipped
        state: "1"
`)
	h.Start()
	gotLogs := logs.take()
	if !slices.ContainsFunc(gotLogs, func(s string) bool {
		return strings.Contains(s, "The 'actions' for template section with unique_id: bad_sec failed to setup:")
	}) {
		t.Fatalf("expected actions setup error, got %v", gotLogs)
	}
	if st := h.States.Get("sensor.skipped"); st != nil {
		t.Fatalf("entity in failed section should not exist: %v", st)
	}
}

func TestTriggerBlueprintAndCheckConfig(t *testing.T) {
	dir := t.TempDir()
	bpDir := filepath.Join(dir, "blueprints", "template")
	if err := os.MkdirAll(bpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bpYAML := `blueprint:
  name: Trig BP
  domain: template
  input:
    ev:
      selector:
        text:
variables:
  tag: from_bp
triggers:
  - trigger: event
    event_type: !input ev
actions:
  - variables:
      msg: "{{ tag }}:{{ trigger.event.data.v }}"
sensor:
  - state: "{{ msg }}"
`
	if err := os.WriteFile(filepath.Join(bpDir, "trig.yaml"), []byte(bpYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `
template:
  - name: BP Trig
    unique_id: bp_trig_uid
    use_blueprint:
      path: trig.yaml
      input:
        ev: bp_go
`
	if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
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
	env := template.NewProductionEnv(h, testConfig{}, m)
	eng := script.Shared(h)
	eng.SetEntities(reg.Entities)
	eng.SetManager(m)
	eng.SetConfig(testConfig{})
	eng.SetCV(acv.New(env))
	load := func() (*config.Config, error) { return config.Load(dir, log) }
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}

	// Check should accept trigger section without unsupported-triggers message.
	secs, msgs := Check(env, cfg)
	if len(secs) != 1 || len(msgs) != 0 {
		t.Fatalf("Check got secs=%d msgs=%v, want 1 & empty", len(secs), msgs)
	}

	in, err := Setup(context.Background(), Options{Entities: m, Templates: env, Config: cfg, Load: load})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(context.Background())
	h.Start()

	if got := in.withBlueprint("trig.yaml"); !slices.Equal(got, []string{"sensor.bp_trig"}) {
		t.Fatalf("withBlueprint = %v, want [sensor.bp_trig]", got)
	}
	if err := h.Bus.Fire("bp_go", pyval.DictOf("v", "ok"), core.OriginLocal, nil); err != nil {
		t.Fatal(err)
	}
	if st := h.States.Get("sensor.bp_trig"); st == nil || st.State != "from_bp:ok" {
		t.Fatalf("sensor.bp_trig = %v, want from_bp:ok", st)
	}
}
