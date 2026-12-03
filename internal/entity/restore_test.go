package entity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

const restoreGolden = "../../testdata/golden/entity/restore"

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func restoreFile(t *testing.T, h *core.Hass) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.ConfigDir, storage.Dir, RestoreStorageKey))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestGoldenRestoreState loads a core.restore_state written by HA and
// must write what HA writes after loading it, and answer the same lookups.
func TestGoldenRestoreState(t *testing.T) {
	var lk struct {
		Now     string                     `json:"now"`
		Lookups map[string]json.RawMessage `json:"lookups"`
	}
	b, err := os.ReadFile(filepath.Join(restoreGolden, "lookups.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &lk); err != nil {
		t.Fatal(err)
	}
	now, _ := core.ParseDatetime(lk.Now)
	dir := t.TempDir()
	copyFile(t, filepath.Join(restoreGolden, "core.entity_registry"), filepath.Join(dir, storage.Dir, "core.entity_registry"))
	copyFile(t, filepath.Join(restoreGolden, "core.restore_state.in"), filepath.Join(dir, storage.Dir, RestoreStorageKey))
	clk := core.NewManualClock(now)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(h, reg, Options{Translator: func(string, string, string) map[string]string { return nil }})
	if err := m.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	m.DumpStates()
	want, err := os.ReadFile(filepath.Join(restoreGolden, "core.restore_state.out"))
	if err != nil {
		t.Fatal(err)
	}
	if got := restoreFile(t, h); string(got) != string(want) {
		t.Errorf("dump differs from HA:\n got %s\nwant %s", got, want)
	}
	for id, raw := range lk.Lookups {
		var got any
		if s := m.restore.storedState(id); s != nil {
			got = s.AsDict()
		}
		g, _ := pyval.Orjson(got)
		v, _ := pyval.FromJSON(raw)
		w, _ := pyval.Orjson(v)
		if string(g) != string(w) {
			t.Errorf("lookup %s:\n got %s\nwant %s", id, g, w)
		}
	}
}

type restoreLamp struct {
	Toggle
	Restore
	level int
}

type levelData struct{ level int }

func (d levelData) AsDict() *pyval.Dict { return pyval.DictOf("level", int64(d.level)) }

func (l *restoreLamp) ExtraRestoreStateData() (ExtraStoredData, error) {
	return levelData{l.level}, nil
}

func newRestoreLamp(uid, name string) *restoreLamp {
	l := &restoreLamp{level: 3}
	if uid != "" {
		l.Attr.UniqueID = new(uid)
	}
	l.Attr.Name = Str(name)
	l.Attr.ShouldPoll = Set(false)
	l.AttrIsOn = new(true)
	return l
}

type restoredItem struct {
	State struct {
		EntityID string `json:"entity_id"`
		State    string `json:"state"`
	} `json:"state"`
	ExtraData        map[string]any `json:"extra_data"`
	LastSeen         string         `json:"last_seen"`
	EntityRegistryID *string        `json:"entity_registry_id"`
}

func readRestored(t *testing.T, h *core.Hass) map[string]restoredItem {
	t.Helper()
	var env struct {
		Data []restoredItem `json:"data"`
	}
	if err := json.Unmarshal(restoreFile(t, h), &env); err != nil {
		t.Fatal(err)
	}
	out := map[string]restoredItem{}
	for _, it := range env.Data {
		out[it.State.EntityID] = it
	}
	return out
}

func TestRestoreEntityLifecycle(t *testing.T) {
	e := newEnv(t, nil)
	if err := e.m.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p := e.m.NewPlatform("light", "demo", PlatformOptions{})
	reged, plain, other := newRestoreLamp("u1", "Reg"), newRestoreLamp("", "Plain"), &goldenEntity{}
	other.Attr.Name = Str("Other")
	other.Attr.ShouldPoll = Set(false)
	if err := p.AddEntities(ctx, []Entity{reged, plain, other}, false, nil); err != nil {
		t.Fatal(err)
	}
	e.m.DumpStates()
	got := readRestored(t, e.hass)
	if len(got) != 2 {
		t.Fatalf("dumped %v", got)
	}
	r := got["light.reg"]
	if r.State.State != StateOn || r.ExtraData["level"] != float64(3) || r.EntityRegistryID == nil || *r.EntityRegistryID != reged.RegistryEntry().ID {
		t.Fatalf("light.reg item %+v", r)
	}
	if p := got["light.plain"]; p.EntityRegistryID != nil || p.LastSeen != "2026-06-15T12:00:00+00:00" {
		t.Fatalf("light.plain item %+v", p)
	}

	// Removed and re-added while running: the last state is kept.
	Apply(reged, func() { reged.AttrIsOn = new(false); reged.level = 7 })
	p.RemoveEntity(ctx, "light.reg")
	again := newRestoreLamp("u1", "Reg")
	if err := p.AddEntities(ctx, []Entity{again}, false, nil); err != nil {
		t.Fatal(err)
	}
	if s := again.LastState(); s == nil || s.State != StateOff {
		t.Fatalf("last state after re-add %v", s)
	}
	if x, ok := again.LastExtraData().(levelData); !ok || x.level != 7 {
		t.Fatalf("last extra data %#v", again.LastExtraData())
	}

	// Renamed in place: tracked and restorable under the new id.
	if _, err := e.reg.Entities.UpdateEntity("light.reg", registry.EntityUpdate{NewEntityID: Set("light.renamed")}); err != nil {
		t.Fatal(err)
	}
	e.m.DumpStates()
	got = readRestored(t, e.hass)
	if _, ok := got["light.renamed"]; !ok || len(got) != 2 {
		t.Fatalf("after rename %v", got)
	}

	// Periodic dump.
	Apply(plain, func() { plain.AttrIsOn = new(false) })
	e.clock.Advance(StateDumpInterval)
	if s := readRestored(t, e.hass)["light.plain"]; s.State.State != StateOff || s.LastSeen != "2026-06-15T12:15:00+00:00" {
		t.Fatalf("periodic dump %+v", s)
	}

	// Removed: kept until it expires.
	p.RemoveEntity(ctx, "light.plain")
	e.clock.Advance(StateExpiration - time.Second)
	e.m.DumpStates()
	if _, ok := readRestored(t, e.hass)["light.plain"]; !ok {
		t.Fatal("removed entity dropped before expiry")
	}
	e.clock.Advance(2 * time.Second)
	e.m.DumpStates()
	if _, ok := readRestored(t, e.hass)["light.plain"]; ok {
		t.Fatal("expired entity kept")
	}

	// Stop dumps at final write.
	Apply(again, func() { again.AttrIsOn = new(true) })
	e.hass.Stop(ctx)
	if s := readRestored(t, e.hass)["light.renamed"]; s.State.State != StateOn {
		t.Fatalf("dump at stop %+v", s)
	}
}

// A state stored by entity id is re-indexed by the registry entry created
// for it, so a later rename keeps it.
func TestRestoreIndexedByCreatedEntry(t *testing.T) {
	dir := t.TempDir()
	item := `{"state":{"entity_id":"light.x","state":"on","attributes":{},"last_changed":"2026-06-15T11:00:00+00:00","last_reported":"2026-06-15T11:00:00+00:00","last_updated":"2026-06-15T11:00:00+00:00","context":{"id":"01J0000000000000000000000A","parent_id":null,"user_id":null}},"extra_data":null,"last_seen":"2026-06-15T11:00:00+00:00","entity_registry_id":null}`
	env := `{"version":1,"minor_version":1,"key":"core.restore_state","data":[` + item + `]}`
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, RestoreStorageKey), []byte(env), 0o644); err != nil {
		t.Fatal(err)
	}
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := NewManager(h, reg, Options{Translator: func(string, string, string) map[string]string { return nil }})
	if err := m.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	h.Start()
	p := m.NewPlatform("light", "demo", PlatformOptions{})
	l := newRestoreLamp("u1", "X")
	if err := p.AddEntities(context.Background(), []Entity{l}, false, nil); err != nil {
		t.Fatal(err)
	}
	if s := l.LastState(); s == nil || s.State != StateOn {
		t.Fatalf("last state %v", s)
	}
	if _, err := reg.Entities.UpdateEntity("light.x", registry.EntityUpdate{NewEntityID: Set("light.y")}); err != nil {
		t.Fatal(err)
	}
	s := l.LastState()
	if s == nil || s.EntityID != "light.y" || !strings.HasPrefix(s.LastChanged.String(), "2026-06-15 11:00:00") {
		t.Fatalf("last state after rename %v", s)
	}
}
