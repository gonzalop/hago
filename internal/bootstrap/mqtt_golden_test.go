package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/components/camera"
	imagecomp "github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// mqttLogs keeps the mqtt log records at INFO and above.
type mqttLogs struct {
	mu      sync.Mutex
	attrs   []slog.Attr
	records *[][2]string
}

func (l *mqttLogs) Enabled(_ context.Context, lv slog.Level) bool { return lv >= slog.LevelInfo }

func (l *mqttLogs) Handle(_ context.Context, r slog.Record) error {
	name := ""
	for _, a := range l.attrs {
		if a.Key == "logger" {
			name = a.Value.String()
		}
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			name = a.Value.String()
		}
		return true
	})
	if !strings.HasPrefix(name, "homeassistant.components.mqtt") {
		return nil
	}
	lv := map[slog.Level]string{slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING", slog.LevelError: "ERROR"}[r.Level]
	l.mu.Lock()
	*l.records = append(*l.records, [2]string{lv, r.Message})
	l.mu.Unlock()
	return nil
}

func (l *mqttLogs) WithAttrs(as []slog.Attr) slog.Handler {
	return &mqttLogs{attrs: append(slices.Clone(l.attrs), as...), records: l.records}
}

func (l *mqttLogs) WithGroup(string) slog.Handler { return l }

func (l *mqttLogs) take() *pyval.List {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := pyval.NewList()
	for _, r := range *l.records {
		out.Items = append(out.Items, pyval.NewList(r[0], r[1]))
	}
	*l.records = nil
	return out
}

// mqttGoldenPlatforms is mqtt_cases.PLATFORMS.
var mqttGoldenPlatforms = []string{"alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime", "device_tracker", "event", "fan", "humidifier", "image", "lawn_mower", "light", "lock", "notify", "number", "scene", "select", "sensor", "siren", "switch", "text", "time", "update", "vacuum", "valve", "water_heater"}

var mqttGoldenID = regexp.MustCompile(`[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}`)

// mqttNormalize is mqtt_cases.normalize.
func mqttNormalize(v any, ids map[string]string, dir string) any {
	switch x := v.(type) {
	case string:
		x = strings.ReplaceAll(x, dir, "{config_dir}")
		return mqttGoldenID.ReplaceAllStringFunc(x, func(s string) string {
			if id, ok := ids[s]; ok {
				return id
			}
			ids[s] = fmt.Sprintf("{id%d}", len(ids))
			return ids[s]
		})
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, mqttNormalize(it, ids, dir))
		}
		return out
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, mqttNormalize(val, ids, dir))
		}
		return out
	}
	return v
}

