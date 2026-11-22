package deviceautomation

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
	"github.com/gonzalop/hago/internal/wsapi"
)

const goldenPath = "../../../testdata/golden/device_automation/cases.json"

type goldenConfig struct{}

func (goldenConfig) Location() (float64, float64) { return 32.87336, -117.22743 }
func (goldenConfig) Elevation() float64           { return 0 }
func (goldenConfig) Units() *units.System         { return units.Metric }
func (goldenConfig) TimeZone() string             { return "UTC" }

type goldenData struct {
	Devices  map[string]string `json:"devices"`
	Entities map[string]string `json:"entities"`
	WSLists  map[string]map[string]struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"ws_lists"`
	WSCaps []struct {
		Name     string          `json:"name"`
		Kind     string          `json:"kind"`
		Payload  json.RawMessage `json:"payload"`
		Response struct {
			Success bool            `json:"success"`
			Result  json.RawMessage `json:"result"`
		} `json:"response"`
	} `json:"ws_caps"`
	Validation []struct {
		Name   string          `json:"name"`
		Kind   string          `json:"kind"`
		Config json.RawMessage `json:"config"`
		Value  json.RawMessage `json:"value"`
		Error  string          `json:"error"`
	} `json:"validation"`
	Triggers     []json.RawMessage `json:"triggers"`
	TriggerSteps []struct {
		Step  []json.RawMessage `json:"step"`
		Fired []struct {
			ID       string `json:"id"`
			Platform string `json:"platform"`
			EntityID string `json:"entity_id"`
			Event    any    `json:"event"`
		} `json:"fired"`
	} `json:"trigger_steps"`
	Conditions []struct {
		Name   string          `json:"name"`
		Config json.RawMessage `json:"config"`
		Result bool            `json:"result"`
	} `json:"conditions"`
	Actions     []json.RawMessage `json:"actions"`
	ActionCalls []struct {
		Domain  string          `json:"domain"`
		Service string          `json:"service"`
		Data    json.RawMessage `json:"data"`
	} `json:"action_calls"`
}

func fromJSON(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func remapIDs(v any, m map[string]string) any {
	switch x := v.(type) {
	case string:
		if r, ok := m[x]; ok {
			return r
		}
		return x
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, remapIDs(it, m))
		}
		return out
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, remapIDs(val, m))
		}
		return out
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

func canonicalSortedDict(d *pyval.Dict) *pyval.Dict {
	keys := make([]string, 0, d.Len())
	for i := range d.Len() {
		k, _ := d.At(i)
		keys = append(keys, pyval.Str(k))
	}
	sort.Strings(keys)
	out := pyval.NewDict()
	for _, k := range keys {
		v, _ := d.GetStr(k)
		if sub, ok := v.(*pyval.Dict); ok {
			v = canonicalSortedDict(sub)
		}
		_ = out.Set(k, v)
	}
	return out
}

func canonicalListSet(v any) []string {
	l, ok := v.(*pyval.List)
	if !ok {
		return []string{pyval.Repr(v)}
	}
	items := make([]string, len(l.Items))
	for i, it := range l.Items {
		if d, ok := it.(*pyval.Dict); ok {
			it = canonicalSortedDict(d)
		}
		items[i] = pyval.Repr(it)
	}
	sort.Strings(items)
	return items
}

func TestDeviceAutomationGolden(t *testing.T) {
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var g goldenData
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(start)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: slog.New(slog.DiscardHandler)})
	entries := map[string]*registry.ConfigEntry{
		"entry_demo": {EntryID: "entry_demo", Domain: "demo", Title: "Demo"},
	}
	reg := registry.New(h, registry.Options{ConfigEntries: fakeConfigEntries(entries)})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	mgr := entity.NewManager(h, reg, entity.Options{})
	am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
	if err != nil {
		t.Fatal(err)
	}
	u, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Build devices and entities matching setup_fixture in device_automation_cases.py.
	gotDevs := map[string]string{}
	for _, key := range []string{"main", "secondary", "sensors"} {
		d, err := reg.Devices.GetOrCreate("entry_demo", registry.DeviceInfo{
			Identifiers: [][2]string{{"demo", key}},
			Name:        registry.Str(key),
		})
		if err != nil {
			t.Fatal(err)
		}
		gotDevs[key] = d.ID
	}

	type entSpec struct {
		domain, objID, devKey, state string
		attrs                        *pyval.Dict
		cat, hidden, disabled        *string
	}
	diag := "diagnostic"
	userStr := "user"
	entSpecs := []entSpec{
		{"switch", "s1", "main", "off", nil, nil, nil, nil},
		{"light", "l1", "main", "off", pyval.DictOf("supported_color_modes", pyval.NewList("brightness"), "supported_features", int64(8)), nil, nil, nil},
		{"light", "l_onoff", "secondary", "off", pyval.DictOf("supported_color_modes", pyval.NewList("onoff"), "supported_features", int64(0)), &diag, nil, nil},
		{"fan", "f1", "main", "off", nil, nil, nil, nil},
		{"button", "b1", "main", "unknown", nil, nil, nil, nil},
		{"update", "u1", "main", "off", nil, nil, &userStr, nil},
		{"number", "n1", "main", "5", nil, nil, nil, nil},
		{"text", "t1", "main", "hi", nil, nil, nil, nil},
		{"water_heater", "wh1", "main", "off", nil, nil, nil, nil},
		{"lock", "lk1", "main", "unlocked", pyval.DictOf("supported_features", int64(1)), nil, nil, nil},
		{"vacuum", "vac1", "main", "docked", nil, nil, nil, nil},
		{"select", "sel1", "main", "a", pyval.DictOf("options", pyval.NewList("a", "b", "c")), nil, nil, nil},
		{"alarm_control_panel", "acp1", "main", "disarmed", pyval.DictOf("supported_features", int64(15), "code_arm_required", true), nil, nil, nil},
		{"climate", "cl1", "main", "off", pyval.DictOf(
			"hvac_modes", pyval.NewList("off", "heat", "cool"),
			"preset_modes", pyval.NewList("none", "eco"),
			"temperature_unit", "°C",
			"current_temperature", float64(20.5),
			"current_humidity", int64(45),
			"supported_features", int64(16),
		), nil, nil, nil},
		{"cover", "cov1", "main", "closed", pyval.DictOf("current_position", int64(0), "current_tilt_position", int64(50), "supported_features", int64(143)), nil, nil, nil},
		{"humidifier", "hum1", "main", "off", pyval.DictOf("available_modes", pyval.NewList("normal", "boost"), "current_humidity", int64(40), "humidity", int64(50), "supported_features", int64(1)), nil, nil, nil},
		{"device_tracker", "dt1", "main", "not_home", pyval.DictOf("latitude", float64(32.0), "longitude", float64(-117.0)), nil, nil, nil},
		{"binary_sensor", "bs_door", "sensors", "off", pyval.DictOf("device_class", "door"), nil, nil, nil},
		{"binary_sensor", "bs_lock", "sensors", "off", pyval.DictOf("device_class", "lock"), nil, nil, nil},
		{"binary_sensor", "bs_none", "sensors", "off", nil, nil, nil, nil},
		{"sensor", "temp", "sensors", "21.5", pyval.DictOf("device_class", "temperature", "unit_of_measurement", "°C", "state_class", "measurement"), nil, nil, nil},
		{"sensor", "bat", "sensors", "80", pyval.DictOf("device_class", "battery", "unit_of_measurement", "%"), nil, nil, nil},
		{"sensor", "no_unit", "sensors", "ok", pyval.DictOf("state_class", "measurement"), nil, nil, nil},
		{"sensor", "plain_text", "sensors", "ok", nil, nil, nil, nil},
		{"switch", "disabled_sw", "secondary", "off", nil, nil, nil, &userStr},
	}

	gotEnts := map[string]string{}
	for _, es := range entSpecs {
		did := gotDevs[es.devKey]
		entry, err := reg.Entities.GetOrCreate(es.domain, "demo", es.domain+"_"+es.objID, registry.EntityCreate{
			SuggestedObjectID: registry.Str(es.objID),
			ConfigEntryID:     registry.Str("entry_demo"),
			DeviceID:          registry.Set(&did),
			EntityCategory:    registry.Set(es.cat),
		})
		if err != nil {
			t.Fatal(err)
		}
		if es.hidden != nil || es.disabled != nil {
			if _, err := reg.Entities.UpdateEntity(entry.EntityID, registry.EntityUpdate{
				HiddenBy:   registry.Set(es.hidden),
				DisabledBy: registry.Set(es.disabled),
			}); err != nil {
				t.Fatal(err)
			}
		}
		gotEnts[entry.EntityID] = entry.ID
		if es.disabled == nil {
			if err := h.States.Set(entry.EntityID, es.state, es.attrs, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = h.States.Set("zone.home", "0", pyval.DictOf("friendly_name", "Home", "latitude", float64(32.87336), "longitude", float64(-117.22743), "radius", int64(100)), core.SetOptions{})
	_ = h.States.Set("zone.work", "0", pyval.DictOf("friendly_name", "Work", "latitude", float64(33.0), "longitude", float64(-117.0), "radius", int64(100)), core.SetOptions{})

	// ID mapping: golden -> live (for inputs) and live -> golden (for comparisons).
	wantToGot := map[string]string{}
	gotToWant := map[string]string{}
	for k, wantID := range g.Devices {
		gotID := gotDevs[k]
		wantToGot[wantID] = gotID
		gotToWant[gotID] = wantID
	}
	for eid, wantID := range g.Entities {
		gotID := gotEnts[eid]
		wantToGot[wantID] = gotID
		gotToWant[gotID] = wantID
	}

	var callsMu sync.Mutex
	var calls []*pyval.Dict
	serviceMap := map[string][]string{
		"switch":              {"turn_on", "turn_off", "toggle"},
		"light":               {"turn_on", "turn_off", "toggle"},
		"fan":                 {"turn_on", "turn_off", "toggle"},
		"button":              {"press"},
		"number":              {"set_value"},
		"text":                {"set_value"},
		"water_heater":        {"turn_on", "turn_off"},
		"lock":                {"lock", "unlock", "open"},
		"vacuum":              {"start", "return_to_base"},
		"select":              {"select_first", "select_last", "select_next", "select_previous", "select_option"},
		"alarm_control_panel": {"alarm_arm_away", "alarm_arm_home", "alarm_arm_night", "alarm_arm_vacation", "alarm_disarm", "alarm_trigger"},
		"climate":             {"set_hvac_mode", "set_preset_mode"},
		"cover":               {"open_cover", "close_cover", "stop_cover", "open_cover_tilt", "close_cover_tilt", "set_cover_position", "set_cover_tilt_position"},
		"humidifier":          {"turn_on", "turn_off", "toggle", "set_humidity", "set_mode"},
	}
	for dom, svcs := range serviceMap {
		for _, svc := range svcs {
			h.Services.Register(dom, svc, &core.Service{
				Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
					callsMu.Lock()
					calls = append(calls, pyval.DictOf("domain", dom, "service", svc, "data", call.Data))
					callsMu.Unlock()
					return nil, nil
				},
			})
		}
	}

	tplEnv := template.NewProductionEnv(h, goldenConfig{}, mgr)
	v := cv.New(tplEnv)
	eng := script.NewEngine(h, v, reg.Entities)
	eng.SetConfig(goldenConfig{})
	eng.SetManager(mgr)
	da := &Env{
		Hass:          h,
		Registries:    func() *registry.Registries { return reg },
		ConfigEntries: fakeConfigEntries(entries),
		Cond:          eng.Cond,
		Trig:          eng.Trig,
		CV:            func() *cv.V { return v },
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth:   am,
		HTTP:   httpapi.NewServer(h, sc, httpapi.Options{}),
		Config: coreconfig.New(h, coreconfig.Options{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	Setup(da, ws)
	eng.Validators.Device = da.ValidateAction
	eng.Validators.RunDevice = da.CallAction
	wsCh := make(chan *pyval.Dict, 16)
	conn := ws.LocalConn(u, func(b []byte) {
		wsCh <- fromJSON(t, b).(*pyval.Dict)
	})
	defer conn.CancelSubscriptions()
	h.Start()
	defer h.Stop(context.Background())

	var nextMsgID int64
	wsCall := func(msg *pyval.Dict) *pyval.Dict {
		nextMsgID++
		_ = msg.Set("id", nextMsgID)
		conn.Handle(msg)
		deadline := time.After(5 * time.Second)
		for {
			select {
			case r := <-wsCh:
				if typ, _ := r.GetStr("type"); typ == "result" {
					return r
				}
			case <-deadline:
				t.Fatalf("no result reply for %s", pyval.Repr(msg))
				return nil
			}
		}
	}

	t.Run("ws_lists", func(t *testing.T) {
		for devKey, byKind := range g.WSLists {
			did := gotDevs[devKey]
			if did == "" {
				did = "missing_dev_id"
			}
			for kind, want := range byKind {
				reply := wsCall(pyval.DictOf("id", int64(1), "type", "device_automation/"+kind+"/list", "device_id", did))
				succ, _ := reply.GetStr("success")
				if succ != want.Success {
					t.Fatalf("%s/%s: success=%v, want %v (%s)", devKey, kind, succ, want.Success, pyval.Repr(reply))
				}
				if !want.Success {
					errObj, _ := reply.GetStr("error")
					ed := errObj.(*pyval.Dict)
					code, _ := ed.GetStr("code")
					msg, _ := ed.GetStr("message")
					if code != want.Error.Code || msg != want.Error.Message {
						t.Errorf("%s/%s: error (%v, %v), want (%v, %v)", devKey, kind, code, msg, want.Error.Code, want.Error.Message)
					}
					continue
				}
				res, _ := reply.GetStr("result")
				gotItems := canonicalListSet(remapIDs(res, gotToWant))
				wantItems := canonicalListSet(fromJSON(t, want.Result))
				if !slices.Equal(gotItems, wantItems) {
					t.Errorf("%s/%s mismatch:\n got %v\nwant %v", devKey, kind, gotItems, wantItems)
				}
			}
		}
	})

	t.Run("ws_caps", func(t *testing.T) {
		for _, c := range g.WSCaps {
			t.Run(c.Name, func(t *testing.T) {
				payload := remapIDs(fromJSON(t, c.Payload), wantToGot)
				reply := wsCall(pyval.DictOf("id", int64(1), "type", "device_automation/"+c.Kind+"/capabilities", c.Kind, payload))
				res, _ := reply.GetStr("result")
				got := remapIDs(res, gotToWant)
				want := fromJSON(t, c.Response.Result)
				if pyval.Repr(got) != pyval.Repr(want) {
					t.Errorf("got %s\nwant %s", pyval.Repr(got), pyval.Repr(want))
				}
			})
		}
	})

	t.Run("validation", func(t *testing.T) {
		for _, c := range g.Validation {
			t.Run(c.Name, func(t *testing.T) {
				cfg := remapIDs(fromJSON(t, c.Config), wantToGot)
				var got any
				var err error
				switch c.Kind {
				case "trigger":
					var static any
					static, err = v.Trigger(pyval.NewList(cfg))
					if err == nil {
						got, err = eng.Trig.Validate(static.(*pyval.List).Items[0])
					}
				case "condition":
					var static any
					static, err = v.Condition(cfg)
					if err == nil {
						got, err = eng.Cond.Validate(static.(*pyval.Dict))
					}
				case "action":
					var static any
					static, err = v.Script(pyval.NewList(cfg))
					if err == nil {
						var va *pyval.List
						va, err = eng.ValidateActions(static.(*pyval.List))
						if err == nil {
							got = va.Items[0]
						}
					}
				}
				if c.Error != "" {
					if err == nil {
						t.Fatalf("got %s, want error %q", pyval.Repr(got), c.Error)
					}
					if errString(err) != c.Error {
						t.Errorf("error %q, want %q", errString(err), c.Error)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				gotMapped := canonicalSortedDict(remapIDs(got, gotToWant).(*pyval.Dict))
				wantVal := canonicalSortedDict(fromJSON(t, c.Value).(*pyval.Dict))
				if pyval.Repr(gotMapped) != pyval.Repr(wantVal) {
					t.Errorf("got %s\nwant %s", pyval.Repr(gotMapped), pyval.Repr(wantVal))
				}
			})
		}
	})

	t.Run("triggers", func(t *testing.T) {
		trigInputs := pyval.NewList()
		for _, raw := range g.Triggers {
			var pair []any
			_ = json.Unmarshal(raw, &pair)
			name := pair[0].(string)
			tc := remapIDs(fromJSON(t, mustMarshalJSON(t, pair[1])), wantToGot).(*pyval.Dict).Copy()
			_ = tc.Set("id", name)
			trigInputs.Items = append(trigInputs.Items, tc)
		}
		static, err := v.Trigger(trigInputs)
		if err != nil {
			t.Fatal(err)
		}
		validated, err := eng.Trig.ValidateList(static.(*pyval.List))
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var fired []*pyval.Dict
		unsub, err := eng.Trig.Initialize(validated, func(vars *pyval.Dict, _ *core.Context) {
			trig, _ := vars.GetStr("trigger")
			td := trig.(*pyval.Dict)
			mu.Lock()
			fired = append(fired, pyval.DictOf(
				"id", mustGet(td, "id"),
				"platform", mustGet(td, "platform"),
				"entity_id", mustGet(td, "entity_id"),
				"event", mustGet(td, "event"),
			))
			mu.Unlock()
		}, "automation", "test", func(_ slog.Level, msg string) {
			if strings.Contains(msg, "Got error") {
				t.Errorf("trigger setup error: %s", msg)
			}
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if unsub != nil {
			defer unsub()
		}
		for i, step := range g.TriggerSteps {
			mu.Lock()
			fired = nil
			mu.Unlock()
			kind := ""
			_ = json.Unmarshal(step.Step[0], &kind)
			switch kind {
			case "set":
				var eid, st string
				_ = json.Unmarshal(step.Step[1], &eid)
				_ = json.Unmarshal(step.Step[2], &st)
				attrs := fromJSON(t, step.Step[3]).(*pyval.Dict)
				if err := h.States.Set(eid, st, attrs, core.SetOptions{}); err != nil {
					t.Fatal(err)
				}
			case "advance":
				var secs int64
				_ = json.Unmarshal(step.Step[1], &secs)
				clk.Advance(time.Duration(secs) * time.Second)
			}
			h.BlockTillDone()
			mu.Lock()
			gotFired := fired
			mu.Unlock()
			wantFired := make([]*pyval.Dict, len(step.Fired))
			for j, f := range step.Fired {
				wantFired[j] = pyval.DictOf("id", f.ID, "platform", f.Platform, "entity_id", f.EntityID, "event", f.Event)
			}
			gotList := canonicalListSet(&pyval.List{Items: func() []any {
				out := make([]any, len(gotFired))
				for k, x := range gotFired {
					out[k] = x
				}
				return out
			}()})
			wantList := canonicalListSet(&pyval.List{Items: func() []any {
				out := make([]any, len(wantFired))
				for k, x := range wantFired {
					out[k] = x
				}
				return out
			}()})
			if !slices.Equal(gotList, wantList) {
				t.Errorf("step %d (%s): got %v, want %v", i, kind, gotList, wantList)
			}
		}
	})

	t.Run("conditions", func(t *testing.T) {
		_ = h.States.Set("humidifier.hum1", "off", pyval.DictOf(
			"available_modes", pyval.NewList("normal", "boost"),
			"mode", "normal",
			"supported_features", int64(1),
		), core.SetOptions{})
		for _, c := range g.Conditions {
			t.Run(c.Name, func(t *testing.T) {
				cfg := remapIDs(fromJSON(t, c.Config), wantToGot)
				static, err := v.Condition(cfg)
				if err != nil {
					t.Fatal(err)
				}
				vc, err := eng.Cond.Validate(static.(*pyval.Dict))
				if err != nil {
					t.Fatal(err)
				}
				chk, err := eng.Cond.FromConfig(vc)
				if err != nil {
					t.Fatal(err)
				}
				res, err := chk.Check(context.Background(), nil)
				if err != nil {
					t.Fatal(err)
				}
				if (res == condition.True) != c.Result {
					t.Errorf("got %v, want %v", res == condition.True, c.Result)
				}
			})
		}
	})

	t.Run("actions", func(t *testing.T) {
		callsMu.Lock()
		calls = nil
		callsMu.Unlock()
		actList := pyval.NewList()
		for _, raw := range g.Actions {
			actList.Items = append(actList.Items, remapIDs(fromJSON(t, raw), wantToGot))
		}
		static, err := v.Script(actList)
		if err != nil {
			t.Fatal(err)
		}
		va, err := eng.ValidateActions(static.(*pyval.List))
		if err != nil {
			t.Fatal(err)
		}
		s := eng.New(va, "test", "test", script.Options{})
		if _, err := s.Run(context.Background(), nil, &core.Context{}, nil); err != nil {
			t.Fatal(err)
		}
		callsMu.Lock()
		gotCalls := calls
		callsMu.Unlock()
		if len(gotCalls) != len(g.ActionCalls) {
			t.Fatalf("got %d calls, want %d", len(gotCalls), len(g.ActionCalls))
		}
		for i, wc := range g.ActionCalls {
			got := canonicalSortedDict(gotCalls[i])
			want := canonicalSortedDict(pyval.DictOf("domain", wc.Domain, "service", wc.Service, "data", fromJSON(t, wc.Data)))
			if pyval.Repr(got) != pyval.Repr(want) {
				t.Errorf("call %d:\n got %s\nwant %s", i, pyval.Repr(got), pyval.Repr(want))
			}
		}
	})
}

type fakeConfigEntries map[string]*registry.ConfigEntry

func (f fakeConfigEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
