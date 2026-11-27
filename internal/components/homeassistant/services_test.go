package homeassistant

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// The websocket golden cannot stop HA, so stop and restart are checked
// here.
func TestStopRestart(t *testing.T) {
	env := platformtest.NewEnv(t)
	am, err := auth.New(env.Hass, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var got []bool
	SetupServices(Options{Auth: am, Entities: env.M, Stop: func(restart bool) { got = append(got, restart) }})
	call := func(service string, data *pyval.Dict) {
		t.Helper()
		if _, err := env.Hass.Services.Call(context.Background(), Domain, service, data,
			core.CallOptions{Blocking: true, Context: core.NewContext("", "")}); err != nil {
			t.Fatalf("%s: %v", service, err)
		}
	}
	call("stop", nil)
	call("restart", pyval.DictOf("safe_mode", true))
	call("check_config", nil)
	if len(got) != 2 || got[0] || !got[1] {
		t.Errorf("stop handler calls %v, want [false true]", got)
	}
}

// With an invalid configuration, check_config, restart and reload_all
// fail and the stop handler is not called.
func TestInvalidConfig(t *testing.T) {
	env := platformtest.NewEnv(t)
	am, err := auth.New(env.Hass, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	stops, notes := 0, 0
	SetupServices(Options{Auth: am, Entities: env.M, Stop: func(bool) { stops++ },
		CheckConfig: func() string { return "bad" },
		Notify:      func(string, string, string) { notes++ }})
	for service, want := range map[string]string{
		"check_config": "The system cannot check_config because the configuration is not valid: bad",
		"restart":      "The system cannot restart because the configuration is not valid: bad",
		"reload_all":   "Cannot quick reload all YAML configurations because the configuration is not valid: bad",
	} {
		_, err := env.Hass.Services.Call(context.Background(), Domain, service, nil,
			core.CallOptions{Blocking: true, Context: core.NewContext("", "")})
		if err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", service, err, want)
		}
	}
	if stops != 0 || notes != 2 {
		t.Errorf("stops = %d, notifications = %d; want 0 and 2", stops, notes)
	}
}

func TestReloadConfigEntry(t *testing.T) {
	env := platformtest.NewEnv(t)
	am, err := auth.New(env.Hass, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var reloaded []string
	SetupServices(Options{
		Auth:     am,
		Entities: env.M,
		ReloadConfigEntry: func(_ context.Context, entryID string) error {
			reloaded = append(reloaded, entryID)
			return nil
		},
	})
	if _, err := env.Hass.Services.Call(context.Background(), Domain, "reload_config_entry",
		pyval.DictOf("entry_id", "entry-1"),
		core.CallOptions{Blocking: true, Context: core.NewContext("", "")}); err != nil {
		t.Fatalf("reload by entry_id: %v", err)
	}
	if len(reloaded) != 1 || reloaded[0] != "entry-1" {
		t.Fatalf("reloaded = %v, want [entry-1]", reloaded)
	}

	// Target with no matching config entries returns ValueError message.
	if _, err := env.Hass.Services.Call(context.Background(), Domain, "reload_config_entry",
		pyval.DictOf("entity_id", "sensor.missing"),
		core.CallOptions{Blocking: true, Context: core.NewContext("", "")}); err == nil {
		t.Fatal("expected error for missing entity target")
	}
}
