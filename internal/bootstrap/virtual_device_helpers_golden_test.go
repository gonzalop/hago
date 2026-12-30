package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type vdhGoldenFile struct {
	Cases []vdhGoldenCase `json:"cases"`
}

type vdhGoldenCase struct {
	Helper         string         `json:"helper"`
	Name           string         `json:"name"`
	Title          string         `json:"title,omitempty"`
	SwitchEntityID string         `json:"switch_entity_id,omitempty"`
	TargetDomain   string         `json:"target_domain,omitempty"`
	Invert         bool           `json:"invert,omitempty"`
	Config         map[string]any `json:"config,omitempty"`
	Heater         string         `json:"heater,omitempty"`
	Switch         string         `json:"switch,omitempty"`
	Sensor         string         `json:"sensor,omitempty"`
	Target         string         `json:"target"`
	Steps          []vdhStep      `json:"steps"`
}

type vdhStep struct {
	Op      string         `json:"op"`
	State   string         `json:"state,omitempty"`
	Domain  string         `json:"domain,omitempty"`
	Service string         `json:"service,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
	Result  *vdhSnap       `json:"result"`
	Switch  *vdhSnap       `json:"switch"`
}

type vdhSnap struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

func registerTestSwitchServices(h *core.Hass, switchEntityID, initial string) {
	friendly := strings.ReplaceAll(strings.TrimPrefix(switchEntityID, "switch."), "_", " ")
	parts := strings.Fields(friendly)
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	h.States.Set(switchEntityID, initial, pyval.DictOf("friendly_name", strings.Join(parts, " ")), core.SetOptions{})

	reg := func(svc, targetState string) {
		h.Services.Register("switch", svc, &core.Service{
			Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				var eids []string
				switch v := call.Data.Value("entity_id").(type) {
				case string:
					eids = []string{v}
				case *pyval.List:
					for _, item := range v.Items {
						if s, ok := item.(string); ok {
							eids = append(eids, s)
						}
					}
				}
				for _, eid := range eids {
					var attrs *pyval.Dict
					if old := h.States.Get(eid); old != nil && old.Attributes != nil {
						attrs = old.Attributes.Copy()
					}
					h.States.Set(eid, targetState, attrs, core.SetOptions{Context: call.Context})
				}
				return nil, nil
			},
		})
	}
	reg("turn_on", "on")
	reg("turn_off", "off")
}

func compareVDHSnap(t *testing.T, label string, got *core.State, want *vdhSnap) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("%s: got state %q, want nil", label, got.State)
		}
		return
	}
	if got == nil {
		t.Fatalf("%s: got nil state, want %q", label, want.State)
	}
	if got.State != want.State {
		t.Fatalf("%s: state = %q, want %q (got attrs=%v)", label, got.State, want.State, got.Attributes)
	}
	gotAttrs := make(map[string]any)
	if got.Attributes != nil {
		for _, k := range got.Attributes.Keys() {
			ks, _ := k.(string)
			v, _ := got.Attributes.Get(k)
			gotAttrs[ks] = normalizeAttr(v)
		}
	}
	for k, wv := range want.Attributes {
		gv, ok := gotAttrs[k]
		if !ok {
			t.Errorf("%s: missing attr %q (want %v, got attrs=%v)", label, k, wv, gotAttrs)
			continue
		}
		if !vdhValuesEqual(gv, wv) {
			t.Errorf("%s: attr %q = %#v (%T), want %#v (%T)", label, k, gv, gv, wv, wv)
		}
	}
	for k, gv := range gotAttrs {
		if _, ok := want.Attributes[k]; !ok {
			t.Errorf("%s: unexpected extra attr %q = %#v", label, k, gv)
		}
	}
}

func vdhValuesEqual(a, b any) bool {
	af, aok := a.(float64)
	bf, bok := b.(float64)
	if aok && bok {
		return math.Abs(af-bf) <= 1e-6
	}
	return reflect.DeepEqual(a, b)
}

func toPyvalMap(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		switch x := v.(type) {
		case float64:
			if x == math.Trunc(x) {
				d.Set(k, int64(x))
			} else {
				d.Set(k, x)
			}
		default:
			d.Set(k, x)
		}
	}
	return d
}

func TestVirtualDeviceHelpersGolden(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "testdata", "golden", "virtual_device_helpers", "cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf vdhGoldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("parse golden: %v", err)
	}
	if len(gf.Cases) == 0 {
		t.Fatal("no golden cases")
	}

	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	for _, tc := range gf.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			dir := t.TempDir()
			var cfgYAML string
			switch tc.Helper {
			case "generic_thermostat":
				b, err := json.Marshal(map[string]any{"climate": []any{tc.Config}})
				if err != nil {
					t.Fatalf("marshal yaml: %v", err)
				}
				cfgYAML = string(b) + "\n"
			case "generic_hygrostat":
				b, err := json.Marshal(map[string]any{"generic_hygrostat": []any{tc.Config}})
				if err != nil {
					t.Fatalf("marshal yaml: %v", err)
				}
				cfgYAML = string(b) + "\n"
			default:
				cfgYAML = "{}\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(cfgYAML), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			fc := core.NewManualClock(baseTime)
			in, err := Start(Options{
				ConfigDir:  dir,
				HTTP:       true,
				HTTPListen: "127.0.0.1:0",
				Offline:    true,
				Clock:      fc,
				Timers:     fc,
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer in.Stop(context.Background())

			switchID := tc.SwitchEntityID
			if switchID == "" {
				switchID = tc.Heater
			}
			if switchID == "" {
				switchID = tc.Switch
			}
			registerTestSwitchServices(in.Hass, switchID, "off")
			in.Hass.BlockTillDone()

			if tc.Helper == "switch_as_x" {
				res, err := in.ConfigEntries.Flows().Init("switch_as_x", pyval.DictOf("source", "user"), nil)
				if err != nil {
					t.Fatalf("switch_as_x flow init: %v", err)
				}
				res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
					"entity_id", tc.SwitchEntityID,
					"invert", tc.Invert,
					"target_domain", tc.TargetDomain,
				))
				if err != nil {
					t.Fatalf("switch_as_x flow configure: %v", err)
				}
				if res.Type != flow.CreateEntry {
					t.Fatalf("switch_as_x flow type = %q, want create_entry", res.Type)
				}
				in.ConfigEntries.Wait()
				in.Hass.BlockTillDone()
			}

			for i, st := range tc.Steps {
				switch st.Op {
				case "init":
					// already initialized
				case "set_switch":
					in.Hass.States.Set(switchID, st.State, pyval.DictOf("friendly_name", tc.Title), core.SetOptions{})
					in.Hass.BlockTillDone()
				case "set_sensor":
					unit := "°C"
					if tc.Helper == "generic_hygrostat" {
						unit = "%"
					}
					in.Hass.States.Set(tc.Sensor, st.State, pyval.DictOf("unit_of_measurement", unit), core.SetOptions{})
					in.Hass.BlockTillDone()
				case "service":
					data := toPyvalMap(st.Data)
					data.Set("entity_id", tc.Target)
					if _, err := in.Hass.Services.Call(
						context.Background(),
						st.Domain,
						st.Service,
						data,
						core.CallOptions{Blocking: true},
					); err != nil {
						t.Fatalf("step %d (%s.%s): %v", i, st.Domain, st.Service, err)
					}
					in.Hass.BlockTillDone()
				default:
					t.Fatalf("unknown op %q", st.Op)
				}
				compareVDHSnap(t, fmt.Sprintf("step[%d:%s] target", i, st.Op), in.Hass.States.Get(tc.Target), st.Result)
				compareVDHSnap(t, fmt.Sprintf("step[%d:%s] switch", i, st.Op), in.Hass.States.Get(switchID), st.Switch)
			}
		})
	}
}

func TestSwitchAsXFlowHideOptionsAndRemove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	// Register a switch in entity registry so hiding/unhiding can be verified.
	sugObjID := "garage_relay"
	origName := "Garage Relay"
	ent, err := in.Registries.Entities.GetOrCreate("switch", "demo", "plug_1", registry.EntityCreate{
		SuggestedObjectID: registry.Set[*string](&sugObjID),
		OriginalName:      registry.Set[*string](&origName),
	})
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	registerTestSwitchServices(in.Hass, ent.EntityID, "off")

	res, err := in.ConfigEntries.Flows().Init("switch_as_x", pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"entity_id", ent.EntityID,
		"invert", false,
		"target_domain", "cover",
	))
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("type = %q, want create_entry", res.Type)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()

	// Wrapped switch should now be hidden by integration.
	updated := in.Registries.Entities.Get(ent.EntityID)
	if updated == nil || updated.HiddenBy == nil || *updated.HiddenBy != registry.EntityHiddenIntegration {
		t.Fatalf("expected wrapped switch hidden_by=integration, got %+v", updated)
	}

	// Cover should be closed (switch is off, invert=false).
	if st := in.Hass.States.Get("cover.garage_relay"); st == nil || st.State != "closed" {
		t.Fatalf("cover state = %v, want closed", st)
	}

	// Options flow: flip invert to true and reload.
	entries := in.ConfigEntries.Entries("switch_as_x", false, false)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	optRes, err := in.ConfigEntries.OptionsFlows().Init(entries[0].EntryID, pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Options Init: %v", err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf("invert", true))
	if err != nil {
		t.Fatalf("Options Configure: %v", err)
	}
	if optRes.Type != flow.CreateEntry {
		t.Fatalf("options type = %q, want create_entry", optRes.Type)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()

	// With invert=true and switch off, cover should now be open.
	if st := in.Hass.States.Get("cover.garage_relay"); st == nil || st.State != "open" {
		t.Fatalf("inverted cover state = %v, want open", st)
	}

	// Remove config entry -> wrapped switch should be unhidden.
	if _, err := in.ConfigEntries.Remove(context.Background(), entries[0].EntryID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	afterRemove := in.Registries.Entities.Get(ent.EntityID)
	if afterRemove == nil || afterRemove.HiddenBy != nil {
		t.Fatalf("expected wrapped switch unhidden after remove, got %+v", afterRemove)
	}
}

func TestGenericThermostatFlowValidationAndReload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "configuration.yaml")
	yaml1 := `climate:
  - platform: generic_thermostat
    name: Study Heater
    heater: switch.study_heater
    target_sensor: sensor.study_temp
    target_temp: 20.0
    initial_hvac_mode: heat
`
	if err := os.WriteFile(cfgPath, []byte(yaml1), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	registerTestSwitchServices(in.Hass, "switch.study_heater", "off")
	in.Hass.States.Set("sensor.study_temp", "19.0", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	in.Hass.BlockTillDone()

	// Verify YAML reload service updates target_temp.
	yaml2 := `climate:
  - platform: generic_thermostat
    name: Study Heater
    heater: switch.study_heater
    target_sensor: sensor.study_temp
    target_temp: 23.0
    initial_hvac_mode: heat
`
	if err := os.WriteFile(cfgPath, []byte(yaml2), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Hass.Services.Call(context.Background(), "generic_thermostat", "reload", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("generic_thermostat.reload: %v", err)
	}
	in.Hass.BlockTillDone()
	st := in.Hass.States.Get("climate.study_heater")
	if st == nil || st.Attributes.Value("temperature") != 23.0 {
		t.Fatalf("after reload state = %v, want temperature=23.0", st)
	}

	// Config flow validation: min_temp > max_temp rejected.
	res, err := in.ConfigEntries.Flows().Init("generic_thermostat", pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Thermo",
		"ac_mode", false,
		"target_sensor", "sensor.study_temp",
		"heater", "switch.study_heater",
		"cold_tolerance", 0.3,
		"hot_tolerance", 0.3,
		"min_temp", 25.0,
		"max_temp", 20.0,
	))
	if err != nil {
		t.Fatalf("Configure invalid min/max: %v", err)
	}
	if res.Type != flow.Form {
		t.Fatalf("expected form error on min_temp > max_temp, got %q", res.Type)
	}
	if res.Errors == nil || res.Errors.Str("base") != "min_max_temp" {
		t.Fatalf("expected base=min_max_temp, got %v", res.Errors)
	}

	// Valid step 1 -> step 2 (presets) -> create_entry.
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Thermo",
		"ac_mode", false,
		"target_sensor", "sensor.study_temp",
		"heater", "switch.study_heater",
		"cold_tolerance", 0.3,
		"hot_tolerance", 0.3,
		"min_temp", 10.0,
		"max_temp", 30.0,
	))
	if err != nil {
		t.Fatalf("Configure step 1: %v", err)
	}
	if res.StepID != "presets" {
		t.Fatalf("step_id = %q, want presets", res.StepID)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf("away_temp", 16.0))
	if err != nil {
		t.Fatalf("Configure step 2: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("type = %q, want create_entry", res.Type)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()

	if st := in.Hass.States.Get("climate.ui_thermo"); st == nil {
		t.Fatal("climate.ui_thermo not created")
	}
}

func TestGenericHygrostatFlowAndCheckConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	yamlCfg := `generic_hygrostat:
  - name: Bath Fan
    humidifier: switch.bath_fan
    target_sensor: sensor.bath_humidity
    device_class: dehumidifier
    target_humidity: 55
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	res := checkconfig.Check(dir, nil)
	if len(res.Errors) > 0 {
		t.Fatalf("checkconfig errors: %+v", res.Errors)
	}

	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	registerTestSwitchServices(in.Hass, "switch.bath_fan", "off")
	in.Hass.States.Set("sensor.bath_humidity", "60", pyval.DictOf("unit_of_measurement", "%"), core.SetOptions{})
	in.Hass.BlockTillDone()

	if st := in.Hass.States.Get("humidifier.bath_fan"); st == nil || st.Attributes.Value("device_class") != "dehumidifier" {
		t.Fatalf("humidifier.bath_fan state = %v", st)
	}

	// Config flow + options flow reload.
	flowRes, err := in.ConfigEntries.Flows().Init("generic_hygrostat", pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	flowRes, err = in.ConfigEntries.Flows().Configure(flowRes.FlowID, pyval.DictOf(
		"name", "UI Hygro",
		"device_class", "humidifier",
		"target_sensor", "sensor.bath_humidity",
		"humidifier", "switch.bath_fan",
		"dry_tolerance", 3.0,
		"wet_tolerance", 3.0,
	))
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if flowRes.Type != flow.CreateEntry {
		t.Fatalf("type = %q, want create_entry", flowRes.Type)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()

	if st := in.Hass.States.Get("humidifier.ui_hygro"); st == nil || st.Attributes.Value("device_class") != "humidifier" {
		t.Fatalf("humidifier.ui_hygro state = %v", st)
	}

	entries := in.ConfigEntries.Entries("generic_hygrostat", false, false)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	optRes, err := in.ConfigEntries.OptionsFlows().Init(entries[0].EntryID, pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Options Init: %v", err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		"device_class", "dehumidifier",
		"target_sensor", "sensor.bath_humidity",
		"humidifier", "switch.bath_fan",
		"dry_tolerance", 2.0,
		"wet_tolerance", 2.0,
	))
	if err != nil {
		t.Fatalf("Options Configure: %v", err)
	}
	if optRes.Type != flow.CreateEntry {
		t.Fatalf("options type = %q, want create_entry", optRes.Type)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()

	if st := in.Hass.States.Get("humidifier.ui_hygro"); st == nil || st.Attributes.Value("device_class") != "dehumidifier" {
		t.Fatalf("after options reload humidifier.ui_hygro state = %v", st)
	}
}

func TestGenericThermostatOptionsTimersAndRestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	yamlCfg := `climate:
  - platform: generic_thermostat
    name: Cycle Thermo
    heater: switch.cycle_heater
    target_sensor: sensor.cycle_temp
    cold_tolerance: 0.5
    hot_tolerance: 0.5
    min_cycle_duration: "00:05:00"
    max_cycle_duration: "00:15:00"
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(baseTime)
	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true, Clock: clk, Timers: clk})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			in.Stop(context.Background())
		}
	})

	registerTestSwitchServices(in.Hass, "switch.cycle_heater", "off")
	in.Hass.States.Set("sensor.cycle_temp", "19.0", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	in.Hass.BlockTillDone()

	// Set heat mode and target 21.5 -> heater turns on immediately.
	if _, err := in.Hass.Services.Call(context.Background(), "climate", "set_temperature", pyval.DictOf(
		"entity_id", "climate.cycle_thermo",
		"temperature", 21.5,
		"hvac_mode", "heat",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("set_temperature: %v", err)
	}
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.cycle_heater"); st == nil || st.State != "on" {
		t.Fatalf("heater = %v, want on", st)
	}

	// Raise temp above target+hot_tolerance at +2m (< min_cycle_duration 5m) -> stays on.
	clk.Advance(2 * time.Minute)
	in.Hass.States.Set("sensor.cycle_temp", "23.0", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.cycle_heater"); st == nil || st.State != "on" {
		t.Fatalf("heater before min_cycle_duration = %v, want on", st)
	}

	// Advance past min_cycle_duration (+4m -> total 6m) -> scheduled check turns heater off.
	clk.Advance(4 * time.Minute)
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.cycle_heater"); st == nil || st.State != "off" {
		t.Fatalf("heater after min_cycle_duration = %v, want off", st)
	}

	// Drop temp to trigger heating again, then advance past max_cycle_duration (15m) -> auto shut-off.
	in.Hass.States.Set("sensor.cycle_temp", "18.0", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.cycle_heater"); st == nil || st.State != "on" {
		t.Fatalf("heater restarted = %v, want on", st)
	}
	clk.Advance(16 * time.Minute)
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.cycle_heater"); st == nil || st.State != "off" {
		t.Fatalf("heater after max_cycle_duration = %v, want off", st)
	}

	// UI config flow with zero duration succeeds, and options flow switches ac_mode=true.
	res, err := in.ConfigEntries.Flows().Init("generic_thermostat", pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Zero Dur Thermo",
		"ac_mode", false,
		"target_sensor", "sensor.cycle_temp",
		"heater", "switch.cycle_heater",
		"cold_tolerance", 0.3,
		"hot_tolerance", 0.3,
		"min_cycle_duration", pyval.DictOf("hours", int64(0), "minutes", int64(0), "seconds", int64(0)),
	))
	if err != nil || res.StepID != "presets" {
		t.Fatalf("step 1 with zero duration: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.NewDict())
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("step 2: res=%+v err=%v", res, err)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("climate.zero_dur_thermo"); st == nil {
		t.Fatal("climate.zero_dur_thermo failed to load with zero duration")
	}

	entries := in.ConfigEntries.Entries("generic_thermostat", false, false)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	optRes, err := in.ConfigEntries.OptionsFlows().Init(entries[0].EntryID, pyval.DictOf("source", "user"), nil)
	if err != nil || optRes.StepID != "init" {
		t.Fatalf("options init: res=%+v err=%v", optRes, err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		"ac_mode", true,
		"target_sensor", "sensor.cycle_temp",
		"heater", "switch.cycle_heater",
		"cold_tolerance", 0.5,
		"hot_tolerance", 0.5,
	))
	if err != nil || optRes.StepID != "presets" {
		t.Fatalf("options step 1: res=%+v err=%v", optRes, err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.NewDict())
	if err != nil || optRes.Type != flow.CreateEntry {
		t.Fatalf("options step 2: res=%+v err=%v", optRes, err)
	}
	in.ConfigEntries.Wait()
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("climate.zero_dur_thermo"); st == nil {
		t.Fatal("climate.zero_dur_thermo missing after options reload")
	} else if modes, _ := st.Attributes.Value("hvac_modes").(*pyval.List); modes == nil || len(modes.Items) == 0 || modes.Items[0] != "cool" {
		t.Fatalf("after options reload hvac_modes = %v, want [cool, off]", modes)
	}

	// Stop instance and restart to verify RestoreState + ExtraRestoreStateData.
	in.Stop(context.Background())
	stopped = true

	in2, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true, Clock: clk, Timers: clk})
	if err != nil {
		t.Fatalf("Start #2: %v", err)
	}
	defer in2.Stop(context.Background())
	in2.Hass.BlockTillDone()

	restored := in2.Hass.States.Get("climate.cycle_thermo")
	if restored == nil || restored.State != "heat" || restored.Attributes.Value("temperature") != 21.5 {
		t.Fatalf("restored climate.cycle_thermo = %+v, want state=heat temperature=21.5", restored)
	}
}

func TestGenericHygrostatStaleAndRestore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	yamlCfg := `generic_hygrostat:
  - name: Stale Hygro
    humidifier: switch.stale_hum
    target_sensor: sensor.stale_hum_sensor
    target_humidity: 50
    dry_tolerance: 3
    wet_tolerance: 3
    sensor_stale_duration: "00:05:00"
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	baseTime := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(baseTime)
	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true, Clock: clk, Timers: clk})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			in.Stop(context.Background())
		}
	})

	registerTestSwitchServices(in.Hass, "switch.stale_hum", "off")
	in.Hass.States.Set("sensor.stale_hum_sensor", "40", pyval.DictOf("unit_of_measurement", "%"), core.SetOptions{})
	in.Hass.BlockTillDone()

	// Turn on and change target humidity to 62 -> humidifier turns on.
	if _, err := in.Hass.Services.Call(context.Background(), "humidifier", "turn_on", pyval.DictOf("entity_id", "humidifier.stale_hygro"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("turn_on: %v", err)
	}
	if _, err := in.Hass.Services.Call(context.Background(), "humidifier", "set_humidity", pyval.DictOf("entity_id", "humidifier.stale_hygro", "humidity", int64(62)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("set_humidity: %v", err)
	}
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("switch.stale_hum"); st == nil || st.State != "on" {
		t.Fatalf("switch.stale_hum = %v, want on", st)
	}

	// Stop & restart before stale expires -> restores state=on and humidity=62.
	in.Stop(context.Background())
	stopped = true

	in2, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true, Clock: clk, Timers: clk})
	if err != nil {
		t.Fatalf("Start #2: %v", err)
	}
	defer in2.Stop(context.Background())
	registerTestSwitchServices(in2.Hass, "switch.stale_hum", "off")
	in2.Hass.States.Set("sensor.stale_hum_sensor", "40", pyval.DictOf("unit_of_measurement", "%"), core.SetOptions{})
	in2.Hass.BlockTillDone()

	restored := in2.Hass.States.Get("humidifier.stale_hygro")
	if restored == nil || restored.State != "on" || restored.Attributes.Value("humidity") != int64(62) {
		t.Fatalf("restored humidifier.stale_hygro = %+v, want state=on humidity=62", restored)
	}
	if st := in2.Hass.States.Get("switch.stale_hum"); st == nil || st.State != "on" {
		t.Fatalf("switch.stale_hum after restore = %v, want on", st)
	}

	// Advance past sensor_stale_duration (5m) -> emergency shut-off + unavailable.
	clk.Advance(6 * time.Minute)
	in2.Hass.BlockTillDone()
	if st := in2.Hass.States.Get("switch.stale_hum"); st == nil || st.State != "off" {
		t.Fatalf("switch.stale_hum after stale = %v, want off", st)
	}
	if st := in2.Hass.States.Get("humidifier.stale_hygro"); st == nil || st.State != "unavailable" {
		t.Fatalf("humidifier.stale_hygro after stale = %v, want unavailable", st)
	}
}
