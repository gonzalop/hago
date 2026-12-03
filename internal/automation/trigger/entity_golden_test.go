package trigger

import (
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
)

// testdata/golden/script/entity.json is recorded by script_cases.py
// (record_entity) over ENTITY_REGISTRY and ENTITY_STATES, built again
// here.

type entityCase struct {
	Name, Kind, YAML string
	Error            string
	FromConfigError  string `json:"from_config_error"`
	Validated        json.RawMessage
	Issues           []string
	Attached         *bool
	InitLogs         []string `json:"init_logs"`
	Steps            []struct {
		Step    json.RawMessage
		Calls   json.RawMessage
		Logs    []string
		Results json.RawMessage
	}
}

type oneEntry map[string]*registry.ConfigEntry

func (o oneEntry) Get(id string) *registry.ConfigEntry { return o[id] }

func TestEntityGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/script/entity.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []entityCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) { replayEntity(t, c) })
	}
}

// entityFixture is ENTITY_REGISTRY and ENTITY_STATES.
func entityFixture(t *testing.T, h *core.Hass, reg *registry.Registries) {
	t.Helper()
	if _, err := reg.Labels.Create("Doors", registry.LabelCreate{}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"Hall", "Garage"} {
		if _, err := reg.Areas.Create(a, registry.AreaCreate{}); err != nil {
			t.Fatal(err)
		}
	}
	dev, err := reg.Devices.GetOrCreate("e1", registry.DeviceInfo{Identifiers: [][2]string{{"demo", "Front"}}, Name: registry.Str("Front")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Str("hall")}); err != nil {
		t.Fatal(err)
	}
	diag := "diagnostic"
	for i, en := range []struct {
		id, area string
		device   bool
		category *string
		labels   []string
	}{
		{id: "binary_sensor.front_door", device: true},
		{id: "binary_sensor.front_diag", device: true, category: &diag},
		{id: "binary_sensor.back_door"},
		{id: "cover.garage_door", area: "garage", labels: []string{"doors"}},
		{id: "binary_sensor.hall_motion", area: "hall"},
	} {
		domain, _, _ := strings.Cut(en.id, ".")
		var devID *string
		if en.device {
			devID = &dev.ID
		}
		entry, err := reg.Entities.GetOrCreate(domain, "demo", "u"+strconv.Itoa(i), registry.EntityCreate{
			ConfigEntryID: registry.Str("e1"), DeviceID: registry.Set(devID), EntityCategory: registry.Set(en.category),
		})
		if err != nil {
			t.Fatal(err)
		}
		var area *string
		if en.area != "" {
			area = &en.area
		}
		labels := en.labels
		if labels == nil {
			labels = []string{}
		}
		if _, err := reg.Entities.UpdateEntity(entry.EntityID, registry.EntityUpdate{NewEntityID: registry.Set(en.id),
			AreaID: registry.Set(area), Labels: registry.Set(labels)}); err != nil {
			t.Fatal(err)
		}
	}
	states := pyval.NewDict()
	for _, kv := range [][3]any{
		{"binary_sensor.front_door", "off", pyval.DictOf("device_class", "door")},
		{"binary_sensor.front_diag", "off", pyval.DictOf("device_class", "door")},
		{"binary_sensor.back_door", "off", pyval.DictOf("device_class", "door")},
		{"binary_sensor.hall_motion", "off", pyval.DictOf("device_class", "motion")},
		{"cover.front", "closed", pyval.DictOf("device_class", "door", "is_closed", true)},
		{"cover.garage_door", "closed", pyval.DictOf("device_class", "garage", "is_closed", true)},
		{"light.a", "off", nil},
		{"lock.a", "unlocked", nil},
		{"switch.s", "off", nil},
		{"input_boolean.ib", "off", nil},
		{"valve.v", "closed", pyval.DictOf("is_closed", true)},
		{"event.e", "unknown", pyval.DictOf("event_type", nil, "event_types", pyval.NewList("press", "hold"))},
		{"scene.s", "unknown", nil},
		{"select.s", "a", pyval.DictOf("options", pyval.NewList("a", "b"))},
		{"input_select.i", "a", pyval.DictOf("options", pyval.NewList("a", "b"))},
		{"text.t", "hi", nil},
		{"humidifier.h", "on", pyval.DictOf("mode", "normal", "action", "idle", "supported_features", int64(1))},
		{"humidifier.nomodes", "on", pyval.DictOf("mode", "normal", "supported_features", int64(0))},
		{"alarm_control_panel.a", "disarmed", pyval.DictOf("supported_features", int64(2))},
		{"alarm_control_panel.b", "disarmed", pyval.DictOf("supported_features", int64(1))},
		{"timer.t", "idle", pyval.DictOf("last_transition", nil)},
		{"schedule.s", "off", pyval.DictOf("next_event", "2026-06-15T13:00:00+00:00")},
		{"water_heater.w", "off", nil},
		{"climate.c", "off", pyval.DictOf("hvac_action", "off")},
		{"update.u", "off", nil},
		{"sensor.t1", "20", pyval.DictOf("device_class", "temperature", "unit_of_measurement", "°C")},
		{"sensor.t2", "60", pyval.DictOf("device_class", "temperature", "unit_of_measurement", "°F")},
		{"sensor.lim", "21", pyval.DictOf("unit_of_measurement", "°C")},
		{"sensor.pct", "50", pyval.DictOf("unit_of_measurement", "%")},
		{"sensor.bat", "50", pyval.DictOf("device_class", "battery", "unit_of_measurement", "%")},
		{"sensor.lux", "100", pyval.DictOf("device_class", "illuminance", "unit_of_measurement", "lx")},
		{"sensor.pw", "500", pyval.DictOf("device_class", "power", "unit_of_measurement", "W")},
		{"sensor.hum", "40", pyval.DictOf("device_class", "humidity", "unit_of_measurement", "%")},
		{"sensor.moist", "30", pyval.DictOf("device_class", "moisture", "unit_of_measurement", "%")},
		{"light.b", "on", pyval.DictOf("brightness", int64(128))},
		{"climate.t", "heat", pyval.DictOf("current_temperature", int64(20), "temperature", int64(21), "temperature_unit", "°C",
			"humidity", int64(45), "current_humidity", int64(40))},
		{"counter.c", "3", nil},
		{"water_heater.h", "eco", pyval.DictOf("temperature", int64(50), "temperature_unit", "°C", "current_temperature", int64(45))},
		{"weather.w", "sunny", pyval.DictOf("temperature", int64(68), "temperature_unit", "°F", "humidity", int64(50))},
		{"humidifier.t", "on", pyval.DictOf("humidity", int64(50))},
		{"button.b", "unknown", nil},
		{"input_button.ib", "unknown", nil},
		{"event.btn", "unknown", pyval.DictOf("device_class", "button", "event_type", nil,
			"event_types", pyval.NewList("single_press", "press_end", "long_press_start", "long_press_end"))},
		{"event.btn_start", "unknown", pyval.DictOf("device_class", "button", "event_type", nil,
			"event_types", pyval.NewList("press_start", "long_press_end"))},
		{"event.bell", "unknown", pyval.DictOf("device_class", "doorbell", "event_type", nil,
			"event_types", pyval.NewList("ring"))},
		{"counter.c2", "3", pyval.DictOf("initial", int64(1), "minimum", int64(0), "maximum", int64(5))},
		{"person.p", "home", pyval.DictOf("in_zones", pyval.NewList("zone.home"))},
		{"device_tracker.dt", "not_home", pyval.DictOf("in_zones", pyval.NewList())},
		{"zone.home", "1", pyval.DictOf("latitude", 32.87336, "longitude", -117.22743, "radius", int64(100))},
		{"zone.work", "0", pyval.DictOf("latitude", 33.0, "longitude", -117.0, "radius", int64(100))},
		{"sun.sun", "above_horizon", pyval.DictOf("elevation", 10.0)},
		{"sensor.deg", "15", pyval.DictOf("unit_of_measurement", "°")},
	} {
		attrs, _ := kv[2].(*pyval.Dict)
		if err := h.States.Set(kv[0].(string), kv[1].(string), attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		_ = states.Set(kv[0], kv[1])
	}
}

func replayEntity(t *testing.T, c entityCase) {
	start := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clock := core.NewManualClock(start)
	logs := &logCapture{}
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Timers: clock, Log: slog.New(logs)})
	loc, err := time.LoadLocation("US/Pacific")
	if err != nil {
		t.Fatal(err)
	}
	h.SetTimeZone(loc)
	reg := registry.New(h, registry.Options{ConfigEntries: oneEntry{"e1": {EntryID: "e1", Domain: "demo"}},
		HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool {
			return func() bool { return true }
		}}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Translator: func(string, string, string) map[string]string { return nil }})
	entityFixture(t, h, reg)
	h.BlockTillDone()

	config := newTestConfig()
	v := cv.New(template.NewProductionEnv(h, config, nil))
	cond := &condition.Env{Hass: h, Config: func() condition.Config { return config },
		Manager: func() *entity.Manager { return m }}
	e := &Env{Hass: h, Cond: cond, CV: func() *cv.V { return v }}
	ctx := &core.Context{ID: goldenCtx, UserID: "u1"}

	var validated *pyval.List
	yaml := parseYAML(t, c.YAML)
	if c.Kind == "trigger" {
		static, err := v.Trigger(yaml)
		if err == nil {
			validated, err = e.ValidateList(static.(*pyval.List))
		}
		if !checkErr(t, err, c.Error) {
			return
		}
	} else {
		l, ok := yaml.(*pyval.List)
		if !ok {
			l = pyval.NewList(yaml)
		}
		static := pyval.NewList()
		for _, x := range l.Items {
			s, err := v.Condition(x)
			if err != nil {
				t.Fatal(err)
			}
			static.Items = append(static.Items, s)
		}
		var err error
		validated, err = cond.ValidateList(static)
		if !checkErr(t, err, c.Error) {
			return
		}
	}
	if got, want := pyval.Repr(enc(validated)), pyval.Repr(fromJSON(t, c.Validated)); got != want {
		t.Errorf("validated %s\nwant      %s", got, want)
	}
	var issues []string
	for _, i := range reg.Issues.List() {
		if i.Domain == "homeassistant" {
			issues = append(issues, i.IssueID)
		}
	}
	slices.Sort(issues)
	if got, want := strings.Join(issues, ","), strings.Join(c.Issues, ","); got != want {
		t.Errorf("issues %q, want %q", got, want)
	}

	var mu sync.Mutex
	var calls []any
	var cbLogs []string
	var remove func()
	var checkers []condition.Checker
	if c.Kind == "trigger" {
		action := func(vars *pyval.Dict, hctx *core.Context) {
			mu.Lock()
			calls = append(calls, pyval.DictOf("vars", enc(vars), "context", hctx != nil && hctx.ID == goldenCtx))
			mu.Unlock()
		}
		logCB := func(level slog.Level, msg string) {
			mu.Lock()
			cbLogs = append(cbLogs, levelNames[level]+" "+msg)
			mu.Unlock()
		}
		remove, err = e.Initialize(validated, action, "test", "Test Name", logCB, nil)
		if err != nil {
			t.Fatalf("initialize: %v", err)
		}
		h.BlockTillDone()
		if c.Attached != nil && (remove != nil) != *c.Attached {
			t.Errorf("attached %v, want %v", remove != nil, *c.Attached)
		}
		if got, want := logsRepr(cbLogs), logsRepr(c.InitLogs); got != want {
			t.Errorf("init logs %s\nwant      %s", got, want)
		}
	} else {
		for _, x := range validated.Items {
			ch, err := cond.FromConfig(x.(*pyval.Dict))
			if err != nil {
				if got := errString(err); got != c.FromConfigError {
					t.Fatalf("from_config error %q, want %q", got, c.FromConfigError)
				}
				return
			}
			checkers = append(checkers, ch)
		}
		defer func() {
			for _, ch := range checkers {
				condition.Unload(ch)
			}
		}()
	}
	haNow := start
	for n, st := range c.Steps {
		step := fromJSON(t, st.Step).(*pyval.Dict)
		mu.Lock()
		calls, cbLogs = nil, nil
		mu.Unlock()
		var results []any
		switch {
		case step.HasStr("set"):
			d := step.Value("set").(*pyval.Dict)
			for i := range d.Len() {
				id, x := d.At(i)
				pair := x.(*pyval.List).Items
				attrs, _ := pair[1].(*pyval.Dict)
				if err := h.States.Set(id.(string), pair[0].(string), attrs, core.SetOptions{Context: ctx}); err != nil {
					t.Fatal(err)
				}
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
		case step.HasStr("area"):
			a := step.Value("area").(*pyval.List).Items
			area, _ := a[1].(string)
			var ap *string
			if area != "" {
				ap = &area
			}
			if _, err := reg.Entities.UpdateEntity(a[0].(string), registry.EntityUpdate{AreaID: registry.Set(ap)}); err != nil {
				t.Fatal(err)
			}
		case step.HasStr("location"):
			loc := step.Value("location").(*pyval.List).Items
			lat, _ := pyval.AsFloat(loc[0])
			lon, _ := pyval.AsFloat(loc[1])
			config.mu.Lock()
			config.lat, config.lon = lat, lon
			config.mu.Unlock()
		case step.HasStr("check"):
			vars := cv.VarsMap(step.Value("check").(*pyval.Dict))
			for _, ch := range checkers {
				r, err := ch.Check(t.Context(), vars)
				if err != nil {
					results = append(results, errString(err))
					continue
				}
				results = append(results, r.PyValue())
			}
		}
		h.BlockTillDone()
		if c.Kind == "trigger" {
			mu.Lock()
			got := pyval.Repr(pyval.NewList(calls...))
			gotLogs := logsRepr(cbLogs)
			mu.Unlock()
			if want := pyval.Repr(fromJSON(t, st.Calls)); got != want {
				t.Errorf("step %d %s: calls %s\nwant %s", n, st.Step, got, want)
			}
			if want := logsRepr(st.Logs); gotLogs != want {
				t.Errorf("step %d %s: logs %s\nwant %s", n, st.Step, gotLogs, want)
			}
			continue
		}
		if !step.HasStr("check") {
			continue
		}
		if got, want := pyval.Repr(pyval.NewList(results...)), pyval.Repr(fromJSON(t, st.Results)); got != want {
			t.Errorf("step %d %s: results %s, want %s", n, st.Step, got, want)
		}
	}
	if remove != nil {
		remove()
	}
}

func checkErr(t *testing.T, err error, want string) bool {
	t.Helper()
	if err != nil {
		if got := errString(err); got != want {
			t.Fatalf("validation error %q, want %q", got, want)
		}
		return false
	}
	if want != "" {
		t.Fatalf("validated, want error %q", want)
	}
	return true
}
