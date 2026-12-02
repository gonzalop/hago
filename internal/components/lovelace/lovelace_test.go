package lovelace

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// Reading a dashboard while it is saved must not race (go test -race).
func TestDashboardConcurrentSave(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	d := newDashboard(h, nil)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() { defer wg.Done(); _ = d.save(pyval.DictOf("views", pyval.NewList(int64(i)))) }()
		go func() { defer wg.Done(); _, _ = d.config(false) }()
	}
	wg.Wait()
	if c, err := d.config(false); err != nil || c == nil {
		t.Fatalf("config %v %v", c, err)
	}
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// reload_resources re-reads the YAML resources (or ui-lovelace.yaml's)
// and warns about missing /local files.
func TestReloadYAMLResources(t *testing.T) {
	dir := t.TempDir()
	var logs logBuf
	log := slog.New(slog.NewTextHandler(&logs, nil))
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := &Lovelace{hass: h, log: log, resourceMode: modeStorage,
		loadYAML: func() (*config.Config, error) { return config.Load(dir, log) }}
	if err := l.reloadResources(nil); err == nil || !strings.Contains(err.Error(), "only be reloaded when they are configured in YAML") {
		t.Fatalf("storage mode: %v", err)
	}
	l.resourceMode = modeYAML
	write("configuration.yaml", "lovelace:\n  resource_mode: yaml\n  resources:\n    - url: /local/x.js\n      type: module\n"+
		"    - url: https://cdn.example.com/y.js\n      type: js\n")
	if err := l.reloadResources(nil); err != nil {
		t.Fatal(err)
	}
	if got := pyval.Repr(l.yamlRes); got != "[{'url': '/local/x.js', 'type': 'module'}, {'url': 'https://cdn.example.com/y.js', 'type': 'js'}]" {
		t.Fatalf("resources %s", got)
	}
	if want := "Lovelace resource /local/x.js was not found at " + filepath.Join(dir, "www", "x.js"); !strings.Contains(logs.String(), want) ||
		strings.Contains(logs.String(), "y.js was not found") {
		t.Fatalf("logs %s", logs.String())
	}
	write("configuration.yaml", "lovelace:\n  resources: 5\n")
	if err := l.reloadResources(nil); err == nil || err.Error() != "Config validation failed" {
		t.Fatalf("invalid: %v", err)
	}
	write("configuration.yaml", "lovelace:\n")
	write("ui-lovelace.yaml", "resources:\n  - url: /hacsfiles/z.js\n    type: module\n")
	if err := l.reloadResources(nil); err != nil {
		t.Fatal(err)
	}
	if got := pyval.Repr(l.yamlRes); got != "[{'url': '/hacsfiles/z.js', 'type': 'module'}]" ||
		!strings.Contains(logs.String(), "Resources need to be specified in your configuration.yaml") {
		t.Fatalf("ui-lovelace.yaml resources %s", got)
	}
	write("configuration.yaml", "lovelace: !include nope.yaml\n")
	if err := l.reloadResources(nil); err == nil || !strings.Contains(err.Error(), "Failed to reload dashboard resources") {
		t.Fatalf("load error: %v", err)
	}
}

// A YAML dashboard is read-only and counts in system health.
func TestYAMLDashboard(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	d := newYAMLDashboard(h, "my-dash", pyval.DictOf("filename", "d.yaml", "title", "D"))
	if info, err := d.info(); err != nil || pyval.Repr(info) != "{'mode': 'yaml', 'error': '"+filepath.Join(dir, "d.yaml")+" not found'}" {
		t.Fatalf("info %v %v", info, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d.yaml"), []byte("views:\n  - {}\n  - {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := d.info(); err != nil || pyval.Repr(info) != "{'mode': 'yaml', 'views': 2}" {
		t.Fatalf("info %v %v", info, err)
	}
	if err := d.save(pyval.NewDict()); err == nil || err.Error() != "Not supported" {
		t.Fatalf("save %v", err)
	}
}

// loadResources must not panic when the default dashboard config is a string.
func TestLoadResourcesStringDashboardConfig(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	def := newDashboard(h, nil)
	if err := def.save("title: raw string dashboard"); err != nil {
		t.Fatal(err)
	}
	l := &Lovelace{hass: h, log: log, def: def}
	store := storage.New(h, 1, 1, "lovelace_resources", storage.Options{})
	v, err := l.loadResources(store)
	if err != nil || v != nil {
		t.Fatalf("loadResources = (%v, %v), want (nil, nil)", v, err)
	}
}

// loadResources must not mutate resource dicts inside the cached dashboard config.
func TestLoadResourcesDoesNotMutateCachedConfig(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	def := newDashboard(h, nil)
	origRes := pyval.DictOf("url", "/local/card.js", "type", "module")
	if err := def.save(pyval.DictOf("views", pyval.NewList(), "resources", pyval.NewList(origRes))); err != nil {
		t.Fatal(err)
	}
	l := &Lovelace{hass: h, log: log, def: def}
	store := storage.New(h, 1, 1, "lovelace_resources", storage.Options{})
	v, err := l.loadResources(store)
	if err != nil || v == nil {
		t.Fatalf("loadResources = (%v, %v), want non-nil data", v, err)
	}
	if _, hasID := origRes.GetStr("id"); hasID {
		t.Fatal("loadResources mutated cached resource dict in place")
	}
	itemsVal, _ := v.(*pyval.Dict).GetStr("items")
	items := itemsVal.(*pyval.List)
	if len(items.Items) != 1 {
		t.Fatalf("items len = %d, want 1", len(items.Items))
	}
	if id, ok := items.Items[0].(*pyval.Dict).GetStr("id"); !ok || pyval.Str(id) == "" {
		t.Fatalf("imported resource missing id: %v", items.Items[0])
	}
}
