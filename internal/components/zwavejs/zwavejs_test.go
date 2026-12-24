package zwavejs

import (
	"context"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type testEnv struct {
	t       *testing.T
	hass    *core.Hass
	reg     *registry.Registries
	entMgr  *entity.Manager
	entries *configentries.Manager
	zw      *ZWaveJS
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	t.Cleanup(func() { h.Stop(context.Background()) })

	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	entMgr := entity.NewManager(h, reg, entity.Options{})
	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   entMgr,
	})
	if err := entries.Load(); err != nil {
		t.Fatalf("entries.Load: %v", err)
	}
	zw := Register(Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
		Entities:      entMgr,
	})
	return &testEnv{
		t:       t,
		hass:    h,
		reg:     reg,
		entMgr:  entMgr,
		entries: entries,
		zw:      zw,
	}
}

func makeTestServerState(homeID uint32) client.ServerState {
	return client.ServerState{
		Driver: client.DriverData{},
		Controller: client.ControllerState{
			HomeID:    homeID,
			OwnNodeID: 1,
		},
		Nodes: []client.NodeState{
			{
				NodeID:          1,
				Ready:           true,
				Status:          client.NodeStatusAlive,
				FirmwareVersion: "7.19.3",
				ManufacturerID:  new(0x027a),
				ProductType:     new(0x0004),
				ProductID:       new(0x0001),
				DeviceConfig: &client.DeviceConfig{
					Manufacturer: "Zooz",
					Label:        "ZST39 LR",
					Description:  "800 Series Long Range Z-Wave Stick",
				},
			},
			{
				NodeID:          7,
				Ready:           true,
				Status:          client.NodeStatusAlive,
				Name:            "Living Room Dimmer",
				Location:        "Living Room",
				FirmwareVersion: "2.10",
				ManufacturerID:  new(0x027a),
				ProductType:     new(0x7000),
				ProductID:       new(0xa002),
				DeviceConfig: &client.DeviceConfig{
					Manufacturer: "Zooz",
					Label:        "ZEN72",
					Description:  "700 Series Dimmer",
				},
				Values: []client.ValueState{
					{
						Endpoint:         0,
						CommandClass:     client.CCCentralScene,
						CommandClassName: "Central Scene",
						Property:         client.ValueKey{Str: "scene", Valid: true},
						PropertyName:     "scene",
						PropertyKey:      &client.ValueKey{Str: "001", Valid: true},
						PropertyKeyName:  "001",
						Metadata: client.ValueMetadata{
							Type:  "number",
							Label: "Scene 001",
							States: map[string]string{
								"0": "KeyPressed",
								"3": "KeyPressed2x",
							},
						},
					},
					{
						Endpoint:         0,
						CommandClass:     client.CCSwitchMultilevel,
						CommandClassName: "Multilevel Switch",
						Property:         client.ValueKey{Str: "currentValue", Valid: true},
						PropertyName:     "currentValue",
						Metadata: client.ValueMetadata{
							Type: "number",
							States: map[string]string{
								"0":  "Off",
								"99": "On",
							},
						},
						Value: float64(0),
					},
				},
			},
		},
	}
}

