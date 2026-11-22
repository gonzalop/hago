package mqtt

// This file is the platform side of HA's components/mqtt/util.py and
// entity.py: forwarding the entry to the entity platforms, the YAML items
// and their issues, and the connection state signal.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// hagoPlatforms are the MQTT platforms hago has.
var hagoPlatforms = []string{"alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime", "device_tracker", "event", "fan", "humidifier", "image", "lawn_mower", "light", "lock", "notify", "number", "scene", "select", "sensor", "siren", "switch", "text", "time", "update", "vacuum", "valve", "water_heater"}

const invalidConfigPrefix = "invalid_platform_config_"

// schemas are the validators that need the template environment.
type schemas struct {
	env             *template.Env
	log             *slog.Logger
	deviceDiscovery schema.Validator
	platform        map[string][2]schema.Validator // domain -> yaml, discovery
	lightDiscovery  map[string]schema.Validator    // light schema -> its DISCOVERY_SCHEMA
}

func newSchemas(env *template.Env, log *slog.Logger) *schemas {
	s := &schemas{env: env, log: log}
	s.deviceDiscovery = deviceDiscoverySchema(env, log)
	s.platform = map[string][2]schema.Validator{}
	for d, fn := range map[string]func() (schema.Validator, schema.Validator){
		"alarm_control_panel": s.alarmControlPanel, "binary_sensor": s.binarySensor, "button": s.button, "camera": s.camera, "climate": s.climate, "cover": s.cover, "date": s.datePlatform, "datetime": s.datetimePlatform, "device_tracker": s.deviceTracker, "event": s.event, "fan": s.fan, "humidifier": s.humidifierPlatform, "image": s.imagePlatform, "lawn_mower": s.lawnMowerPlatform, "light": s.light, "lock": s.lock, "notify": s.notifyPlatform, "number": s.number, "scene": s.scenePlatform,
		"select": s.selectPlatform, "sensor": s.sensor, "siren": s.sirenPlatform, "switch": s.switchPlatform, "text": s.text, "time": s.timePlatform, "update": s.update, "vacuum": s.vacuumPlatform, "valve": s.valve, "water_heater": s.waterHeaterPlatform,
	} {
		y, disc := fn()
		s.platform[d] = [2]schema.Validator{y, disc}
	}
	return s
}

var platformCtors = map[string]func(*MQTT, *pyval.Dict, *configentries.Entry, *discoveryPayload) platformEntity{
	"alarm_control_panel": newAlarmControlPanel,
	"binary_sensor":       newBinarySensor,
	"button":              newButton,
	"camera":              newCamera,
	"climate":             newClimate,
	"cover":               newCover,
	"date":                newDate,
	"datetime":            newDateTime,
	"device_tracker":      newDeviceTracker,
	"event":               newEvent,
	"fan":                 newFan,
	"humidifier":          newHumidifier,
	"image":               newImage,
	"lawn_mower":          newLawnMower,
	"light":               newLight,
	"lock":                newLock,
	"notify":              newNotify,
	"number":              newNumber,
	"scene":               newScene,
	"select":              newSelect,
	"sensor":              newSensor,
	"siren":               newSiren,
	"switch":              newSwitch,
	"text":                newText,
	"time":                newTimeEntity,
	"update":              newUpdate,
	"vacuum":              newVacuum,
	"valve":               newValve,
	"water_heater":        newWaterHeater,
}

// platformSetups are the entry's PlatformSetup functions
// (async_setup_entry of the platforms).
func (m *MQTT) platformSetups() map[string]configentries.PlatformSetup {
	out := map[string]configentries.PlatformSetup{}
	for _, d := range hagoPlatforms {
		out[d] = func(ctx context.Context, e *configentries.Entry, p *entity.Platform) error {
			sc := m.schemas.platform[d]
			ctor := platformCtors[d]
			h := &platformHelper{m: m, domain: d, entry: e, p: p, yamlSchema: sc[0], discoverySchema: sc[1],
				newEntity: func(conf *pyval.Dict, disc *discoveryPayload) platformEntity { return ctor(m, conf, e, disc) }}
			m.mu.Lock()
			m.helpers[d] = h
			m.mu.Unlock()
			h.setupYAML(ctx)
			return nil
		}
	}
	return out
}

