package zwavejs

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func setupRichPlatformHarness(t *testing.T, state client.ServerState) (*testEnv, *fakeZWaveServer, *configentries.Entry) {
	t.Helper()
	srv := startFakeZWaveServer(t, state)

	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	t.Cleanup(func() { h.Stop(context.Background()) })

	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	entMgr := entity.NewManager(h, reg, entity.Options{})

	comps := map[string]*entity.Component{
		"climate":    climate.Setup(entMgr),
		"cover":      cover.Setup(entMgr),
		"fan":        fan.Setup(entMgr),
		"humidifier": humidifier.Setup(entMgr),
		"light":      light.Setup(entMgr),
		"lock":       lock.Setup(entMgr),
		"siren":      siren.Setup(entMgr),
		"update":     update.Setup(entMgr),
	}

	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   entMgr,
		Component: func(domain string) *entity.Component {
			return comps[domain]
		},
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

	res, err := entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, srv.wsURL()))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure: res=%v err=%v", res, err)
	}
	entry := entries.Entries(Domain, false, false)[0]
	t.Cleanup(func() {
		_, _ = entries.Unload(context.Background(), entry.EntryID)
	})

	env := &testEnv{
		t:       t,
		hass:    h,
		reg:     reg,
		entMgr:  entMgr,
		entries: entries,
		zw:      zw,
	}
	return env, srv, entry
}