func optAny(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func pairs(ps [][2]string) *pyval.List {
	s := slices.Clone(ps)
	slices.SortFunc(s, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	out := pyval.NewList()
	for _, p := range s {
		out.Items = append(out.Items, pyval.NewList(p[0], p[1]))
	}
	return out
}

var cameraTokenRE = regexp.MustCompile(`token=\w+`)

// mqttRecords is mqtt_cases.records.
func mqttRecords(in *Instance, entryID string) *pyval.Dict {
	states := pyval.NewList()
	all := in.Hass.States.All()
	slices.SortFunc(all, func(a, b *core.State) int { return strings.Compare(a.EntityID, b.EntityID) })
	for _, s := range all {
		if d, _, _ := strings.Cut(s.EntityID, "."); !slices.Contains(mqttGoldenPlatforms, d) {
			continue
		}
		st := s.State
		if strings.HasPrefix(s.EntityID, "button.") && st != "unknown" && st != "unavailable" {
			st = "{pressed}"
		}
		if strings.HasPrefix(s.EntityID, "scene.") && st != "unknown" && st != "unavailable" {
			st = "{activated}"
		}
		if strings.HasPrefix(s.EntityID, "event.") && st != "unknown" && st != "unavailable" {
			st = "{triggered}"
		}
		if strings.HasPrefix(s.EntityID, "notify.") && st != "unknown" && st != "unavailable" {
			st = "{notified}"
		}
		if strings.HasPrefix(s.EntityID, "image.") && st != "unknown" && st != "unavailable" {
			st = "{updated}"
		}
		attrs := jsonRoundTrip(s.Attributes)
		if strings.HasPrefix(s.EntityID, "camera.") || strings.HasPrefix(s.EntityID, "image.") {
			// The random access token.
			d := attrs.(*pyval.Dict)
			if _, ok := d.GetStr("access_token"); ok {
				_ = d.Set("access_token", "{token}")
			}
			if p, ok := d.GetStr("entity_picture"); ok {
				_ = d.Set("entity_picture", cameraTokenRE.ReplaceAllString(p.(string), "token={token}"))
			}
		}
		states.Items = append(states.Items, pyval.NewList(s.EntityID, st, attrs))
	}
	ents := pyval.NewList()
	list := in.Registries.Entities.List()
	slices.SortFunc(list, func(a, b *registry.EntityEntry) int { return strings.Compare(a.EntityID, b.EntityID) })
	for _, e := range list {
		if e.Platform != mqtt.Domain {
			continue
		}
		var caps any
		if e.Capabilities != nil {
			caps = e.Capabilities
		}
		ents.Items = append(ents.Items, pyval.DictOf("entity_id", e.EntityID, "unique_id", e.UniqueID, "device_id", optAny(e.DeviceID),
			"disabled_by", optAny(e.DisabledBy), "hidden_by", optAny(e.HiddenBy), "original_name", optAny(e.OriginalName),
			"has_entity_name", e.HasEntityName, "entity_category", optAny(e.EntityCategory), "original_icon", optAny(e.OriginalIcon),
			"original_device_class", optAny(e.OriginalDeviceClass), "capabilities", caps))
	}
	devs := pyval.NewList()
	dl := in.Registries.Devices.ForConfigEntry(entryID)
	slices.SortFunc(dl, func(a, b *registry.DeviceEntry) int {
		return strings.Compare(pyval.Repr(pairs(a.Identifiers)), pyval.Repr(pairs(b.Identifiers)))
	})
	for _, d := range dl {
		devs.Items = append(devs.Items, pyval.DictOf("id", d.ID, "identifiers", pairs(d.Identifiers), "connections", pairs(d.Connections),
			"name", optAny(d.Name), "manufacturer", optAny(d.Manufacturer), "model", optAny(d.Model), "model_id", optAny(d.ModelID),
			"sw_version", optAny(d.SWVersion), "hw_version", optAny(d.HWVersion), "serial_number", optAny(d.SerialNumber),
			"configuration_url", optAny(d.ConfigurationURL), "via_device_id", optAny(d.ViaDeviceID)))
	}
	issues := pyval.NewList()
	var il []*registry.IssueEntry
	for _, i := range in.Registries.Issues.List() {
		if i.Domain == mqtt.Domain {
			il = append(il, i)
		}
	}
	slices.SortFunc(il, func(a, b *registry.IssueEntry) int { return strings.Compare(a.IssueID, b.IssueID) })
	for _, i := range il {
		var sev any
		if i.Severity != nil {
			sev = *i.Severity
		}
		var ph any
		if i.TranslationPlaceholders != nil {
			ph = i.TranslationPlaceholders
		}
		issues.Items = append(issues.Items, pyval.NewList(i.IssueID, optAny(i.TranslationKey), optAny(i.IssueDomain), sev, ph))
	}
	return pyval.DictOf("states", states, "entities", ents, "devices", devs, "issues", issues)
}

// jsonRoundTrip is plain(): the value as JSON would carry it.
func jsonRoundTrip(v any) any {
	b, err := pyval.JSONDumps(v, pyval.JSONOptions{})
	if err != nil {
		return pyval.Str(v)
	}
	out, err := pyval.FromJSON([]byte(b))
	if err != nil {
		return pyval.Str(v)
	}
	return out
}

const mqttFixtures = "../../testdata/golden/mqtt"

// startMQTT starts hago with HTTP (mqtt needs file_upload), the golden's
// mqtt config entry, configuration.yaml and a fake broker; clk replaces
// the clock and timers when not nil.
func startMQTT(t *testing.T, yaml string, clk *core.ManualClock) (*Instance, *mqtt.FakeBroker, *mqttLogs, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(mqttFixtures, "core.config_entries"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.config_entries"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	conf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"ssl_profile":"intermediate_v6","login_attempts_threshold":-1},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(dir, ".storage", "http"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	var records [][2]string
	logs := &mqttLogs{records: &records}
	fake := &mqtt.FakeBroker{}
	o := Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs), MQTTFake: fake}
	if clk != nil {
		o.Clock, o.Timers = clk, clk
	}
	in, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Stop(context.Background()) })
	settleMQTT(in)
	return in, fake, logs, dir
}