func TestHelpersParity(t *testing.T) {
	const homeID uint32 = 0xd2c4a123 // 3536101667
	if got := FormatHomeID(homeID); got != "0xd2c4a123" {
		t.Fatalf("FormatHomeID = %q, want 0xd2c4a123", got)
	}
	if got := FormatHomeID(0x000000ff); got != "0x000000ff" {
		t.Fatalf("FormatHomeID zero-pad = %q, want 0x000000ff", got)
	}
	if got := GetUniqueID(homeID, "7-38-0-currentValue"); got != "3536101667.7-38-0-currentValue" {
		t.Fatalf("GetUniqueID = %q", got)
	}
	if got := GetValuelessBaseUniqueID(homeID, 7); got != "3536101667.7" {
		t.Fatalf("GetValuelessBaseUniqueID = %q", got)
	}
	if got := GetValueIDFromUniqueID("3536101667.7-38-0-currentValue"); got != "7-38-0-currentValue" {
		t.Fatalf("GetValueIDFromUniqueID = %q", got)
	}
	if got := GetValueIDFromUniqueID("3536101667.7.node_status"); got != "" {
		t.Fatalf("GetValueIDFromUniqueID valueless = %q, want empty", got)
	}
	if sk, ok := GetStateKeyFromUniqueID("3536101667.4-113-0-Access Control-Door state.22"); !ok || sk != 22 {
		t.Fatalf("GetStateKeyFromUniqueID = (%d, %v), want (22, true)", sk, ok)
	}
	if _, ok := GetStateKeyFromUniqueID("3536101667.7-38-0-currentValue"); ok {
		t.Fatalf("GetStateKeyFromUniqueID unexpectedly returned ok=true")
	}

	devID := GetDeviceIdentifier(homeID, 7)
	if devID != [2]string{Domain, "3536101667-7"} {
		t.Fatalf("GetDeviceIdentifier = %v", devID)
	}
	node := &client.Node{
		NodeID:         7,
		ManufacturerID: new(634),
		ProductType:    new(28672),
		ProductID:      new(40962),
	}
	extID, ok := GetDeviceIdentifierExt(homeID, node)
	if !ok || extID != [2]string{Domain, "3536101667-7-634:28672:40962"} {
		t.Fatalf("GetDeviceIdentifierExt = (%v, %v)", extID, ok)
	}
	h, n, ok := GetHomeAndNodeIDFromDevice(&registry.DeviceEntry{
		Identifiers: [][2]string{devID, extID},
	})
	if !ok || h != "3536101667" || n != 7 {
		t.Fatalf("GetHomeAndNodeIDFromDevice = (%q, %d, %v)", h, n, ok)
	}
	// A device kept after a node replace only retains its hardware identifier
	// and must not resolve to the replacement node.
	if h, n, ok := GetHomeAndNodeIDFromDevice(&registry.DeviceEntry{
		Identifiers: [][2]string{extID},
	}); ok {
		t.Fatalf("expected hardware-only identifier not to resolve, got (%q, %d)", h, n)
	}
}

