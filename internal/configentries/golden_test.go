package configentries

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

type goldenRecord struct {
	Step     map[string]json.RawMessage
	Result   json.RawMessage
	Entries  json.RawMessage
	Changes  [][2]string
	Calls    [][2]string
	Entities json.RawMessage
	Devices  json.RawMessage
	Issues   json.RawMessage
	States   json.RawMessage
	Logs     [][2]string
}

type goldenScenario struct {
	Scenario struct {
		Entries []json.RawMessage
		Devices []struct {
			ID            string `json:"id"`
			ConfigEntryID string `json:"config_entry_id"`
		}
	}
	Records []goldenRecord
}

// logCapture keeps the WARNING+ lines and the INFO lines about retries, as
// the recorder does.
type logCapture struct {
	mu    sync.Mutex
	lines [][2]string
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	level := ""
	switch {
	case r.Level >= slog.LevelError:
		level = "ERROR"
	case r.Level >= slog.LevelWarn:
		level = "WARNING"
	case r.Level >= slog.LevelInfo && strings.Contains(r.Message, "Retrying"):
		level = "INFO"
	default:
		return nil
	}
	c.mu.Lock()
	c.lines = append(c.lines, [2]string{level, r.Message})
	c.mu.Unlock()
	return nil
}
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }
func (c *logCapture) take() [][2]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.lines
	c.lines = nil
	return out
}

// goldenIntegration is the recorder's mock integrations: what an entry
// does comes from its data.
type goldenIntegration struct {
	m        *Manager
	mu       sync.Mutex
	calls    [][2]string
	attempts map[string]int
}

func (g *goldenIntegration) call(what, id string) {
	g.mu.Lock()
	g.calls = append(g.calls, [2]string{what, id})
	g.mu.Unlock()
}

func dataStr(e *Entry, key string) string {
	v, _ := e.Data().GetStr(key)
	s, _ := v.(string)
	return s
}

func dataList(e *Entry, key string) []string {
	v, _ := e.Data().GetStr(key)
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i], _ = x.(string)
	}
	return out
}

func outcomeErr(text string) error {
	kind, rest, _ := strings.Cut(text, ":")
	switch kind {
	case "not_ready":
		return &core.ConfigEntryNotReady{Msg: rest}
	case "not_ready_after":
		secs, msg, _ := strings.Cut(rest, ":")
		var s float64
		_, _ = fmt.Sscan(secs, &s)
		d := time.Duration(s * float64(time.Second))
		return &core.ConfigEntryNotReady{Msg: msg, RetryAfter: &d}
	case "error":
		return &core.ConfigEntryError{Msg: rest}
	case "exception":
		return errors.New(rest)
	}
	return nil
}

func (g *goldenIntegration) setup(ctx context.Context, e *Entry) error {
	g.call("setup", e.EntryID)
	g.mu.Lock()
	n := g.attempts[e.EntryID]
	g.attempts[e.EntryID] = n + 1
	g.mu.Unlock()
	plan := dataList(e, "setup")
	if len(plan) == 0 {
		plan = []string{"ok"}
	}
	if err := outcomeErr(plan[min(n, len(plan)-1)]); err != nil {
		return err
	}
	e.OnUnload(func() { g.call("on_unload", e.EntryID) })
	e.OnUnload(e.AddUpdateListener(func(context.Context, *Entry) { g.call("update_listener", e.EntryID) }))
	if fwd := dataList(e, "forward"); fwd != nil {
		return g.m.ForwardSetups(ctx, e, fwd)
	}
	return nil
}

func (g *goldenIntegration) unload(ctx context.Context, e *Entry) error {
	g.call("unload", e.EntryID)
	if u := dataStr(e, "unload"); strings.HasPrefix(u, "error:") {
		return errors.New(strings.TrimPrefix(u, "error:"))
	}
	if fwd := dataList(e, "forward"); fwd != nil {
		g.m.UnloadPlatforms(ctx, e, fwd)
	}
	return nil
}

func (g *goldenIntegration) migrate(_ context.Context, e *Entry) error {
	g.call("migrate", e.EntryID)
	if err := outcomeErr(dataStr(e, "migrate")); err != nil {
		return err
	}
	_, err := g.m.Update(e, Update{MinorVersion: new(2)})
	return err
}

