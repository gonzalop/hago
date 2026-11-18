package homeassistant

import (
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

func setup(t *testing.T, dir string) (*core.Hass, *registry.Registries, *ExposedEntities) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: httpapi.NewServer(h, conf, httpapi.Options{}),
		Config: coreconfig.New(h, coreconfig.Options{})})
	if err != nil {
		t.Fatal(err)
	}
	e, err := SetupExposedEntities(h, reg.Entities, ws)
	if err != nil {
		t.Fatal(err)
	}
	return h, reg, e
}

// TestRegistryOptions covers registered entities, whose settings live in
// their entity registry options (the websocket golden has none).
func TestRegistryOptions(t *testing.T) {
	_, reg, e := setup(t, t.TempDir())
	light, err := reg.Entities.GetOrCreate("light", "test", "l", registry.EntityCreate{})
	if err != nil {
		t.Fatal(err)
	}
	config := "config"
	diag, err := reg.Entities.GetOrCreate("light", "test", "d",
		registry.EntityCreate{EntityCategory: registry.Set(&config)})
	if err != nil {
		t.Fatal(err)
	}
	temp := "temperature"
	sensor, err := reg.Entities.GetOrCreate("sensor", "test", "s",
		registry.EntityCreate{OriginalDeviceClass: registry.Set(&temp)})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		assistant, id string
		want          bool
	}{
		{"conversation", light.EntityID, true},
		{"cloud.alexa", light.EntityID, false}, // expose_new is off
		{"conversation", diag.EntityID, false}, // entity category
		{"conversation", sensor.EntityID, true},
	} {
		if got := e.ShouldExpose(c.assistant, c.id); got != c.want {
			t.Errorf("ShouldExpose(%s, %s) = %v, want %v", c.assistant, c.id, got, c.want)
		}
	}

	if err := e.SetOption("conversation", light.EntityID, "should_expose", false); err != nil {
		t.Fatal(err)
	}
	if err := e.SetOption("cloud.alexa", light.EntityID, "should_expose", true); err != nil {
		t.Fatal(err)
	}
	opts := reg.Entities.Get(light.EntityID).Options
	if got, want := pyval.Repr(opts), "{'conversation': {'should_expose': False}, 'cloud.alexa': {'should_expose': True}}"; got != want {
		t.Errorf("registry options %s, want %s", got, want)
	}
	if e.ShouldExpose("conversation", light.EntityID) {
		t.Error("light still exposed to conversation")
	}
	if got := pyval.Repr(e.exposedTo(light.EntityID)); got != "{'cloud.alexa': True}" {
		t.Errorf("exposedTo %s", got)
	}
}

// TestStore checks that the settings of unregistered entities and the
// assistants' expose_new are stored.
func TestStore(t *testing.T) {
	dir := t.TempDir()
	_, _, e := setup(t, dir)
	if err := e.SetOption("conversation", "light.x", "should_expose", false); err != nil {
		t.Fatal(err)
	}
	e.SetExposeNew("cloud.alexa", true)
	if err := e.store.Flush(); err != nil {
		t.Fatal(err)
	}
	_, _, e = setup(t, dir)
	if e.ShouldExpose("conversation", "light.x") {
		t.Error("light.x exposed after reload")
	}
	if !e.ExposeNew("cloud.alexa") {
		t.Error("cloud.alexa expose_new lost after reload")
	}
}