func TestConfigFlowManualAndReconfigure(t *testing.T) {
	env := newTestEnv(t)
	const homeID uint32 = 3536101667
	srv := client.NewFakeServer(client.VersionInfo{
		DriverVersion:    "15.0.0",
		ServerVersion:    "3.0.0",
		HomeID:           homeID,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 45,
	}, makeTestServerState(homeID))
	t.Cleanup(srv.Close)

	// Start user flow -> shows manual form.
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init user flow: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "manual" {
		t.Fatalf("got %s/%s, want form/manual", res.Type, res.StepID)
	}

	// Invalid WS URL rejected.
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, "http://localhost:3000"))
	if err != nil {
		t.Fatalf("Configure invalid url: %v", err)
	}
	if res.Type != flow.Form || strFromDict(res.Errors, "base") != "invalid_ws_url" {
		t.Fatalf("expected invalid_ws_url, got %s errors=%v", res.Type, res.Errors)
	}

	// Server with incompatible schema version rejected.
	oldSrv := client.NewFakeServer(client.VersionInfo{
		HomeID:           homeID,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 20,
	}, makeTestServerState(homeID))
	t.Cleanup(oldSrv.Close)

	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, oldSrv.URL()))
	if err != nil {
		t.Fatalf("Configure old schema: %v", err)
	}
	if res.Type != flow.Form || strFromDict(res.Errors, "base") != "invalid_server_version" {
		t.Fatalf("expected invalid_server_version, got %s errors=%v", res.Type, res.Errors)
	}

	// Valid URL creates entry and sets it up.
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, srv.URL()))
	if err != nil {
		t.Fatalf("Configure valid url: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("got %s, want create_entry (errors=%v)", res.Type, res.Errors)
	}
	if res.Title == nil || *res.Title != Title {
		t.Fatalf("title = %v, want %q", res.Title, Title)
	}
	entries := env.entries.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("entries len = %d, want 1", len(entries))
	}
	entry := entries[0]
	if uid, _ := entry.UniqueID().(string); uid != strconv.FormatUint(uint64(homeID), 10) {
		t.Fatalf("unique_id = %q, want %d", uid, homeID)
	}

	// Duplicate home_id aborts with already_configured.
	res2, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init duplicate flow: %v", err)
	}
	res2, err = env.entries.Flows().Configure(res2.FlowID, pyval.DictOf(ConfURL, srv.URL()))
	if err != nil {
		t.Fatalf("Configure duplicate: %v", err)
	}
	if res2.Type != flow.Abort || res2.Reason != "already_configured" {
		t.Fatalf("got %s/%s, want abort/already_configured", res2.Type, res2.Reason)
	}

	// Reconfigure rejects different home_id.
	otherSrv := client.NewFakeServer(client.VersionInfo{
		HomeID:           999999,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 45,
	}, makeTestServerState(999999))
	t.Cleanup(otherSrv.Close)

	recRes, err := env.entries.Flows().Init(Domain, pyval.DictOf(
		"source", configentries.SourceReconfigure,
		"entry_id", entry.EntryID,
	), nil)
	if err != nil {
		t.Fatalf("Init reconfigure: %v", err)
	}
	if recRes.Type != flow.Form || recRes.StepID != "manual_reconfigure" {
		t.Fatalf("got %s/%s, want form/manual_reconfigure", recRes.Type, recRes.StepID)
	}
	recRes, err = env.entries.Flows().Configure(recRes.FlowID, pyval.DictOf(ConfURL, otherSrv.URL()))
	if err != nil {
		t.Fatalf("Configure reconfigure wrong home: %v", err)
	}
	if recRes.Type != flow.Abort || recRes.Reason != "different_device" {
		t.Fatalf("got %s/%s, want abort/different_device", recRes.Type, recRes.Reason)
	}

	// Reconfigure accepts new URL with same home_id.
	srv2 := client.NewFakeServer(client.VersionInfo{
		HomeID:           homeID,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 45,
	}, makeTestServerState(homeID))
	t.Cleanup(srv2.Close)

	recRes, err = env.entries.Flows().Init(Domain, pyval.DictOf(
		"source", configentries.SourceReconfigure,
		"entry_id", entry.EntryID,
	), nil)
	if err != nil {
		t.Fatalf("Init reconfigure 2: %v", err)
	}
	recRes, err = env.entries.Flows().Configure(recRes.FlowID, pyval.DictOf(ConfURL, srv2.URL()))
	if err != nil {
		t.Fatalf("Configure reconfigure valid: %v", err)
	}
	if recRes.Type != flow.Abort || recRes.Reason != "reconfigure_successful" {
		t.Fatalf("got %s/%s, want abort/reconfigure_successful", recRes.Type, recRes.Reason)
	}
	if got := strFromDict(entry.Data(), ConfURL); got != srv2.URL() {
		t.Fatalf("updated URL = %q, want %q", got, srv2.URL())
	}
}

