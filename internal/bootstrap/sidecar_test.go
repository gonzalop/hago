package bootstrap

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestSidecarCheckConfigBootstrapAndRestartPersistence(t *testing.T) {
	fs := client.NewFakeServer("yaml-secret-token")
	t.Cleanup(fs.Close)

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"area_id": "sc_dining", "name": "Dining"},
		}, nil
	})
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{
				"id": "sc_dev_1", "name": "Hue Dining Bulb", "manufacturer": "Signify",
				"model": "LCA001", "area_id": "sc_dining",
			},
		}, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{
				"entity_id": "light.sidecar_lamp", "unique_id": "hue-dining-1", "platform": "hue",
				"device_id": "sc_dev_1", "original_name": "Sidecar Lamp",
			},
			{
				"entity_id": "weather.local", "unique_id": "met-home", "platform": "met",
				"original_name": "Local Weather",
			},
		}, nil
	})
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return nil, nil
	})
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"light.sidecar_lamp": map[string]any{
					"s": "on",
					"a": map[string]any{"friendly_name": "Sidecar Lamp", "brightness": 180},
				},
				"weather.local": map[string]any{
					"s": "cloudy",
					"a": map[string]any{"friendly_name": "Local Weather", "temperature": 19},
				},
			},
		}}, nil
	})
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) {
		return map[string]any{
			"weather": map[string]any{
				"get_forecasts": map[string]any{
					"name":        "Get forecasts",
					"description": "Get forecast data.",
					"fields":      map[string]any{"type": map[string]any{}},
					"target":      map[string]any{"entity": []any{map[string]any{"domain": []string{"weather"}}}},
					"response":    map[string]any{"optional": false},
				},
			},
		}, nil
	})
	fs.OnWS("call_service", func(args map[string]any) (any, *client.FakeWSError) {
		if args["domain"] == "weather" && args["service"] == "get_forecasts" {
			return map[string]any{
				"context":  map[string]any{"id": "ctx-sc"},
				"response": map[string]any{"weather.local": map[string]any{"forecast": []any{map[string]any{"condition": "rainy"}}}},
			}, nil
		}
		return map[string]any{"context": map[string]any{"id": "ctx-sc"}}, nil
	})

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	dir := t.TempDir()
	yamlText := fmt.Sprintf("http:\n  server_host: 127.0.0.1\n  server_port: %d\nsidecar:\n  url: %q\n  token: yaml-secret-token\n  verify_ssl: false\n  exclude_domains:\n    - media_player\n", port, fs.URL())
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Validate sidecar: section with checkconfig.
	ccRes := checkconfig.Check(dir, slog.New(slog.DiscardHandler))
	if len(ccRes.Errors) > 0 || len(ccRes.Warnings) > 0 {
		t.Fatalf("checkconfig errors=%+v warnings=%+v, want none", ccRes.Errors, ccRes.Warnings)
	}
	if _, ok := ccRes.Components.GetStr(sidecar.Domain); !ok {
		t.Fatal("checkconfig did not include sidecar component")
	}

	// Invalid sidecar YAML produces a schema warning without "Integration 'sidecar' not found".
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "configuration.yaml"), []byte("sidecar:\n  url: ftp://bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	badRes := checkconfig.Check(badDir, slog.New(slog.DiscardHandler))
	if len(badRes.Warnings) == 0 {
		t.Fatal("expected checkconfig warning for invalid sidecar YAML")
	}

	// 2. Boot instance #1 from YAML, verify mirroring, rename entity & assign custom area.
	opts := Options{
		ConfigDir:                   dir,
		Log:                         slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTP:                        true,
		DisableBackupScheduleJitter: true,
	}
	in1, err := Start(opts)
	if err != nil {
		t.Fatalf("Start #1: %v", err)
	}
	if in1.Sidecar == nil {
		t.Fatal("in1.Sidecar is nil")
	}
	if st := in1.Hass.States.Get("light.sidecar_lamp"); st == nil || st.State != "on" {
		t.Fatalf("light.sidecar_lamp = %+v, want on", st)
	}
	if st := in1.Hass.States.Get("weather.local"); st == nil || st.State != "cloudy" {
		t.Fatalf("weather.local = %+v, want cloudy", st)
	}
	if !in1.Config.Components().Has(sidecar.Domain) {
		t.Fatal("sidecar not in Config.Components")
	}
	if !in1.Config.Components().Has("weather") || !in1.Config.Components().Has("light") {
		t.Fatalf("expected active proxied domains in Config.Components, got %v", in1.Config.Components().List())
	}
	if !in1.Hass.Services.Has("weather", "get_forecasts") {
		t.Fatal("missing mirrored weather.get_forecasts service")
	}
	if ds := wsapi.ServiceDescriptions(in1.Hass); ds == nil {
		t.Fatal("ServiceDescriptions returned nil")
	} else if wDesc, ok := ds.GetStr("weather"); !ok || wDesc == nil {
		t.Fatalf("ServiceDescriptions missing weather: %v", ds)
	}
	if resp, err := in1.Hass.Services.Call(
		context.Background(),
		"weather",
		"get_forecasts",
		pyval.DictOf("entity_id", "weather.local", "type", "hourly"),
		core.CallOptions{Blocking: true, ReturnResponse: true},
	); err != nil {
		t.Fatalf("weather.get_forecasts failed: %v", err)
	} else if _, ok := resp.GetStr("weather.local"); !ok {
		t.Fatalf("weather.get_forecasts response = %v, want weather.local key", resp)
	}

	customArea, err := in1.Registries.Areas.Create("Custom Dining", registry.AreaCreate{})
	if err != nil {
		t.Fatalf("Areas.Create: %v", err)
	}
	entries := in1.ConfigEntries.Entries(sidecar.Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("sidecar config entries = %d, want 1", len(entries))
	}
	dev := in1.Registries.Devices.GetDeviceByIdentifier([2]string{sidecar.Domain, "sc_dev_1"}, entries[0].EntryID)
	if dev == nil {
		t.Fatal("mirrored device sc_dev_1 missing")
	}
	if _, err := in1.Registries.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Str(customArea.ID)}); err != nil {
		t.Fatalf("UpdateDevice: %v", err)
	}
	if _, err := in1.Registries.Entities.UpdateEntity("light.sidecar_lamp", registry.EntityUpdate{
		NewEntityID: registry.Set("light.dining_lamp"),
	}); err != nil {
		t.Fatalf("UpdateEntity rename: %v", err)
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	in1.Stop(stopCtx)
	cancel()

	// 3. Restart on same dir: renamed entity_id and custom area persist.
	in2, err := Start(opts)
	if err != nil {
		t.Fatalf("Start #2: %v", err)
	}
	if st := in2.Hass.States.Get("light.dining_lamp"); st == nil || st.State != "on" {
		t.Fatalf("after restart light.dining_lamp = %+v, want on", st)
	}
	if st := in2.Hass.States.Get("light.sidecar_lamp"); st != nil {
		t.Fatalf("old light.sidecar_lamp should not be created after restart rename: %+v", st)
	}
	dev2 := in2.Registries.Devices.GetDeviceByIdentifier([2]string{sidecar.Domain, "sc_dev_1"}, entries[0].EntryID)
	if dev2 == nil || dev2.AreaID == nil || *dev2.AreaID != customArea.ID {
		t.Fatalf("device AreaID after restart = %v, want %q", dev2, customArea.ID)
	}
	stopCtx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	in2.Stop(stopCtx2)
	cancel2()

	// 4. Restart while sidecar is down: hago boots cleanly and restored entities are unavailable.
	fs.SetRejectWS(true)
	in3, err := Start(opts)
	if err != nil {
		t.Fatalf("Start #3 with sidecar down: %v", err)
	}
	defer func() {
		ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		in3.Stop(ctx)
	}()
	if st := in3.Hass.States.Get("light.dining_lamp"); st == nil || st.State != "unavailable" {
		t.Fatalf("light.dining_lamp while sidecar down = %+v, want unavailable", st)
	}
}