func settleMQTT(in *Instance) {
	in.ConfigEntries.Wait()
	in.MQTT.Settle()
}

func mqttEntryID(t *testing.T, in *Instance) string {
	t.Helper()
	entries := in.ConfigEntries.Entries(mqtt.Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("mqtt entries: %d", len(entries))
	}
	return entries[0].EntryID
}

// TestMQTTGolden replays testdata/golden/mqtt/cases.json (tools/golden
// mqtt_cases.py) on a fake broker.
func TestMQTTGolden(t *testing.T) {
	t.Parallel()
	fixtures := mqttFixtures
	raw, err := os.ReadFile(filepath.Join(fixtures, "cases.json"))
	if err != nil {
		t.Skip("no golden file")
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	rv, _ := v.(*pyval.Dict).GetStr("mqtt")
	recs := rv.(*pyval.List)
	yaml, err := os.ReadFile(filepath.Join(mqttFixtures, "configuration.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	in, fake, logs, dir := startMQTT(t, string(yaml), nil)
	entryID := mqttEntryID(t, in)
	settle := func() { settleMQTT(in) }
	settle()
	ids := map[string]string{}
	failed := 0
	var trigMu sync.Mutex
	var trigCalls, trigLogs []any
	removes := map[string]func(){}
	for n, r := range recs.Items {
		want := r.(*pyval.Dict)
		sv, _ := want.GetStr("step")
		step := sv.(*pyval.Dict)
		get := func(k string) any { v, _ := step.GetStr(k); return v }
		got := pyval.NewDict()
		var result, image any
		switch get("op") {
		case "start":
		case "fire":
			var qos int64
			if q, ok := get("qos").(int64); ok {
				qos = q
			}
			retain, _ := get("retain").(bool)
			fake.Fire(get("topic").(string), []byte(get("payload").(string)), byte(qos), retain)
		case "remove_entity":
			in.Registries.Entities.Remove(get("entity_id").(string))
		case "remove_device":
			d := in.Registries.Devices.GetDeviceByIdentifier([2]string{mqtt.Domain, get("identifier").(string)}, entryID)
			if err := in.ConfigEntries.RemoveConfigEntryDevice(context.Background(), entryID, d.ID); err != nil {
				result = err.Error()
			} else if in.Registries.Devices.Get(d.ID) != nil {
				_ = in.Registries.Devices.RemoveDevice(d.ID)
			}
		case "connection":
			fake.SetConnected(get("connected").(bool))
		case "yaml":
			b, err := os.ReadFile(filepath.Join(fixtures, get("file").(string)))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), b, 0o600); err != nil {
				t.Fatal(err)
			}
		case "reload":
			if _, err := in.Hass.Services.Call(context.Background(), mqtt.Domain, "reload", pyval.NewDict(),
				core.CallOptions{Blocking: true}); err != nil {
				result = errorText(err)
			}
		case "image":
			eid := get("entity_id").(string)
			var contentType string
			var content []byte
			var err error
			if strings.HasPrefix(eid, "image.") {
				var img *imagecomp.Image
				if img, err = imagecomp.GetImage(context.Background(), in.Entities, eid, 0); img != nil {
					contentType, content = img.ContentType, img.Content
				}
			} else {
				var img *camera.Image
				if img, err = camera.GetImage(context.Background(), in.Entities, eid, nil, nil); img != nil {
					contentType, content = img.ContentType, img.Content
				}
			}
			if err != nil {
				result = errorText(err)
			} else {
				runes := make([]rune, len(content)) // latin-1
				for i, b := range content {
					runes[i] = rune(b)
				}
				image = pyval.NewList(contentType, string(runes))
			}
		case "call":
			if _, err := in.Hass.Services.Call(context.Background(), get("domain").(string), get("service").(string),
				get("data").(*pyval.Dict), core.CallOptions{Blocking: true}); err != nil {
				result = errorText(err)
			}
		case "trigger":
			engine := script.Shared(in.Hass)
			var validated *pyval.List
			static, err := engine.V().Trigger(parseTriggerYAML(t, get("yaml").(string)))
			if err == nil {
				validated, err = engine.Trig.ValidateList(static.(*pyval.List))
			}
			if err != nil {
				result = "MultipleInvalid: " + err.Error()
				break
			}
			var variables map[string]any
			if vd, ok := get("variables").(*pyval.Dict); ok {
				variables = cv.VarsMap(vd)
			}
			action := func(vars *pyval.Dict, _ *core.Context) {
				trigMu.Lock()
				trigCalls = append(trigCalls, plainBytes(vars))
				trigMu.Unlock()
			}
			logCB := func(level slog.Level, msg string) {
				trigMu.Lock()
				trigLogs = append(trigLogs, map[slog.Level]string{slog.LevelInfo: "INFO", slog.LevelError: "ERROR"}[level]+" "+msg)
				trigMu.Unlock()
			}
			remove, err := engine.Trig.Initialize(validated, action, "test", "Test Name", logCB, variables)
			if err != nil {
				result = errorText(err)
			}
			removes[get("name").(string)] = remove
		case "untrigger":
			removes[get("name").(string)]()
		default:
			t.Fatalf("op %v", get("op"))
		}
		settle()
		trigMu.Lock()
		if trigCalls != nil || trigLogs != nil {
			_ = got.Set("triggers", pyval.DictOf("calls", pyval.NewList(trigCalls...), "logs", pyval.NewList(trigLogs...)))
		}
		trigCalls, trigLogs = nil, nil
		trigMu.Unlock()
		if result != nil {
			_ = got.Set("result", result)
		}
		if image != nil {
			_ = got.Set("image", image)
		}
		rec := mqttRecords(in, entryID)
		for i := range rec.Len() {
			k, v := rec.At(i)
			_ = got.Set(k, v)
		}
		pub := pyval.NewList()
		for _, p := range fake.Take() {
			pub.Items = append(pub.Items, pyval.NewList(p.Topic, string(p.Payload), int64(p.QoS), p.Retain))
		}
		_ = got.Set("published", pub)
		_ = got.Set("logs", logs.take())
		gotN := mqttNormalize(got, ids, dir).(*pyval.Dict)
		for _, k := range []string{"result", "image", "states", "entities", "devices", "issues", "published", "logs", "triggers"} {
			w, _ := want.GetStr(k)
			if k == "logs" && w != nil {
				// shortcut: hago logs from one mqtt logger; the level
				// and the message are compared.
				wl := pyval.NewList()
				for _, it := range w.(*pyval.List).Items {
					l := it.(*pyval.List).Items
					wl.Items = append(wl.Items, pyval.NewList(l[0], l[2]))
				}
				w = wl
			}
			g, _ := gotN.GetStr(k)
			if !pyval.Equal(w, g) {
				failed++
				t.Errorf("step %d %s: %s\n want %s\n  got %s", n, pyval.Repr(step), k, pyval.Repr(w), pyval.Repr(g))
			}
		}
		if failed > 10 {
			t.Fatal("too many differences")
		}
	}
}

// plainBytes is json.dumps(default=str) for trigger run variables: bytes
// become their str().
func plainBytes(v any) any {
	switch x := v.(type) {
	case pyval.Bytes:
		return pyval.Repr(x)
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			_ = out.Set(k, plainBytes(item))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			out.Items = append(out.Items, plainBytes(item))
		}
		return out
	}
	return v
}

func parseTriggerYAML(t *testing.T, src string) any {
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

func errorClass(err error) string {
	switch e := err.(type) {
	case *core.ServiceValidationError:
		switch e.TranslationKey {
		case "command_template_error":
			return "MqttCommandTemplateException"
		case "not_valid_preset_mode":
			if e.TranslationDomain == "fan" {
				return "NotValidPresetModeError"
			}
		case "service_not_supported":
			return "ServiceNotSupported"
		}
		return "ServiceValidationError"
	}
	return "HomeAssistantError"
}

// errorText is "<class>: <message>" as the golden records an exception.
func errorText(err error) string {
	if e, ok := err.(*pyval.Error); ok {
		return e.Error()
	}
	if errors.Is(err, entity.ErrNotImplemented) {
		return "NotImplementedError: "
	}
	return errorClass(err) + ": " + err.Error()
}