func TestConfigFlowZeroconf(t *testing.T) {
	env := newTestEnv(t)
	const homeID uint32 = 3536101667
	srv := client.NewFakeServer(client.VersionInfo{
		HomeID:           homeID,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 45,
	}, makeTestServerState(homeID))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL())
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	port, _ := strconv.Atoi(u.Port())

	// Missing homeId aborts with invalid_discovery_info.
	badInfo := pyval.DictOf("host", u.Hostname(), "port", int64(port), "properties", pyval.NewDict())
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", "zeroconf"), badInfo)
	if err != nil {
		t.Fatalf("Init bad zeroconf: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "invalid_discovery_info" {
		t.Fatalf("got %s/%s, want abort/invalid_discovery_info", res.Type, res.Reason)
	}

	// Valid zeroconf discovery shows zeroconf_confirm and creates entry on confirm.
	goodInfo := pyval.DictOf(
		"host", u.Hostname(),
		"port", int64(port),
		"properties", pyval.DictOf("homeId", strconv.FormatUint(uint64(homeID), 10)),
	)
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", "zeroconf"), goodInfo)
	if err != nil {
		t.Fatalf("Init zeroconf: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "zeroconf_confirm" {
		t.Fatalf("got %s/%s, want form/zeroconf_confirm", res.Type, res.StepID)
	}
	if got := strFromDict(res.Placeholders, "home_id"); got != FormatHomeID(homeID) {
		t.Fatalf("home_id placeholder = %q, want %q", got, FormatHomeID(homeID))
	}

	res, err = env.entries.Flows().Configure(res.FlowID, pyval.NewDict())
	if err != nil {
		t.Fatalf("Confirm zeroconf: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("got %s, want create_entry (errors=%v)", res.Type, res.Errors)
	}
}

func TestSetupDevicesDynamicNodesAndEvents(t *testing.T) {
	env := newTestEnv(t)
	const homeID uint32 = 3536101667
	srv := client.NewFakeServer(client.VersionInfo{
		HomeID:           homeID,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 45,
	}, makeTestServerState(homeID))
	t.Cleanup(srv.Close)

	// Create entry via flow so setup runs automatically.
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, srv.URL()))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure: res=%v err=%v", res, err)
	}
	entry := env.entries.Entries(Domain, false, false)[0]
	if st, _ := entry.State(); st != configentries.Loaded {
		t.Fatalf("entry state = %s, want loaded", st)
	}

	// Verify controller and node devices in device registry.
	ctrlDev := env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 1), entry.EntryID)
	if ctrlDev == nil {
		t.Fatalf("controller device not registered")
	}
	if ctrlDev.ViaDeviceID != nil {
		t.Fatalf("controller ViaDeviceID = %v, want nil", *ctrlDev.ViaDeviceID)
	}
	if ctrlDev.Model == nil || *ctrlDev.Model != "ZST39 LR" {
		t.Fatalf("controller model = %v, want ZST39 LR", ctrlDev.Model)
	}

	node7Dev := env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 7), entry.EntryID)
	if node7Dev == nil {
		t.Fatalf("node 7 device not registered")
	}
	if node7Dev.ViaDeviceID == nil || *node7Dev.ViaDeviceID != ctrlDev.ID {
		t.Fatalf("node 7 ViaDeviceID = %v, want %q", node7Dev.ViaDeviceID, ctrlDev.ID)
	}
	if node7Dev.Name == nil || *node7Dev.Name != "Living Room Dimmer" {
		t.Fatalf("node 7 name = %v, want Living Room Dimmer", node7Dev.Name)
	}
	if node7Dev.Manufacturer == nil || *node7Dev.Manufacturer != "Zooz" {
		t.Fatalf("node 7 manufacturer = %v, want Zooz", node7Dev.Manufacturer)
	}
	if node7Dev.SWVersion == nil || *node7Dev.SWVersion != "2.10" {
		t.Fatalf("node 7 sw_version = %v, want 2.10", node7Dev.SWVersion)
	}
	if node7Dev.AreaID == nil {
		t.Fatalf("node 7 expected suggested area to be created and assigned")
	}
	if len(node7Dev.Identifiers) != 2 {
		t.Fatalf("node 7 identifiers len = %d, want 2: %v", len(node7Dev.Identifiers), node7Dev.Identifiers)
	}

	// Verify NodeForDevice lookup.
	drv, node, err := env.zw.NodeForDevice(node7Dev.ID)
	if err != nil || drv == nil || node == nil || node.NodeID != 7 {
		t.Fatalf("NodeForDevice = (%v, %v, %v)", drv, node, err)
	}

	// Listen for HA bus events.
	valNotifCh := make(chan *core.Event, 4)
	notifCh := make(chan *core.Event, 4)
	valUpdCh := make(chan *core.Event, 4)
	env.hass.Bus.Listen(EventValueNotification, func(ev *core.Event) { valNotifCh <- ev }, nil)
	env.hass.Bus.Listen(EventNotification, func(ev *core.Event) { notifCh <- ev }, nil)
	env.hass.Bus.Listen(EventValueUpdated, func(ev *core.Event) { valUpdCh <- ev }, nil)

	// 1. Push value notification (Central Scene) and verify state label mapping.
	srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value notification",
		"nodeId": 7,
		"args": map[string]any{
			"commandClass":     int(client.CCCentralScene),
			"commandClassName": "Central Scene",
			"endpoint":         0,
			"property":         "scene",
			"propertyName":     "scene",
			"propertyKey":      "001",
			"propertyKeyName":  "001",
			"value":            3,
		},
	})
	select {
	case ev := <-valNotifCh:
		if got := strFromDict(ev.Data, AttrValue); got != "KeyPressed2x" {
			t.Fatalf("value_notification value = %q, want KeyPressed2x", got)
		}
		if got := strFromDict(ev.Data, AttrLabel); got != "Scene 001" {
			t.Fatalf("value_notification label = %q, want Scene 001", got)
		}
		if got := strFromDict(ev.Data, AttrDeviceID); got != node7Dev.ID {
			t.Fatalf("value_notification device_id = %q, want %q", got, node7Dev.ID)
		}
		if got := strFromDict(ev.Data, AttrHomeIDHex); got != FormatHomeID(homeID) {
			t.Fatalf("value_notification home_id_hex = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for zwave_js_value_notification")
	}

	// 2. Push Notification CC event.
	srv.PushEvent(map[string]any{
		"source":        "node",
		"event":         "notification",
		"nodeId":        7,
		"endpointIndex": 0,
		"ccId":          int(client.CCNotification),
		"args": map[string]any{
			"type":       6,
			"label":      "Access Control",
			"event":      22,
			"eventLabel": "Window/door is open",
			"parameters": map[string]any{"userId": 1},
		},
	})
	select {
	case ev := <-notifCh:
		if got := strFromDict(ev.Data, AttrCommandClassName); got != "Notification" {
			t.Fatalf("notification cc_name = %q, want Notification", got)
		}
		if got := strFromDict(ev.Data, AttrEventLabel); got != "Window/door is open" {
			t.Fatalf("notification event_label = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for zwave_js_notification")
	}

	// 3. Watch assumed-state value and push value updated.
	rt := env.zw.Runtime(entry.EntryID)
	rt.WatchValueUpdates(7, "7-38-0-currentValue", "light")
	srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 7,
		"args": map[string]any{
			"commandClass":     int(client.CCSwitchMultilevel),
			"commandClassName": "Multilevel Switch",
			"endpoint":         0,
			"property":         "currentValue",
			"propertyName":     "currentValue",
			"newValue":         99,
		},
	})
	select {
	case ev := <-valUpdCh:
		if got := strFromDict(ev.Data, AttrValue); got != "On" {
			t.Fatalf("value_updated value = %q, want On", got)
		}
		if got := strFromDict(ev.Data, AttrDeviceID); got != node7Dev.ID {
			t.Fatalf("value_updated device_id = %q, want %q", got, node7Dev.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for zwave_js_value_updated")
	}

	// 4. Dynamic node added -> registers device, node removed -> removes device.
	srv.PushEvent(map[string]any{
		"source": "controller",
		"event":  "node added",
		"node": map[string]any{
			"nodeId": 12,
			"ready":  true,
			"name":   "Kitchen Plug",
		},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 12), entry.EntryID) != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 12), entry.EntryID) == nil {
		t.Fatal("node 12 device was not registered on node added")
	}

	srv.PushEvent(map[string]any{
		"source": "controller",
		"event":  "node removed",
		"node":   map[string]any{"nodeId": 12},
		"reason": "excluded",
	})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 12), entry.EntryID) == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, 12), entry.EntryID) != nil {
		t.Fatal("node 12 device was not removed on node removed")
	}

	// 5. Unload & reload.
	if ok, err := env.entries.Unload(context.Background(), entry.EntryID); err != nil || !ok {
		t.Fatalf("Unload: ok=%v err=%v", ok, err)
	}
	if env.zw.Runtime(entry.EntryID) != nil {
		t.Fatal("expected nil runtime after unload")
	}
	if ok, err := env.entries.Setup(context.Background(), entry.EntryID); err != nil || !ok {
		t.Fatalf("Reload Setup: ok=%v err=%v", ok, err)
	}
	if env.zw.Runtime(entry.EntryID) == nil {
		t.Fatal("expected active runtime after reload")
	}
}
