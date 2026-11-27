package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestSidecarCheckConfigBootstrapAndRestartPersistence(t *testing.T) {
	t.Parallel()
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
					"a": map[string]any{"friendly_name": "Local Weather", "temperature": 19, "supported_features": 2},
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

func TestSidecarFlowsEntriesAndMetadataE2E(t *testing.T) {
	t.Parallel()
	fs := client.NewFakeServer("secret-token")
	t.Cleanup(fs.Close)
	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{"a": map[string]any{}}}, nil
	})
	fs.OnSubscribe("config_entries/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("config_entries/flow/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })

	var mu sync.Mutex
	var manifestHits, transHits, iconHits int
	fs.OnWS("manifest/get", func(args map[string]any) (any, *client.FakeWSError) {
		integ, _ := args["integration"].(string)
		mu.Lock()
		manifestHits++
		mu.Unlock()
		if integ == "custom_hub" {
			return map[string]any{
				"domain":           "custom_hub",
				"name":             "Custom Hub",
				"integration_type": "hub",
				"config_flow":      true,
				"is_built_in":      false,
			}, nil
		}
		return nil, &client.FakeWSError{Code: "not_found", Message: "Integration not found"}
	})
	fs.OnWS("frontend/get_translations", func(args map[string]any) (any, *client.FakeWSError) {
		cat, _ := args["category"].(string)
		integs, _ := args["integration"].([]any)
		mu.Lock()
		transHits++
		mu.Unlock()
		res := map[string]any{}
		for _, v := range integs {
			d, _ := v.(string)
			if d == "custom_hub" && cat == "title" {
				res["component.custom_hub.title"] = "Custom Hub"
			}
			if d == "custom_hub" && cat == "config" {
				res["component.custom_hub.config.step.user.title"] = "Configure Custom Hub"
			}
		}
		return map[string]any{"resources": res}, nil
	})
	fs.OnWS("frontend/get_icons", func(args map[string]any) (any, *client.FakeWSError) {
		cat, _ := args["category"].(string)
		integs, _ := args["integration"].([]any)
		mu.Lock()
		iconHits++
		mu.Unlock()
		res := map[string]any{}
		for _, v := range integs {
			d, _ := v.(string)
			if d == "custom_hub" && cat == "services" {
				res["custom_hub"] = map[string]any{"sync": map[string]any{"service": "mdi:sync"}}
			}
		}
		return map[string]any{"resources": res}, nil
	})

	scEntry := map[string]any{
		"entry_id":             "sc_hub_1",
		"domain":               "custom_hub",
		"title":                "Main Hub",
		"source":               "user",
		"state":                "loaded",
		"supports_options":     true,
		"supports_unload":      true,
		"supports_reconfigure": true,
		"disabled_by":          nil,
		"num_subentries":       float64(1),
	}
	discFlow := map[string]any{
		"flow_id":     "sc_disc_1",
		"handler":     "custom_hub",
		"type":        "form",
		"step_id":     "confirm",
		"data_schema": []any{},
		"context":     map[string]any{"source": "zeroconf", "unique_id": "hub_uid_1"},
	}

	fs.OnWS("config_entries/get", func(_ map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		return []any{scEntry}, nil
	})
	fs.OnWS("config_entries/get_single", func(args map[string]any) (any, *client.FakeWSError) {
		if args["entry_id"] == "sc_hub_1" {
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"config_entry": scEntry}, nil
		}
		return nil, &client.FakeWSError{Code: "not_found", Message: "Config entry not found"}
	})
	fs.OnWS("config_entries/update", func(args map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		if t, ok := args["title"].(string); ok {
			scEntry["title"] = t
		}
		cp := make(map[string]any, len(scEntry))
		maps.Copy(cp, scEntry)
		mu.Unlock()
		return map[string]any{"config_entry": cp, "require_restart": false}, nil
	})
	fs.OnWS("config_entries/disable", func(args map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		scEntry["disabled_by"] = args["disabled_by"]
		mu.Unlock()
		return map[string]any{"require_restart": false}, nil
	})
	fs.OnWS("config_entries/subentries/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []any{map[string]any{
			"subentry_id":   "sub_1",
			"subentry_type": "device",
			"title":         "Sub A",
			"unique_id":     "sub_uid_1",
		}}, nil
	})
	var subUpdated string
	var subDeleted string
	fs.OnWS("config_entries/subentries/update", func(args map[string]any) (any, *client.FakeWSError) {
		subID, _ := args["subentry_id"].(string)
		title, _ := args["title"].(string)
		mu.Lock()
		subUpdated = subID + ":" + title
		mu.Unlock()
		return nil, nil
	})
	fs.OnWS("config_entries/subentries/delete", func(args map[string]any) (any, *client.FakeWSError) {
		subID, _ := args["subentry_id"].(string)
		mu.Lock()
		subDeleted = subID
		mu.Unlock()
		return nil, nil
	})
	fs.OnWS("config_entries/flow/progress", func(_ map[string]any) (any, *client.FakeWSError) {
		return []any{discFlow}, nil
	})
	var ignoredFlow string
	fs.OnWS("config_entries/ignore_flow", func(args map[string]any) (any, *client.FakeWSError) {
		fid, _ := args["flow_id"].(string)
		mu.Lock()
		ignoredFlow = fid
		mu.Unlock()
		return nil, nil
	})

	fs.OnHTTP("GET", "/api/config/config_entries/flow_handlers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") == "helper" {
			_ = json.NewEncoder(w).Encode([]string{})
			return
		}
		_ = json.NewEncoder(w).Encode([]string{"custom_hub", "cloud"})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/flow", func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		if p["entry_id"] == "sc_hub_1" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"flow_id": "sc_reconf_1",
				"handler": "custom_hub",
				"type":    "form",
				"step_id": "reconfigure",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"flow_id": "sc_cfg_1",
			"handler": p["handler"],
			"type":    "form",
			"step_id": "user",
		})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/flow/sc_cfg_1", func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		if p["host"] == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": map[string]any{"host": "cannot_connect"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"flow_id": "sc_cfg_1",
			"handler": "custom_hub",
			"type":    "create_entry",
			"title":   "Hub Two",
			"result": map[string]any{
				"entry_id": "sc_hub_2",
				"domain":   "custom_hub",
				"title":    "Hub Two",
				"source":   "user",
				"state":    "loaded",
			},
		})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/options/flow", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"flow_id": "sc_opt_1", "handler": "sc_hub_1", "type": "form", "step_id": "init"})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/options/flow/sc_opt_1", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"flow_id": "sc_opt_1", "handler": "sc_hub_1", "type": "create_entry"})
	})
	var subHandlerSeen []any
	fs.OnHTTP("POST", "/api/config/config_entries/subentries/flow", func(w http.ResponseWriter, r *http.Request) {
		var p map[string]any
		_ = json.NewDecoder(r.Body).Decode(&p)
		mu.Lock()
		subHandlerSeen, _ = p["handler"].([]any)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"flow_id": "sc_subflow_1", "type": "form", "step_id": "user"})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/entry/sc_hub_1/reload", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"require_restart": false})
	})
	fs.OnHTTP("DELETE", "/api/config/config_entries/entry/sc_hub_2", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"require_restart": false})
	})

	yaml := fmt.Sprintf("sidecar:\n  url: %s\n  token: secret-token\n", fs.URL())
	_, base := httpInstance(t, wsStorageKeys, yaml)
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	httpJSON := func(method, path string, body any) (int, map[string]any, []any) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, base+path, rd)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var m map[string]any
		var l []any
		_ = json.Unmarshal(raw, &m)
		_ = json.Unmarshal(raw, &l)
		return resp.StatusCode, m, l
	}

	// 1. flow_handlers union includes custom_hub (and keeps excluded cloud out).
	st, _, handlers := httpJSON(http.MethodGet, "/api/config/config_entries/flow_handlers", nil)
	if st != http.StatusOK {
		t.Fatalf("flow_handlers status = %d", st)
	}
	var handlerStrs []string
	for _, h := range handlers {
		handlerStrs = append(handlerStrs, h.(string))
	}
	if !slices.Contains(handlerStrs, "custom_hub") || slices.Contains(handlerStrs, "cloud") {
		t.Fatalf("flow_handlers = %v", handlerStrs)
	}

	// 2. Proxied config flow (400 validation error + create_entry), reconfigure, options, subentries.
	st, body, _ := httpJSON(http.MethodPost, "/api/config/config_entries/flow", map[string]any{"handler": "custom_hub"})
	if st != http.StatusOK || body["flow_id"] != "sc_cfg_1" {
		t.Fatalf("init config flow = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/flow/sc_cfg_1", map[string]any{"host": "bad"})
	if st != http.StatusBadRequest {
		t.Fatalf("bad step status = %d, want 400 (%v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/flow/sc_cfg_1", map[string]any{"host": "good"})
	if st != http.StatusOK || body["type"] != "create_entry" {
		t.Fatalf("finish config flow = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/flow", map[string]any{"handler": "custom_hub", "entry_id": "sc_hub_1"})
	if st != http.StatusOK || body["flow_id"] != "sc_reconf_1" {
		t.Fatalf("reconfigure flow = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/options/flow", map[string]any{"handler": "sc_hub_1"})
	if st != http.StatusOK || body["flow_id"] != "sc_opt_1" {
		t.Fatalf("options flow init = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/options/flow/sc_opt_1", map[string]any{})
	if st != http.StatusOK || body["type"] != "create_entry" {
		t.Fatalf("options flow step = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/subentries/flow", map[string]any{"handler": []string{"sc_hub_1", "device"}})
	if st != http.StatusOK || body["flow_id"] != "sc_subflow_1" {
		t.Fatalf("subentry flow init = (%d, %v)", st, body)
	}
	mu.Lock()
	if len(subHandlerSeen) != 2 || subHandlerSeen[0] != "sc_hub_1" || subHandlerSeen[1] != "device" {
		mu.Unlock()
		t.Fatalf("subentry handler forwarded as %#v", subHandlerSeen)
	}
	mu.Unlock()

	// 3. REST entry list + reload + delete.
	st, _, listEntries := httpJSON(http.MethodGet, "/api/config/config_entries/entry?domain=custom_hub", nil)
	if st != http.StatusOK || len(listEntries) != 2 {
		t.Fatalf("GET entries?domain=custom_hub = (%d, %v)", st, listEntries)
	}
	st, body, _ = httpJSON(http.MethodPost, "/api/config/config_entries/entry/sc_hub_1/reload", nil)
	if st != http.StatusOK || body["require_restart"] != false {
		t.Fatalf("reload sidecar entry = (%d, %v)", st, body)
	}
	st, body, _ = httpJSON(http.MethodDelete, "/api/config/config_entries/entry/sc_hub_2", nil)
	if st != http.StatusOK || body["require_restart"] != false {
		t.Fatalf("delete sidecar entry = (%d, %v)", st, body)
	}

	// 4. WebSocket commands: entries, subentries, discovery flows, manifest & frontend fallback + caching.
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	readFrame := func() map[string]any {
		t.Helper()
		frame, _, ok := recvFrame(ws, 5*time.Second)
		if !ok {
			t.Fatal("no frame")
		}
		var m map[string]any
		_ = json.Unmarshal([]byte(frame), &m)
		return m
	}
	sendMsg := func(m map[string]any) {
		b, _ := json.Marshal(m)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	readFrame() // auth_required
	sendMsg(map[string]any{"type": "auth", "access_token": token})
	if m := readFrame(); m["type"] != "auth_ok" {
		t.Fatalf("ws auth: %v", m)
	}
	id := 0
	callWS := func(typ string, kv ...any) map[string]any {
		t.Helper()
		id++
		msg := map[string]any{"id": id, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			msg[kv[i].(string)] = kv[i+1]
		}
		sendMsg(msg)
		for {
			resp := readFrame()
			if resp["type"] == "result" && int(resp["id"].(float64)) == id {
				return resp
			}
		}
	}

	r := callWS("config_entries/get", "domain", "custom_hub")
	if res, _ := r["result"].([]any); len(res) != 1 {
		t.Fatalf("ws config_entries/get = %v", r)
	}
	r = callWS("config_entries/get_single", "entry_id", "sc_hub_1")
	if ce, _ := r["result"].(map[string]any)["config_entry"].(map[string]any); ce["title"] != "Main Hub" {
		t.Fatalf("ws get_single = %v", r)
	}
	r = callWS("config_entries/update", "entry_id", "sc_hub_1", "title", "Renamed Hub")
	if ce, _ := r["result"].(map[string]any)["config_entry"].(map[string]any); ce["title"] != "Renamed Hub" {
		t.Fatalf("ws update = %v", r)
	}
	r = callWS("config_entries/disable", "entry_id", "sc_hub_1", "disabled_by", "user")
	if rr := r["result"].(map[string]any); rr["require_restart"] != false {
		t.Fatalf("ws disable = %v", r)
	}
	r = callWS("config_entries/subentries/list", "entry_id", "sc_hub_1")
	if subs, _ := r["result"].([]any); len(subs) != 1 {
		t.Fatalf("ws subentries/list = %v", r)
	}
	callWS("config_entries/subentries/update", "entry_id", "sc_hub_1", "subentry_id", "sub_1", "title", "New Sub")
	callWS("config_entries/subentries/delete", "entry_id", "sc_hub_1", "subentry_id", "sub_1")
	mu.Lock()
	if subUpdated != "sub_1:New Sub" || subDeleted != "sub_1" {
		mu.Unlock()
		t.Fatalf("subentry updates got (%q, %q)", subUpdated, subDeleted)
	}
	mu.Unlock()

	r = callWS("config_entries/flow/progress")
	if pf, _ := r["result"].([]any); len(pf) != 1 || pf[0].(map[string]any)["flow_id"] != "sc_disc_1" {
		t.Fatalf("ws flow/progress = %v", r)
	}
	callWS("config_entries/ignore_flow", "flow_id", "sc_disc_1", "title", "Ignored Hub")
	mu.Lock()
	if ignoredFlow != "sc_disc_1" {
		mu.Unlock()
		t.Fatalf("ignoredFlow = %q", ignoredFlow)
	}
	mu.Unlock()

	// Metadata fallback + caching through wsapi and frontend commands.
	r1 := callWS("manifest/get", "integration", "custom_hub")
	r2 := callWS("manifest/get", "integration", "custom_hub")
	if r1["success"] != true || r2["success"] != true {
		t.Fatalf("manifest/get failed: %v / %v", r1, r2)
	}
	callWS("manifest/list", "integrations", []string{"custom_hub", "light"})
	tr := callWS("frontend/get_translations", "language", "en", "category", "title", "config_flow", true)
	resMap, _ := tr["result"].(map[string]any)["resources"].(map[string]any)
	if resMap["component.custom_hub.title"] != "Custom Hub" {
		t.Fatalf("config_flow translations missing custom_hub: %v", resMap["component.custom_hub.title"])
	}
	callWS("frontend/get_translations", "language", "en", "category", "title", "integration", []string{"custom_hub"})
	ic := callWS("frontend/get_icons", "category", "services", "integration", []string{"custom_hub"})
	if icMap, _ := ic["result"].(map[string]any)["resources"].(map[string]any); icMap["custom_hub"] == nil {
		t.Fatalf("get_icons missing custom_hub: %v", ic)
	}
	callWS("frontend/get_icons", "category", "services", "integration", []string{"custom_hub"})
	mu.Lock()
	if manifestHits != 1 || transHits != 1 || iconHits != 1 {
		mu.Unlock()
		t.Fatalf("cache hits expected 1/1/1, got manifest=%d trans=%d icon=%d", manifestHits, transHits, iconHits)
	}
	mu.Unlock()

	// Live config_entries/subscribe + config_entries/flow/subscribe pushes from sidecar.
	// Wait for each subscription's result ack before emitting live events so the
	// server has registered both listeners before EmitEvent runs.
	callWS("config_entries/subscribe", "type_filter", []string{"hub"})
	entrySubID := id
	callWS("config_entries/flow/subscribe")
	flowSubID := id

	waitSubEvent := func(subID int, wantType string) map[string]any {
		t.Helper()
		for {
			f := readFrame()
			if f["type"] != "event" || int(f["id"].(float64)) != subID {
				continue
			}
			evs, _ := f["event"].([]any)
			for _, item := range evs {
				m, _ := item.(map[string]any)
				if m != nil && m["type"] == wantType {
					return m
				}
			}
		}
	}

	fs.EmitEvent("config_entries/subscribe", []any{map[string]any{
		"type": "added",
		"entry": map[string]any{
			"entry_id": "sc_hub_live",
			"domain":   "custom_hub",
			"title":    "Live Hub",
			"source":   "user",
			"state":    "loaded",
		},
	}})
	evEntry := waitSubEvent(entrySubID, "added")
	if evEntry["entry"].(map[string]any)["entry_id"] != "sc_hub_live" {
		t.Fatalf("unexpected live entry event: %v", evEntry)
	}

	fs.EmitEvent("config_entries/flow/subscribe", []any{map[string]any{
		"type":    "added",
		"flow_id": "sc_disc_live",
		"flow": map[string]any{
			"flow_id": "sc_disc_live",
			"handler": "custom_hub",
			"type":    "form",
			"step_id": "confirm",
			"context": map[string]any{"source": "zeroconf", "unique_id": "live_uid"},
		},
	}})
	evFlow := waitSubEvent(flowSubID, "added")
	if evFlow["flow_id"] != "sc_disc_live" {
		t.Fatalf("unexpected live flow event: %v", evFlow)
	}
}

func TestSidecarEventsDeviceAutomationAndMediaHTTPProxyE2E(t *testing.T) {
	t.Parallel()
	fs := client.NewFakeServer("secret-token")
	t.Cleanup(fs.Close)

	var (
		mu              sync.Mutex
		subbedEvents    = map[string]bool{}
		capReqs         = map[string]map[string]any{}
		execScriptCalls []map[string]any
		camReqQuery     string
		camReqPath      string
	)

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"id": "sc_dev_hue", "name": "Hue Dimmer", "identifiers": [][]string{{"hue", "bridge-1"}}},
		}, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"entity_id": "sensor.dimmer_battery", "unique_id": "dim-bat", "platform": "hue", "device_id": "sc_dev_hue", "entity_category": "diagnostic"},
			{"entity_id": "camera.front_door", "unique_id": "cam-front", "platform": "generic", "device_id": "sc_dev_hue"},
			{"entity_id": "image.snapshot", "unique_id": "img-snap", "platform": "mqtt", "device_id": "sc_dev_hue"},
			{"entity_id": "media_player.living_room", "unique_id": "mp-lr", "platform": "sonos", "device_id": "sc_dev_hue"},
		}, nil
	})
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnWS("config_entries/get", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{{"entry_id": "sc_hue_entry", "domain": "hue", "title": "Hue", "source": "user", "state": "loaded"}}, nil
	})
	fs.OnWS("config_entries/flow/progress", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnSubscribe("config_entries/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("config_entries/flow/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return []any{}, nil })

	const customEvent = "custom_remote.button_press"
	customSubReady := make(chan struct{})
	var customReadyOnce sync.Once
	fs.OnSubscribe("subscribe_events", func(_ int64, args map[string]any) ([]any, *client.FakeWSError) {
		if et, _ := args["event_type"].(string); et != "" {
			mu.Lock()
			subbedEvents[et] = true
			mu.Unlock()
			if et == customEvent {
				customReadyOnce.Do(func() { close(customSubReady) })
			}
		}
		return nil, nil
	})
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"sensor.dimmer_battery":    map[string]any{"s": "88", "a": map[string]any{"unit_of_measurement": "%"}},
				"camera.front_door":        map[string]any{"s": "idle", "a": map[string]any{"access_token": "cam-tok", "entity_picture": "/api/camera_proxy/camera.front_door?token=cam-tok"}},
				"image.snapshot":           map[string]any{"s": "2026-11-24T00:00:00Z", "a": map[string]any{"access_token": "img-tok"}},
				"media_player.living_room": map[string]any{"s": "playing", "a": map[string]any{"access_token": "mp-tok"}},
			},
		}}, nil
	})

	for _, kind := range []string{"trigger", "condition", "action"} {
		k := kind
		fs.OnWS("device_automation/"+k+"/list", func(args map[string]any) (any, *client.FakeWSError) {
			return []map[string]any{
				{"device_id": args["device_id"], "domain": "hue", "entity_id": "sensor.dimmer_battery", "type": "hue_" + k},
			}, nil
		})
		fs.OnWS("device_automation/"+k+"/capabilities", func(args map[string]any) (any, *client.FakeWSError) {
			reqMap, _ := args[k].(map[string]any)
			mu.Lock()
			capReqs[k] = reqMap
			mu.Unlock()
			return map[string]any{"extra_fields": []any{map[string]any{"name": "subtype", "type": "string"}}}, nil
		})
	}
	fs.OnWS("validate_config", func(_ map[string]any) (any, *client.FakeWSError) {
		return map[string]any{"actions": map[string]any{"valid": true}}, nil
	})
	fs.OnWS("execute_script", func(args map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		execScriptCalls = append(execScriptCalls, args)
		mu.Unlock()
		return map[string]any{"context": map[string]any{"id": "sc-exec-1"}}, nil
	})

	fs.OnHTTP(http.MethodGet, "/api/camera_proxy/camera.front_door", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		camReqPath = r.URL.Path
		camReqQuery = r.URL.RawQuery
		mu.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("JPEG-BYTES"))
	})
	fs.OnHTTP(http.MethodGet, "/api/image_proxy/image.snapshot", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNG-BYTES"))
	})
	fs.OnHTTP(http.MethodHead, "/api/image_proxy/image.snapshot", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", "9")
		w.WriteHeader(http.StatusOK)
	})
	fs.OnHTTP(http.MethodGet, "/api/media_player_proxy/media_player.living_room", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write([]byte("WEBP-ART"))
	})

	// Boot instance with sidecar, automation, and input_boolean; then create the automation
	// live via /api/config/automation/config/{id} referencing the mirrored sidecar device ID.
	yaml := fmt.Sprintf(`
sidecar:
  url: %s
  token: secret-token
  include_domains: [mqtt]
input_boolean:
  event_ran:
    name: Event Ran
automation: !include automations.yaml
`, fs.URL())

	d, base := httpInstance(t, wsStorageKeys, yaml, func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "automations.yaml"), []byte("[]\n"), 0o600)
	})
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	rt := in.Sidecar.ActiveRuntime()
	if rt == nil {
		t.Fatal("expected active sidecar runtime")
	}
	hagoDevID, ok := rt.HagoDeviceID("sc_dev_hue")
	if !ok {
		t.Fatal("expected mapped hago device id for sc_dev_hue")
	}

	autoBody, _ := json.Marshal(map[string]any{
		"alias": "Sidecar Event & Device Action Test",
		"triggers": []any{
			map[string]any{"trigger": "event", "event_type": customEvent},
		},
		"actions": []any{
			map[string]any{"action": "input_boolean.turn_on", "target": map[string]any{"entity_id": "input_boolean.event_ran"}},
			map[string]any{"device_id": hagoDevID, "domain": "hue", "type": "flash_scene"},
		},
	})
	autoReq, _ := http.NewRequest(http.MethodPost, base+"/api/config/automation/config/sidecar_event_test", bytes.NewReader(autoBody))
	autoReq.Header.Set("Authorization", "Bearer "+token)
	autoReq.Header.Set("Content-Type", "application/json")
	autoResp, err := http.DefaultClient.Do(autoReq)
	if err != nil {
		t.Fatal(err)
	}
	autoRespBody, _ := io.ReadAll(autoResp.Body)
	_ = autoResp.Body.Close()
	if autoResp.StatusCode != http.StatusOK {
		t.Fatalf("create automation = (%d, %s)", autoResp.StatusCode, string(autoRespBody))
	}

	select {
	case <-customSubReady:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for dynamic subscription to %s", customEvent)
	}

	// Verify automation triggers when sidecar fires dynamic event, and calls hue device action.
	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": customEvent,
		"data":       map[string]any{"device_id": "sc_dev_hue", "button": 1},
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		execCount := len(execScriptCalls)
		mu.Unlock()
		st := in.Hass.States.Get("input_boolean.event_ran")
		if st != nil && st.State == "on" && execCount > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := in.Hass.States.Get("input_boolean.event_ran"); st == nil || st.State != "on" {
		t.Fatalf("automation did not turn on input_boolean.event_ran (state=%v)", st)
	}
	mu.Lock()
	if len(execScriptCalls) == 0 {
		mu.Unlock()
		t.Fatal("expected execute_script call for sidecar device action")
	}
	firstExecSeq, _ := execScriptCalls[0]["sequence"].([]any)
	firstExecAct, _ := firstExecSeq[0].(map[string]any)
	if firstExecAct["device_id"] != "sc_dev_hue" || firstExecAct["domain"] != "hue" {
		mu.Unlock()
		t.Fatalf("unexpected execute_script action: %v", firstExecAct)
	}
	mu.Unlock()

	// WebSocket checks: subscribe_events for rewritten hue_event + device_automation/{list,capabilities}.
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	readFrame := func() map[string]any {
		t.Helper()
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, b, err := ws.Read(rctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	_ = readFrame() // auth_required
	authMsg, _ := json.Marshal(map[string]any{"type": "auth", "access_token": token})
	_ = ws.Write(ctx, websocket.MessageText, authMsg)
	if f := readFrame(); f["type"] != "auth_ok" {
		t.Fatalf("auth_ok = %v", f)
	}
	msgID := 1
	callWS := func(typ string, kv ...any) any {
		t.Helper()
		id := msgID
		msgID++
		m := map[string]any{"id": id, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		b, _ := json.Marshal(m)
		_ = ws.Write(ctx, websocket.MessageText, b)
		for {
			f := readFrame()
			if fid, ok := f["id"].(float64); ok && int(fid) == id && f["type"] == "result" {
				if f["success"] != true {
					t.Fatalf("WS %s error: %v", typ, f)
				}
				return f["result"]
			}
		}
	}

	callWS("subscribe_events", "event_type", "hue_event")
	hueSubID := msgID - 1
	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": "hue_event",
		"data":       map[string]any{"device_id": "sc_dev_hue", "entity_id": "sensor.dimmer_battery", "type": "short_release"},
	})
	for {
		f := readFrame()
		if f["type"] == "event" && int(f["id"].(float64)) == hueSubID {
			ev, _ := f["event"].(map[string]any)
			data, _ := ev["data"].(map[string]any)
			if ev["origin"] != "REMOTE" || data["device_id"] != hagoDevID || data["entity_id"] != "sensor.dimmer_battery" {
				t.Fatalf("unexpected forwarded hue_event frame: %v", ev)
			}
			break
		}
	}

	for _, kind := range []string{"trigger", "condition", "action"} {
		listRes, _ := callWS("device_automation/"+kind+"/list", "device_id", hagoDevID).([]any)
		if len(listRes) != 1 {
			t.Fatalf("device_automation/%s/list = %v", kind, listRes)
		}
		item := listRes[0].(map[string]any)
		meta, _ := item["metadata"].(map[string]any)
		if item["device_id"] != hagoDevID || meta["secondary"] != true {
			t.Fatalf("device_automation/%s/list item = %v (want device_id=%s, metadata.secondary=true)", kind, item, hagoDevID)
		}
		capArg := map[string]any{"device_id": hagoDevID, "domain": "hue", "entity_id": "sensor.dimmer_battery", "type": "hue_" + kind}
		switch kind {
		case "trigger":
			capArg["platform"] = "device"
		case "condition":
			capArg["condition"] = "device"
		}
		capRes := callWS("device_automation/"+kind+"/capabilities", kind, capArg).(map[string]any)
		if len(capRes["extra_fields"].([]any)) != 1 {
			t.Fatalf("device_automation/%s/capabilities = %v", kind, capRes)
		}
		mu.Lock()
		gotReq := capReqs[kind]
		mu.Unlock()
		if gotReq["device_id"] != "sc_dev_hue" {
			t.Fatalf("capabilities[%s] sent device_id=%v, want sc_dev_hue", kind, gotReq)
		}
	}

	// HTTP proxy checks: camera_proxy (signed query token + bad token 403/401), image_proxy (GET/HEAD), media_player_proxy.
	httpGet := func(method, path string, headers map[string]string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, resp.Header, string(b)
	}

	st, hdr, b := httpGet(http.MethodGet, "/api/camera_proxy/camera.front_door?width=640&token=cam-tok", nil)
	if st != http.StatusOK || hdr.Get("Content-Type") != "image/jpeg" || b != "JPEG-BYTES" {
		t.Fatalf("camera_proxy signed token = (%d, %q, %q)", st, hdr.Get("Content-Type"), b)
	}
	mu.Lock()
	if camReqPath != "/api/camera_proxy/camera.front_door" || camReqQuery != "width=640" {
		mu.Unlock()
		t.Fatalf("camera upstream = (%q, %q)", camReqPath, camReqQuery)
	}
	mu.Unlock()

	if st, _, _ := httpGet(http.MethodGet, "/api/camera_proxy/camera.front_door?token=wrong", nil); st != http.StatusForbidden {
		t.Fatalf("camera_proxy bad token = %d, want 403", st)
	}
	if st, _, _ := httpGet(http.MethodGet, "/api/camera_proxy/camera.front_door", map[string]string{"Authorization": "Bearer nope"}); st != http.StatusUnauthorized {
		t.Fatalf("camera_proxy bad bearer = %d, want 401", st)
	}

	bearer := map[string]string{"Authorization": "Bearer " + token}
	if st, hdr, b := httpGet(http.MethodGet, "/api/image_proxy/image.snapshot", bearer); st != http.StatusOK || hdr.Get("Content-Type") != "image/png" || b != "PNG-BYTES" {
		t.Fatalf("image_proxy GET = (%d, %q, %q)", st, hdr.Get("Content-Type"), b)
	}
	if st, hdr, b := httpGet(http.MethodHead, "/api/image_proxy/image.snapshot", bearer); st != http.StatusOK || hdr.Get("Content-Type") != "image/png" || b != "" {
		t.Fatalf("image_proxy HEAD = (%d, %q, %q)", st, hdr.Get("Content-Type"), b)
	}
	if st, hdr, b := httpGet(http.MethodGet, "/api/media_player_proxy/media_player.living_room?token=mp-tok", nil); st != http.StatusOK || hdr.Get("Content-Type") != "image/webp" || b != "WEBP-ART" {
		t.Fatalf("media_player_proxy GET = (%d, %q, %q)", st, hdr.Get("Content-Type"), b)
	}
	if st, _, _ := httpGet(http.MethodGet, "/api/media_player_proxy/media_player.missing", bearer); st != http.StatusNotFound {
		t.Fatalf("media_player_proxy missing = %d, want 404", st)
	}
}