func makeRichTestState() client.ServerState {
	min0 := 0.0
	max99 := 99.0
	minHum := 30.0
	maxHum := 80.0
	minTemp := 50.0
	maxTemp := 90.0

	// Node 1: Controller
	ctrlNode := client.NodeState{
		NodeID: 1,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Controller",
	}

	// Node 2: RGBW/CT Dimmer Light + Firmware Update MD
	lightNode := client.NodeState{
		NodeID:          2,
		Status:          client.NodeStatusAlive,
		Ready:           true,
		Name:            "Living Room Bulb",
		FirmwareVersion: "1.0.0",
		DeviceClass: &client.DeviceClass{
			Generic:  client.DeviceClassItem{Key: 0x11, Label: "Multilevel Switch"},
			Specific: client.DeviceClassItem{Key: 0x01, Label: "Multilevel Power Switch"},
		},
		Endpoints: []client.EndpointState{
			{
				NodeID: 2,
				Index:  0,
				CommandClasses: []client.CommandClassInfo{
					{ID: client.CCSwitchMultilevel, Name: "Multilevel Switch", Version: 4},
					{ID: client.CCColorSwitch, Name: "Color Switch", Version: 3},
					{ID: client.CCFirmwareUpdateMD, Name: "Firmware Update Meta Data", Version: 5},
				},
			},
		},
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("currentValue"), Value: float64(50),
				Metadata: client.ValueMetadata{Type: "number", Readable: true, Min: &min0, Max: &max99},
			},
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("targetValue"), Value: float64(50),
				Metadata: client.ValueMetadata{Type: "number", Writeable: true, ValueChangeOptions: []string{"transitionDuration"}},
			},
			{
				Endpoint: 0, CommandClass: client.CCColorSwitch, CCVersion: 3,
				Property: client.StringKey("currentColor"),
				Value:    map[string]any{"red": float64(255), "green": float64(0), "blue": float64(0), "warmWhite": float64(0), "coldWhite": float64(0)},
				Metadata: client.ValueMetadata{Type: "any", Readable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCColorSwitch, CCVersion: 3,
				Property: client.StringKey("targetColor"),
				Metadata: client.ValueMetadata{Type: "any", Writeable: true, ValueChangeOptions: []string{"transitionDuration"}},
			},
			{Endpoint: 0, CommandClass: client.CCColorSwitch, Property: client.StringKey("currentColor"), PropertyKey: new(client.IntKey(0)), Value: float64(0), Metadata: client.ValueMetadata{Type: "number"}},
			{Endpoint: 0, CommandClass: client.CCColorSwitch, Property: client.StringKey("currentColor"), PropertyKey: new(client.IntKey(1)), Value: float64(0), Metadata: client.ValueMetadata{Type: "number"}},
			{Endpoint: 0, CommandClass: client.CCColorSwitch, Property: client.StringKey("currentColor"), PropertyKey: new(client.IntKey(2)), Value: float64(255), Metadata: client.ValueMetadata{Type: "number"}},
			{Endpoint: 0, CommandClass: client.CCColorSwitch, Property: client.StringKey("currentColor"), PropertyKey: new(client.IntKey(3)), Value: float64(0), Metadata: client.ValueMetadata{Type: "number"}},
			{Endpoint: 0, CommandClass: client.CCColorSwitch, Property: client.StringKey("currentColor"), PropertyKey: new(client.IntKey(4)), Value: float64(0), Metadata: client.ValueMetadata{Type: "number"}},
		},
	}

	// Node 3: Multilevel Cover (Motor Control Class C)
	coverNode := client.NodeState{
		NodeID: 3,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Bedroom Shade",
		DeviceClass: &client.DeviceClass{
			Generic:  client.DeviceClassItem{Key: 0x11, Label: "Multilevel Switch"},
			Specific: client.DeviceClassItem{Key: 0x07, Label: "Motor Control Class C"},
		},
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("currentValue"), Value: float64(0),
				Metadata: client.ValueMetadata{Type: "number", Readable: true, Min: &min0, Max: &max99},
			},
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("targetValue"), Value: float64(0),
				Metadata: client.ValueMetadata{Type: "number", Writeable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("Open"), Value: false,
				Metadata: client.ValueMetadata{Type: "boolean", Writeable: true},
			},
		},
	}

	// Node 4: Motorized Barrier (Garage Door)
	garageNode := client.NodeState{
		NodeID: 4,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Garage Door",
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCBarrierOperator, CCVersion: 1,
				Property: client.StringKey("currentState"), Value: float64(0),
				Metadata: client.ValueMetadata{Type: "number", Readable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCBarrierOperator, CCVersion: 1,
				Property: client.StringKey("targetState"), Value: float64(0),
				Metadata: client.ValueMetadata{Type: "number", Writeable: true},
			},
		},
	}

	// Node 5: Door Lock + User Code CC
	lockNode := client.NodeState{
		NodeID: 5,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Front Door",
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCDoorLock, CCVersion: 2,
				Property: client.StringKey("currentMode"), Value: float64(255),
				Metadata: client.ValueMetadata{Type: "number", Readable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCDoorLock, CCVersion: 2,
				Property: client.StringKey("targetMode"), Value: float64(255),
				Metadata: client.ValueMetadata{Type: "number", Writeable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCUserCode, CCVersion: 1,
				Property: client.StringKey("userCode"), PropertyKey: new(client.IntKey(1)),
				Value: "1234", Metadata: client.ValueMetadata{Type: "string", Readable: true, Writeable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCUserCode, CCVersion: 1,
				Property: client.StringKey("userIdStatus"), PropertyKey: new(client.IntKey(1)),
				Value: float64(1), Metadata: client.ValueMetadata{Type: "number", Readable: true, Writeable: true},
			},
		},
	}

	// Node 6: Thermostat (Climate)
	climateNode := client.NodeState{
		NodeID: 6,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Hallway Thermostat",
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCThermostatMode, CCVersion: 3,
				Property: client.StringKey("mode"), Value: float64(1),
				Metadata: client.ValueMetadata{
					Type: "number", Readable: true, Writeable: true,
					States: map[string]string{"0": "Off", "1": "Heat", "2": "Cool", "3": "Auto", "11": "Energy Heat"},
				},
			},
			{
				Endpoint: 0, CommandClass: client.CCThermostatOperatingState, CCVersion: 1,
				Property: client.StringKey("state"), Value: float64(1),
				Metadata: client.ValueMetadata{Type: "number", Readable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCThermostatSetpoint, CCVersion: 3,
				Property: client.StringKey("setpoint"), PropertyKey: new(client.IntKey(1)),
				Value: float64(70), Metadata: client.ValueMetadata{Type: "number", Unit: "°F", Min: &minTemp, Max: &maxTemp},
			},
			{
				Endpoint: 0, CommandClass: client.CCThermostatSetpoint, CCVersion: 3,
				Property: client.StringKey("setpoint"), PropertyKey: new(client.IntKey(2)),
				Value: float64(76), Metadata: client.ValueMetadata{Type: "number", Unit: "°F", Min: &minTemp, Max: &maxTemp},
			},
			{
				Endpoint: 0, CommandClass: client.CCSensorMultilevel, CCVersion: 5,
				Property: client.StringKey("Air temperature"), Value: float64(69.5),
				Metadata: client.ValueMetadata{Type: "number", Unit: "°F"},
			},
			{
				Endpoint: 0, CommandClass: client.CCThermostatFanMode, CCVersion: 1,
				Property: client.StringKey("mode"), Value: float64(0),
				Metadata: client.ValueMetadata{
					Type: "number", Readable: true, Writeable: true,
					States: map[string]string{"0": "Auto low", "1": "Low"},
				},
			},
			{
				Endpoint: 0, CommandClass: client.CCThermostatFanState, CCVersion: 1,
				Property: client.StringKey("state"), Value: float64(1),
				Metadata: client.ValueMetadata{
					Type: "number", Readable: true,
					States: map[string]string{"0": "Idle / off", "1": "Running / running low"},
				},
			},
		},
	}

	// Node 7: Multilevel Fan
	fanNode := client.NodeState{
		NodeID: 7,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Office Fan",
		DeviceClass: &client.DeviceClass{
			Generic:  client.DeviceClassItem{Key: 0x11, Label: "Multilevel Switch"},
			Specific: client.DeviceClassItem{Key: 0x08, Label: "Fan Switch"},
		},
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("currentValue"), Value: float64(50),
				Metadata: client.ValueMetadata{Type: "number", Readable: true},
			},
			{
				Endpoint: 0, CommandClass: client.CCSwitchMultilevel, CCVersion: 4,
				Property: client.StringKey("targetValue"), Value: float64(50),
				Metadata: client.ValueMetadata{Type: "number", Writeable: true},
			},
		},
	}

	// Node 8: Humidifier / Dehumidifier
	humNode := client.NodeState{
		NodeID: 8,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Basement Humidity",
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCHumidityControlMode, CCVersion: 1,
				Property: client.StringKey("mode"), Value: float64(1),
				Metadata: client.ValueMetadata{
					Type: "number", Readable: true, Writeable: true,
					States: map[string]string{"0": "Off", "1": "Humidify", "2": "Dehumidify", "3": "Auto"},
				},
			},
			{
				Endpoint: 0, CommandClass: client.CCHumidityControlSetpoint, CCVersion: 1,
				Property: client.StringKey("setpoint"), PropertyKey: new(client.IntKey(1)),
				Value: float64(45), Metadata: client.ValueMetadata{Type: "number", Min: &minHum, Max: &maxHum},
			},
			{
				Endpoint: 0, CommandClass: client.CCHumidityControlSetpoint, CCVersion: 1,
				Property: client.StringKey("setpoint"), PropertyKey: new(client.IntKey(2)),
				Value: float64(55), Metadata: client.ValueMetadata{Type: "number", Min: &minHum, Max: &maxHum},
			},
		},
	}

	// Node 9: Siren (Sound Switch CC)
	sirenNode := client.NodeState{
		NodeID: 9,
		Status: client.NodeStatusAlive,
		Ready:  true,
		Name:   "Hallway Siren",
		Values: []client.ValueState{
			{
				Endpoint: 0, CommandClass: client.CCSoundSwitch, CCVersion: 1,
				Property: client.StringKey("toneId"), Value: float64(0),
				Metadata: client.ValueMetadata{
					Type: "number", Readable: true, Writeable: true,
					States: map[string]string{"1": "Doorbell", "2": "Alarm"},
				},
			},
		},
	}

	return client.ServerState{
		Controller: client.ControllerState{
			HomeID:    0xdeadbeef,
			OwnNodeID: 1,
			Status:    client.ControllerStatusReady,
		},
		Nodes: []client.NodeState{
			ctrlNode, lightNode, coverNode, garageNode, lockNode,
			climateNode, fanNode, humNode, sirenNode,
		},
	}
}