func (m *MQTT) platformHelper(domain string) *platformHelper {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.helpers[domain]
}

func (m *MQTT) platformLoaded(domain string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loaded[domain]
}

func (m *MQTT) currentEntry() *configentries.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entry
}

// forwardPlatforms is async_forward_entry_setup_and_setup_discovery for
// the entity platforms hago has.
func (m *MQTT) forwardPlatforms(ctx context.Context, e *configentries.Entry, domains []string) {
	var todo []string
	m.mu.Lock()
	for _, d := range domains {
		if !m.loaded[d] && slices.Contains(hagoPlatforms, d) && !slices.Contains(todo, d) {
			todo = append(todo, d)
		}
	}
	m.mu.Unlock()
	if len(todo) == 0 {
		return
	}
	sort.Strings(todo)
	if err := m.o.ConfigEntries.ForwardSetups(ctx, e, todo); err != nil {
		m.log.Error(err.Error())
		return
	}
	m.mu.Lock()
	for _, d := range todo {
		m.loaded[d] = true
	}
	m.mu.Unlock()
}

// platformsInUse is platforms_from_config plus _platforms_in_use.
//
// shortcut: no subentries (the device subentry flow is not ported).
func (m *MQTT) platformsInUse(e *configentries.Entry) []string {
	var out []string
	m.mu.Lock()
	for _, it := range m.yaml.Items {
		for _, k := range it.(*pyval.Dict).Keys() {
			if p := k.(string); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	m.mu.Unlock()
	for _, en := range m.o.Entities.Registries().Entities.ForConfigEntry(e.EntryID) {
		if d, _, _ := strings.Cut(en.EntityID, "."); !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// yamlItems are the mqtt: items of a platform.
func (m *MQTT) yamlItems(domain string) []any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []any
	for _, it := range m.yaml.Items {
		if v, ok := it.(*pyval.Dict).GetStr(domain); ok {
			out = append(out, v.(*pyval.List).Items...)
		}
	}
	return out
}

// refreshIssues is async_refresh_mqtt_issues: the invalid item issues not
// created again by fn are deleted.
func (m *MQTT) refreshIssues(fn func()) {
	m.mu.Lock()
	m.issuesSeen = map[string]bool{}
	m.mu.Unlock()
	fn()
	m.mu.Lock()
	seen := m.issuesSeen
	m.issuesSeen = nil
	m.mu.Unlock()
	if m.o.Issues == nil {
		return
	}
	for _, is := range m.o.Issues.List() {
		if is.Domain == Domain && strings.HasPrefix(is.IssueID, invalidConfigPrefix) && !seen[is.IssueID] {
			m.o.Issues.Delete(Domain, is.IssueID)
		}
	}
}

// invalidYAML reports an invalid YAML item (the except branch of
// _async_setup_entities).
func (m *MQTT) invalidYAML(domain string, item any, err error) {
	var file, line any = "?", "?"
	m.mu.Lock()
	cfg := m.yamlCfg
	m.mu.Unlock()
	if cfg == nil {
		cfg = m.o.Config
	}
	if cfg != nil {
		if p, ok := cfg.Refs.Of(item); ok {
			file, line = p.File, int64(p.Line)
		}
	}
	dump := yamlDump(item)
	sum := sha256.Sum256([]byte(domain + "\n" + dump))
	id := invalidConfigPrefix + hex.EncodeToString(sum[:])[:16]
	m.mu.Lock()
	if m.issuesSeen != nil {
		m.issuesSeen[id] = true
	}
	m.mu.Unlock()
	if m.o.Issues != nil {
		entryID := m.currentEntry().EntryID
		_, _ = m.o.Issues.GetOrCreate(Domain, id, registry.IssueCreate{
			ConfigEntryID: &entryID, IssueDomain: &domain, Severity: registry.SeverityError,
			LearnMoreURL:   new("https://www.home-assistant.io/integrations/" + domain + ".mqtt/"),
			TranslationKey: "invalid_platform_config",
			TranslationPlaceholders: pyval.DictOf("domain", domain, "config_file", file, "line", line,
				"config", dump, "error", err.Error()),
		})
	}
	m.log.Error(fmt.Sprintf("%s for manually configured MQTT %s item, in %s, line %s Got %s",
		err.Error(), domain, pyval.Str(file), pyval.Str(line), pyval.Repr(item)))
}

// yamlDump is util.yaml.dump of a configuration item.
func yamlDump(v any) string {
	b, err := hayaml.Dump(toYAML(v))
	if err != nil {
		return pyval.Repr(v)
	}
	return string(b)
}

func toYAML(v any) *hayaml.Value {
	switch x := v.(type) {
	case nil:
		return &hayaml.Value{Kind: hayaml.Null}
	case bool:
		return &hayaml.Value{Kind: hayaml.Bool, B: x}
	case int64:
		return &hayaml.Value{Kind: hayaml.Int, I: x}
	case *big.Int:
		return &hayaml.Value{Kind: hayaml.Int, Big: x}
	case float64:
		return &hayaml.Value{Kind: hayaml.Float, F: x}
	case string:
		return &hayaml.Value{Kind: hayaml.String, S: x}
	case *pyval.List:
		out := &hayaml.Value{Kind: hayaml.Seq}
		for _, it := range x.Items {
			out.Seq = append(out.Seq, toYAML(it))
		}
		return out
	case *pyval.Dict:
		out := &hayaml.Value{Kind: hayaml.Map}
		for i := range x.Len() {
			k, val := x.At(i)
			out.Map = append(out.Map, hayaml.Pair{Key: toYAML(k), Value: toYAML(val)})
		}
		return out
	}
	return &hayaml.Value{Kind: hayaml.String, S: pyval.Str(v)}
}

// onConnection connects to MQTT_CONNECTION_STATE.
func (m *MQTT) onConnection(fn func(bool)) (remove func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextHook
	m.nextHook++
	m.connHooks[id] = fn
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.connHooks, id)
	}
}

// connectionChanged sends MQTT_CONNECTION_STATE.
func (m *MQTT) connectionChanged(connected bool) {
	m.mu.Lock()
	hooks := make([]func(bool), 0, len(m.connHooks))
	ids := make([]int, 0, len(m.connHooks))
	for id := range m.connHooks {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		hooks = append(hooks, m.connHooks[id])
	}
	m.mu.Unlock()
	for _, fn := range hooks {
		fn(connected)
	}
}

// removeYAMLEntities removes the YAML entities of every platform (the
// reload service).
func (m *MQTT) removeYAMLEntities(ctx context.Context) []*platformHelper {
	m.mu.Lock()
	hs := make([]*platformHelper, 0, len(m.helpers))
	for _, d := range hagoPlatforms {
		if h := m.helpers[d]; h != nil {
			hs = append(hs, h)
		}
	}
	m.mu.Unlock()
	for _, h := range hs {
		h.removeYAML(ctx)
	}
	return hs
}

// goTask runs fn in the background, tracked for Settle without sync.WaitGroup
// Add(0->1)/Wait races when live broker callbacks spawn tasks concurrently.
func (m *MQTT) goTask(fn func()) {
	m.tasksMu.Lock()
	if m.tasksN == 0 {
		m.tasksDone = make(chan struct{})
	}
	m.tasksN++
	m.tasksMu.Unlock()
	go func() {
		defer func() {
			m.tasksMu.Lock()
			m.tasksN--
			if m.tasksN == 0 {
				close(m.tasksDone)
			}
			m.tasksMu.Unlock()
		}()
		fn()
	}()
}

// Settle waits for the background discovery work (tests).
func (m *MQTT) Settle() {
	for {
		m.tasksMu.Lock()
		n := m.tasksN
		ch := m.tasksDone
		m.tasksMu.Unlock()
		if n == 0 || ch == nil {
			return
		}
		<-ch
	}
}