func (g *goldenIntegration) sensors(ctx context.Context, e *Entry, p *entity.Platform) error {
	g.call("sensor_setup", e.EntryID)
	v, _ := e.Data().GetStr("entities")
	l, _ := v.(*pyval.List)
	var ents []entity.Entity
	for _, x := range l.Items {
		spec := x.(*pyval.Dict)
		get := func(k string) any { v, _ := spec.GetStr(k); return v }
		s := &sensor.Entity{}
		uid, name := get("unique_id").(string), get("name").(string)
		s.Attr.UniqueID = &uid
		s.Attr.Name = entity.Set(&name)
		s.Attr.HasEntityName = entity.Set(true)
		s.AttrNativeValue = get("state")
		if dev, ok := get("device").(string); ok {
			title := strings.ToUpper(dev[:1]) + dev[1:]
			s.Attr.DeviceInfo = &registry.DeviceInfo{Identifiers: [][2]string{{"golden", dev}}, Name: registry.Set(&title)}
		}
		ents = append(ents, s)
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/configentries/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]goldenScenario
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		t.Run(name, func(t *testing.T) { replay(t, cases[name]) })
	}
}

func writeStore(t *testing.T, dir, key string, version, minor int, data any) {
	b, err := json.Marshal(map[string]any{"version": version, "minor_version": minor, "key": key, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, key), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const seeded = "2026-06-14T12:00:00+00:00"

func seedDevice(id, entryID string) map[string]any {
	return map[string]any{
		"area_id": nil, "config_entry_id": entryID, "config_subentry_id": nil, "configuration_url": nil,
		"connections": []any{}, "created_at": seeded, "disabled_by": nil, "entry_type": nil, "hw_version": nil, "id": id,
		"identifiers": [][]string{{"golden", id}}, "labels": []any{}, "composite_device_id": nil,
		"composite_primary_config_entry": nil, "split_at": nil, "manufacturer": nil, "model": nil, "model_id": nil,
		"modified_at": seeded, "name_by_user": nil, "name": id, "has_composite_identifiers": false,
		"primary_config_entry": entryID, "serial_number": nil, "sw_version": nil, "via_device_id": nil,
	}
}

func replay(t *testing.T, gs goldenScenario) {
	dir := t.TempDir()
	writeStore(t, dir, StorageKey, 1, 5, map[string]any{"entries": gs.Scenario.Entries})
	if len(gs.Scenario.Devices) > 0 {
		var devs []any
		for _, d := range gs.Scenario.Devices {
			devs = append(devs, seedDevice(d.ID, d.ConfigEntryID))
		}
		writeStore(t, dir, registry.DeviceStorageKey, 3, 4, map[string]any{"devices": devs, "child_devices": []any{}, "deleted_devices": []any{}})
	}
	logs := &logCapture{}
	log := slog.New(logs)
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	m := New(h, Options{Log: log, Store: storage.Options{AfterFunc: noTimers}})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, ConfigEntries: m, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	ents := entity.NewManager(h, reg, entity.Options{Log: log, Translator: func(string, string, string) map[string]string { return nil }})
	comps := map[string]bool{}
	m.Attach(Env{Registries: reg, Entities: ents, AddComponent: func(c string) { comps[c] = true },
		Component: func(d string) *entity.Component {
			if c := ents.Component(d); c != nil {
				return c
			}
			if d == sensor.Domain {
				return sensor.Setup(ents)
			}
			return nil
		}})
	g := &goldenIntegration{m: m, attempts: map[string]int{}}
	m.Register(&Integration{Domain: "golden", Flow: &Flow{Version: 1, MinorVersion: 2}, Setup: g.setup, Unload: g.unload,
		Migrate: g.migrate, Remove: func(_ context.Context, e *Entry) error { g.call("remove", e.EntryID); return nil },
		Platforms: map[string]PlatformSetup{sensor.Domain: g.sensors}})
	m.Register(&Integration{Domain: "golden_nounload", Flow: &Flow{Version: 1, MinorVersion: 1}, Setup: g.setup})
	var changes [][2]string
	var cmu sync.Mutex
	m.Subscribe(func(c Change, e *Entry) {
		cmu.Lock()
		changes = append(changes, [2]string{string(c), e.EntryID})
		cmu.Unlock()
	})
	ctx := context.Background()
	for i, rec := range gs.Records {
		var op string
		_ = json.Unmarshal(rec.Step["op"], &op)
		str := func(k string) string { var s string; _ = json.Unmarshal(rec.Step[k], &s); return s }
		var result any
		var err error
		switch op {
		case "load":
		case "setup_domain":
			m.SetupDomain(ctx, str("domain"))
			result = true
		case "start":
			h.Start()
		case "advance":
			var secs float64
			_ = json.Unmarshal(rec.Step["seconds"], &secs)
			clk.Advance(time.Duration(secs * float64(time.Second)))
		case "setup":
			result, err = m.Setup(ctx, str("entry"))
		case "unload":
			result, err = m.Unload(ctx, str("entry"))
		case "reload":
			result, err = m.Reload(ctx, str("entry"))
		case "remove":
			var restart bool
			if restart, err = m.Remove(ctx, str("entry")); err == nil {
				result = map[string]any{"require_restart": restart}
			}
		case "disable":
			result, err = m.SetDisabledBy(ctx, str("entry"), new(DisabledByUser))
		case "enable":
			result, err = m.SetDisabledBy(ctx, str("entry"), nil)
		case "update":
			e := m.Entry(str("entry"))
			result, err = m.Update(e, decodeUpdate(t, rec.Step["changes"]))
		case "entity_update":
			var changes struct {
				DisabledBy *string `json:"disabled_by"`
			}
			_ = json.Unmarshal(rec.Step["changes"], &changes)
			_, err = reg.Entities.UpdateEntity(str("entity_id"), registry.EntityUpdate{DisabledBy: registry.Set(changes.DisabledBy)})
		case "store":
			if err := m.Flush(); err != nil {
				t.Fatal(err)
			}
			b, rerr := os.ReadFile(filepath.Join(dir, storage.Dir, StorageKey))
			if rerr != nil {
				t.Fatal(rerr)
			}
			var env struct{ Data any }
			_ = json.Unmarshal(b, &env)
			result = env.Data
		default:
			t.Fatalf("unknown op %s", op)
		}
		m.Wait()
		where := fmt.Sprintf("record %d %s", i, op)
		if err != nil {
			result = errName(err) + ": " + err.Error()
		}
		if op != "load" && op != "start" && op != "advance" && op != "entity_update" {
			sameJSON(t, where+" result", result, rec.Result)
		}
		entries := []any{}
		for _, e := range m.Entries("", true, true) {
			entries = append(entries, e.JSON())
		}
		sameJSON(t, where+" entries", pyjson(t, pyval.NewList(entries...)), rec.Entries)
		cmu.Lock()
		gotChanges := changes
		changes = nil
		cmu.Unlock()
		samePerEntry(t, where+" changes", gotChanges, rec.Changes)
		g.mu.Lock()
		gotCalls := g.calls
		g.calls = nil
		g.mu.Unlock()
		samePerEntry(t, where+" calls", gotCalls, rec.Calls)
		sameJSON(t, where+" entities", entitiesOf(reg), rec.Entities)
		sameJSON(t, where+" devices", devicesOf(reg), rec.Devices)
		// HA's bootstrap.async_load_base_functionality runs issue_registry.async_load
		// and config_entries.async_initialize concurrently in asyncio.gather; when
		// config_entries finishes first, issue_registry._async_load overwrites
		// self.issues with {} and drops the unique_id collision issue created on load.
		// Subsequent steps (update/remove) still verify full collision issue parity.
		if op != "load" || string(rec.Issues) != "[]" {
			sameJSON(t, where+" issues", issuesOf(t, reg), rec.Issues)
		}
		states := map[string]string{}
		for _, s := range h.States.All() {
			states[s.EntityID] = s.State
		}
		sameJSON(t, where+" states", states, rec.States)
		got, want := logs.take(), rec.Logs
		if op == "start" || op == "advance" {
			// Retries run in their own goroutines.
			got, want = sortedLines(got), sortedLines(want)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s logs\n got %q\nwant %q", where, got, want)
		}
	}
	h.Stop(ctx)
}

func errName(err error) string {
	switch err.(type) {
	case *OperationNotAllowedError:
		return "OperationNotAllowed"
	case *UnknownEntryError:
		return "UnknownEntry"
	}
	return fmt.Sprintf("%T", err)
}

func decodeUpdate(t *testing.T, raw json.RawMessage) Update {
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*pyval.Dict)
	var u Update
	for i := range d.Len() {
		k, x := d.At(i)
		switch k {
		case "unique_id":
			u.UniqueID = &x
		case "title":
			u.Title = new(x.(string))
		case "options":
			u.Options = x.(*pyval.Dict)
		case "data":
			u.Data = x.(*pyval.Dict)
		case "pref_disable_polling":
			u.PrefDisablePolling = new(x.(bool))
		case "pref_disable_new_entities":
			u.PrefDisableNewEntities = new(x.(bool))
		default:
			t.Fatalf("update field %v", k)
		}
	}
	return u
}

func pyjson(t *testing.T, v any) json.RawMessage {
	b, err := pyval.Orjson(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sameJSON compares got (any JSON-marshalable value) with want as decoded
// JSON.
func sameJSON(t *testing.T, where string, got any, want json.RawMessage) {
	t.Helper()
	var gb []byte
	if raw, ok := got.(json.RawMessage); ok {
		gb = raw
	} else {
		var err error
		if gb, err = json.Marshal(got); err != nil {
			t.Fatal(err)
		}
	}
	if len(want) == 0 {
		want = json.RawMessage("null")
	}
	g, err1 := pyval.FromJSON(gb)
	w, err2 := pyval.FromJSON(want)
	if err1 != nil || err2 != nil {
		t.Fatalf("%s: %v %v", where, err1, err2)
	}
	if !pyval.Equal(g, w) || pyval.Repr(g) != pyval.Repr(w) {
		t.Errorf("%s\n got %s\nwant %s", where, pyval.Repr(g), pyval.Repr(w))
	}
}

// samePerEntry compares the sequences per entry id: HA runs the setups of
// a domain as concurrent tasks, so only each entry's order is fixed.
func samePerEntry(t *testing.T, where string, got, want [][2]string) {
	t.Helper()
	group := func(l [][2]string) map[string][]string {
		out := map[string][]string{}
		for _, x := range l {
			out[x[1]] = append(out[x[1]], x[0])
		}
		return out
	}
	g, w := group(got), group(want)
	if !maps.EqualFunc(g, w, slices.Equal) {
		t.Errorf("%s\n got %v\nwant %v", where, got, want)
	}
}

func entitiesOf(reg *registry.Registries) [][]any {
	out := [][]any{}
	for _, e := range reg.Entities.List() {
		var dev any
		if e.DeviceID != nil {
			if d := reg.Devices.Get(*e.DeviceID); d != nil && d.Name != nil {
				dev = *d.Name
			}
		}
		out = append(out, []any{e.EntityID, pyval.Ptr(e.ConfigEntryID), pyval.Ptr(e.DisabledBy), dev})
	}
	slices.SortFunc(out, func(a, b []any) int { return strings.Compare(a[0].(string), b[0].(string)) })
	return out
}

func devicesOf(reg *registry.Registries) [][]any {
	out := [][]any{}
	for _, d := range reg.Devices.List() {
		var name any
		if d.Name != nil {
			name = *d.Name
		}
		out = append(out, []any{name, d.ConfigEntryID, pyval.Ptr(d.DisabledBy)})
	}
	slices.SortFunc(out, func(a, b []any) int { return strings.Compare(fmt.Sprint(a[0]), fmt.Sprint(b[0])) })
	return out
}

func issuesOf(t *testing.T, reg *registry.Registries) json.RawMessage {
	l := pyval.NewList()
	for _, i := range reg.Issues.List() {
		var ph any
		if i.TranslationPlaceholders != nil {
			ph = i.TranslationPlaceholders
		}
		l.Items = append(l.Items, pyval.NewList(i.Domain, i.IssueID, pyval.Ptr(i.TranslationKey), ph))
	}
	return pyjson(t, l)
}

func sortedLines(l [][2]string) [][2]string {
	out := slices.Clone(l)
	slices.SortFunc(out, func(a, b [2]string) int { return strings.Compare(a[1], b[1]) })
	return out
}