func TestRichPlatformsEndToEnd(t *testing.T) {
	env, srv, entry := setupRichPlatformHarness(t, makeRichTestState())
	hass := env.hass
	ctx := context.Background()
	callOpts := core.CallOptions{Blocking: true}

	// Configure custom responses for cover working status & firmware updates.
	srv.mu.Lock()
	srv.customHandler = func(cmd string, req map[string]any) (any, bool) {
		switch cmd {
		case "node.set_value":
			if nid, ok := toInt(req["nodeId"]); ok && nid == 3 {
				if vid, ok := req["valueId"].(map[string]any); ok && vid["property"] == "targetValue" {
					return map[string]any{"result": map[string]any{"status": int(client.SetValueStatusWorking)}}, true
				}
			}
		case "controller.get_available_firmware_updates":
			return map[string]any{
				"updates": []map[string]any{
					{
						"version":   "2.0.0",
						"changelog": "Bug fixes and stability improvements",
						"channel":   "stable",
						"files":     []map[string]any{{"target": 0, "url": "https://example.invalid/fw.gbl", "integrity": "sha256:abc"}},
					},
				},
			}, true
		case "controller.firmware_update_ota":
			go func() {
				time.Sleep(15 * time.Millisecond)
				srv.sendEvent(map[string]any{
					"source":   "node",
					"event":    "firmware update progress",
					"nodeId":   2,
					"progress": map[string]any{"progress": 50},
				})
				time.Sleep(15 * time.Millisecond)
				srv.sendEvent(map[string]any{
					"source": "node",
					"event":  "firmware update finished",
					"nodeId": 2,
					"result": map[string]any{"status": 255, "success": true},
				})
			}()
			return map[string]any{"result": map[string]any{"status": 255, "success": true}}, true
		}
		return nil, false
	}
	srv.mu.Unlock()

	// 1. LIGHT
	waitForState(t, hass, "light.living_room_bulb", "on")
	if _, err := hass.Services.Call(ctx, "light", "turn_on", pyval.DictOf(
		"entity_id", "light.living_room_bulb",
		"brightness", int64(255),
		"color_temp_kelvin", int64(4000),
		"transition", float64(2),
	), callOpts); err != nil {
		t.Fatalf("light.turn_on: %v", err)
	}
	c1 := srv.waitCmd("node.set_value")
	c2 := srv.waitCmd("node.set_value")
	if c1.Raw["value"] == nil || c2.Raw["value"] == nil {
		t.Fatalf("unexpected light set_value cmds: %+v, %+v", c1.Raw, c2.Raw)
	}

	// 2. COVER (multilevel + moving state + barrier)
	waitForState(t, hass, "cover.bedroom_shade", "closed")
	if _, err := hass.Services.Call(ctx, "cover", "open_cover", pyval.DictOf(
		"entity_id", "cover.bedroom_shade",
	), callOpts); err != nil {
		t.Fatalf("cover.open_cover: %v", err)
	}
	srv.waitCmd("node.set_value")
	waitForState(t, hass, "cover.bedroom_shade", "opening")
	srv.sendEvent(map[string]any{
		"source": "node", "event": "value updated", "nodeId": 3,
		"args": map[string]any{"commandClass": 38, "endpoint": 0, "property": "targetValue", "newValue": 99},
	})
	srv.sendEvent(map[string]any{
		"source": "node", "event": "value updated", "nodeId": 3,
		"args": map[string]any{"commandClass": 38, "endpoint": 0, "property": "currentValue", "newValue": 99},
	})
	waitForState(t, hass, "cover.bedroom_shade", "open")

	waitForState(t, hass, "cover.garage_door", "closed")
	if _, err := hass.Services.Call(ctx, "cover", "open_cover", pyval.DictOf(
		"entity_id", "cover.garage_door",
	), callOpts); err != nil {
		t.Fatalf("garage open_cover: %v", err)
	}
	gcmd := srv.waitCmd("node.set_value")
	if v, ok := toInt(gcmd.Raw["value"]); !ok || v != barrierStateOpen {
		t.Fatalf("expected barrier open (255), got %v", gcmd.Raw["value"])
	}

	// 3. LOCK + usercode helpers
	waitForState(t, hass, "lock.front_door", "locked")
	if _, err := hass.Services.Call(ctx, "lock", "unlock", pyval.DictOf(
		"entity_id", "lock.front_door",
	), callOpts); err != nil {
		t.Fatalf("lock.unlock: %v", err)
	}
	lcmd := srv.waitCmd("node.set_value")
	if v, ok := toInt(lcmd.Raw["value"]); !ok || v != doorLockModeUnsecured {
		t.Fatalf("expected unlock (0), got %v", lcmd.Raw["value"])
	}
	rt := env.zw.Runtime(entry.EntryID)
	lockEnt := rt.platforms["lock"].Entity("lock.front_door").(*zwaveLock)
	slots := lockEnt.GetAllLockUsercodes()
	if len(slots) != 1 || slots[0].CodeSlot != 1 || slots[0].Usercode != "1234" || slots[0].InUse == nil || !*slots[0].InUse {
		t.Fatalf("unexpected lock usercodes: %+v", slots)
	}
	if err := lockEnt.SetLockUsercode(ctx, 1, "5678"); err != nil {
		t.Fatalf("SetLockUsercode: %v", err)
	}
	srv.waitCmd("node.set_value")
	if err := lockEnt.ClearLockUsercode(ctx, 1); err != nil {
		t.Fatalf("ClearLockUsercode: %v", err)
	}
	srv.waitCmd("node.set_value")
	if err := lockEnt.SetLockConfiguration(ctx, map[string]any{"operationType": 1}); err != nil {
		t.Fatalf("SetLockConfiguration: %v", err)
	}
	srv.waitCmd("endpoint.invoke_cc_api")

	// 4. CLIMATE
	waitForState(t, hass, "climate.hallway_thermostat", "heat")
	if _, err := hass.Services.Call(ctx, "climate", "set_temperature", pyval.DictOf(
		"entity_id", "climate.hallway_thermostat",
		"temperature", float64(22.4), // 22.4°C = 72.32°F -> Fahrenheit rounding -> 72.5°F
	), callOpts); err != nil {
		t.Fatalf("climate.set_temperature: %v", err)
	}
	tcmd := srv.waitCmd("node.set_value")
	if f, ok := toFloat64(tcmd.Raw["value"]); !ok || f != 72.5 {
		t.Fatalf("expected rounded Fahrenheit setpoint 72.5, got %v", tcmd.Raw["value"])
	}
	if _, err := hass.Services.Call(ctx, "climate", "set_fan_mode", pyval.DictOf(
		"entity_id", "climate.hallway_thermostat",
		"fan_mode", "Low",
	), callOpts); err != nil {
		t.Fatalf("climate.set_fan_mode: %v", err)
	}
	srv.waitCmd("node.set_value")
	if _, err := hass.Services.Call(ctx, "climate", "set_preset_mode", pyval.DictOf(
		"entity_id", "climate.hallway_thermostat",
		"preset_mode", "Energy Heat",
	), callOpts); err != nil {
		t.Fatalf("climate.set_preset_mode: %v", err)
	}
	srv.waitCmd("node.set_value")

	// 5. FAN
	waitForState(t, hass, "fan.office_fan", "on")
	if _, err := hass.Services.Call(ctx, "fan", "set_percentage", pyval.DictOf(
		"entity_id", "fan.office_fan",
		"percentage", int64(50),
	), callOpts); err != nil {
		t.Fatalf("fan.set_percentage: %v", err)
	}
	srv.waitCmd("node.set_value")
	if _, err := hass.Services.Call(ctx, "fan", "turn_off", pyval.DictOf(
		"entity_id", "fan.office_fan",
	), callOpts); err != nil {
		t.Fatalf("fan.turn_off: %v", err)
	}
	fcmd := srv.waitCmd("node.set_value")
	if v, ok := toInt(fcmd.Raw["value"]); !ok || v != 0 {
		t.Fatalf("expected fan off (0), got %v", fcmd.Raw["value"])
	}

	// 6. HUMIDIFIER (humidifier + dehumidifier created from modes 1 & 2)
	waitForState(t, hass, "humidifier.basement_humidity_humidifier", "on")
	waitForState(t, hass, "humidifier.basement_humidity_dehumidifier", "off")
	if _, err := hass.Services.Call(ctx, "humidifier", "set_humidity", pyval.DictOf(
		"entity_id", "humidifier.basement_humidity_humidifier",
		"humidity", int64(50),
	), callOpts); err != nil {
		t.Fatalf("humidifier.set_humidity: %v", err)
	}
	srv.waitCmd("node.set_value")

	// 7. SIREN
	sirenID := env.reg.Entities.GetEntityID("siren", Domain, GetUniqueID(0xdeadbeef, "9-121-0-toneId"))
	if sirenID == "" {
		t.Fatal("siren entity not registered")
	}
	waitForState(t, hass, sirenID, "off")
	if _, err := hass.Services.Call(ctx, "siren", "turn_on", pyval.DictOf(
		"entity_id", sirenID,
		"tone", "Alarm",
		"volume_level", float64(0.8),
	), callOpts); err != nil {
		t.Fatalf("siren.turn_on: %v", err)
	}
	scmd := srv.waitCmd("node.set_value")
	if v, ok := toInt(scmd.Raw["value"]); !ok || v != 2 {
		t.Fatalf("expected siren tone 2, got %v", scmd.Raw["value"])
	}

	// 8. UPDATE (firmware update entity on Node 2)
	waitForState(t, hass, "update.living_room_bulb_firmware", "off")
	updEnt := rt.platforms["update"].Entity("update.living_room_bulb_firmware").(*zwaveFirmwareUpdateEntity)
	if err := updEnt.CheckForUpdates(ctx); err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	waitForState(t, hass, "update.living_room_bulb_firmware", "on")
	if notes := updEnt.ReleaseNotes(); notes == nil || *notes == "" {
		t.Fatalf("expected release notes, got %v", notes)
	}
	if _, err := hass.Services.Call(ctx, "update", "install", pyval.DictOf(
		"entity_id", "update.living_room_bulb_firmware",
	), callOpts); err != nil {
		t.Fatalf("update.install: %v", err)
	}
	finalUpd := waitForState(t, hass, "update.living_room_bulb_firmware", "off")
	if got, _ := finalUpd.Attributes.Get("installed_version"); got != "2.0.0" {
		t.Fatalf("expected installed_version=2.0.0, got %v", got)
	}
}
