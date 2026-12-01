package zwavejs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/number"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchent "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type recordedCommand struct {
	Command string
	Raw     map[string]any
}

type fakeZWaveServer struct {
	t             *testing.T
	srv           *httptest.Server
	state         client.ServerState
	mu            sync.Mutex
	conn          *websocket.Conn
	cmds          []recordedCommand
	cmdCh         chan recordedCommand
	closed        chan struct{}
	customHandler func(cmd string, req map[string]any) (any, bool)
}

// fakeFailure, returned by a customHandler, answers the command with an
// error frame.
type fakeFailure struct {
	code, message string
	zwaveCode     *int
}

func startFakeZWaveServer(t *testing.T, state client.ServerState) *fakeZWaveServer {
	t.Helper()
	fs := &fakeZWaveServer{
		t:      t,
		state:  state,
		cmdCh:  make(chan recordedCommand, 32),
		closed: make(chan struct{}),
	}
	fs.srv = httptest.NewServer(http.HandlerFunc(fs.handleWS))
	t.Cleanup(func() {
		fs.srv.Close()
	})
	return fs
}

func (f *fakeZWaveServer) wsURL() string {
	return "ws" + strings.TrimPrefix(f.srv.URL, "http")
}

func (f *fakeZWaveServer) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.conn = conn
	f.mu.Unlock()
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()

	ctx := r.Context()
	versionMsg, _ := json.Marshal(map[string]any{
		"type":             "version",
		"driverVersion":    "15.0.0",
		"serverVersion":    "3.4.0",
		"homeId":           f.state.Controller.HomeID,
		"minSchemaVersion": 0,
		"maxSchemaVersion": client.DefaultMaxSchemaVersion,
	})
	if err := conn.Write(ctx, websocket.MessageText, versionMsg); err != nil {
		return
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var req map[string]any
		if err := json.Unmarshal(data, &req); err != nil {
			continue
		}
		msgID, _ := req["messageId"].(string)
		cmd, _ := req["command"].(string)

		switch cmd {
		case "set_api_schema":
			f.writeJSON(ctx, conn, map[string]any{"type": "result", "messageId": msgID, "success": true, "result": map[string]any{}})
		case "start_listening":
			f.writeJSON(ctx, conn, map[string]any{
				"type":      "result",
				"messageId": msgID,
				"success":   true,
				"result":    map[string]any{"state": f.state},
			})
		default:
			rec := recordedCommand{Command: cmd, Raw: req}
			f.mu.Lock()
			f.cmds = append(f.cmds, rec)
			customHandler := f.customHandler
			f.mu.Unlock()
			notify := func() {
				select {
				case f.cmdCh <- rec:
				default:
				}
			}
			var res any = map[string]any{}
			if customHandler != nil {
				if customRes, ok := customHandler(cmd, req); ok {
					if fail, isFail := customRes.(fakeFailure); isFail {
						frame := map[string]any{"type": "result", "messageId": msgID, "success": false, "errorCode": fail.code}
						if fail.zwaveCode != nil {
							frame["zwaveErrorCode"], frame["zwaveErrorMessage"] = *fail.zwaveCode, fail.message
						} else if fail.message != "" {
							frame["message"] = fail.message
						}
						f.writeJSON(ctx, conn, frame)
						notify()
						continue
					}
					res = customRes
					f.writeJSON(ctx, conn, map[string]any{"type": "result", "messageId": msgID, "success": true, "result": res})
					notify()
					continue
				}
			}
			if cmd == "node.set_value" {
				res = map[string]any{"result": map[string]any{"status": 255}}
			} else if cmd == "node.ping" {
				res = map[string]any{"responded": true}
			}
			f.writeJSON(ctx, conn, map[string]any{"type": "result", "messageId": msgID, "success": true, "result": res})
			notify()
		}
	}
}

func (f *fakeZWaveServer) writeJSON(ctx context.Context, conn *websocket.Conn, v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	defer f.mu.Unlock()
	_ = conn.Write(ctx, websocket.MessageText, b)
}

func (f *fakeZWaveServer) sendEvent(event map[string]any) {
	f.t.Helper()
	f.mu.Lock()
	conn := f.conn
	f.mu.Unlock()
	if conn == nil {
		f.t.Fatal("fake server has no active connection")
	}
	f.writeJSON(context.Background(), conn, map[string]any{
		"type":  "event",
		"event": event,
	})
}

func (f *fakeZWaveServer) waitCmd(want string) recordedCommand {
	f.t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case c := <-f.cmdCh:
			if c.Command == want {
				return c
			}
		case <-deadline:
			f.t.Fatalf("timed out waiting for command %q", want)
		}
	}
}

func newPlatformTestEnv(t *testing.T) *testEnv {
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

	comps := map[string]*entity.Component{
		"binary_sensor": binarysensor.Setup(entMgr),
		"button":        button.Setup(entMgr),
		"event":         event.Setup(entMgr),
		"number":        number.Setup(entMgr),
		"select":        selectent.Setup(entMgr),
		"sensor":        sensor.Setup(entMgr),
		"switch":        switchent.Setup(entMgr),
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
	return &testEnv{
		t:       t,
		hass:    h,
		reg:     reg,
		entMgr:  entMgr,
		entries: entries,
		zw:      zw,
	}
}

func waitForState(t *testing.T, h *core.Hass, entityID, want string) *core.State {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.States.Get(entityID); st != nil && st.State == want {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := "<nil>"
	if st := h.States.Get(entityID); st != nil {
		got = st.State
	}
	t.Fatalf("entity %s: got state %q, want %q", entityID, got, want)
	return nil
}

func TestCorePlatformsEndToEnd(t *testing.T) {
	const homeID uint32 = 3245146787
	minZero := 0.0
	maxHundred := 100.0
	minOne := 1.0
	maxTen := 10.0

	state := client.ServerState{
		Controller: client.ControllerState{
			HomeID:    homeID,
			OwnNodeID: 1,
			Status:    client.ControllerStatusReady,
			Statistics: map[string]any{
				"messagesTX": 42,
			},
		},
		Nodes: []client.NodeState{
			{
				NodeID: 1,
				Ready:  true,
				Status: client.NodeStatusAlive,
				DeviceConfig: &client.DeviceConfig{
					Manufacturer: "Zooz",
					Label:        "ZST39",
					Description:  "Controller",
				},
			},
			{
				NodeID: 5,
				Ready:  true,
				Status: client.NodeStatusAlive,
				Name:   "Kitchen Multi",
				DeviceClass: &client.DeviceClass{
					Generic:  client.DeviceClassItem{Key: 0x10, Label: "Binary Switch"},
					Specific: client.DeviceClassItem{Key: 0x01, Label: "Binary Power Switch"},
				},
				DeviceConfig: &client.DeviceConfig{
					Manufacturer: "Zooz",
					Label:        "ZEN15",
					Description:  "Power Switch",
				},
				Statistics: map[string]any{
					"commandsRX": 10,
					"rssi":       127, // NOT_AVAILABLE -> unavailable
				},
				Values: []client.ValueState{
					// Switch (Binary Switch CC 37)
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("currentValue"),
						PropertyName:     "currentValue",
						Value:            false,
						Metadata: client.ValueMetadata{
							Type:     "boolean",
							Readable: true,
							Label:    "Current value",
						},
					},
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("targetValue"),
						PropertyName:     "targetValue",
						Metadata: client.ValueMetadata{
							Type:      "boolean",
							Writeable: true,
							Label:     "Target value",
						},
					},
					// Multilevel Sensor Temperature (CC 49) -> NewZWaveNumericSensor
					{
						CommandClass:     client.CCSensorMultilevel,
						CommandClassName: "Multilevel Sensor",
						Endpoint:         0,
						Property:         client.StringKey("Air temperature"),
						PropertyName:     "Air temperature",
						Value:            22.5,
						Metadata: client.ValueMetadata{
							Type:       "number",
							Readable:   true,
							Label:      "Air temperature",
							Unit:       "°C",
							CCSpecific: map[string]any{"sensorType": 1, "scale": 0},
						},
					},
					// Electric Meter Power (CC 50) -> NewZWaveMeterSensor
					{
						CommandClass:     client.CCMeter,
						CommandClassName: "Meter",
						Endpoint:         0,
						Property:         client.StringKey("value"),
						PropertyName:     "value",
						PropertyKey:      new(client.IntKey(66049)),
						PropertyKeyName:  "Electric_W_Consumed",
						Value:            150.2,
						Metadata: client.ValueMetadata{
							Type:       "number",
							Readable:   true,
							Label:      "Electric Consumed [W]",
							Unit:       "W",
							CCSpecific: map[string]any{"meterType": 1, "scale": 2},
						},
					},
					// Meter reset button (CC 50)
					{
						CommandClass:     client.CCMeter,
						CommandClassName: "Meter",
						Endpoint:         0,
						Property:         client.StringKey("reset"),
						PropertyName:     "reset",
						Metadata: client.ValueMetadata{
							Type:      "boolean",
							Writeable: true,
							Label:     "Reset accumulated values",
						},
					},
					// Battery level (CC 128) -> NewZWaveNumericSensor
					{
						CommandClass:     client.CCBattery,
						CommandClassName: "Battery",
						Endpoint:         0,
						Property:         client.StringKey("level"),
						PropertyName:     "level",
						Value:            87,
						Metadata: client.ValueMetadata{
							Type:     "number",
							Readable: true,
							Label:    "Battery level",
							Unit:     "%",
						},
					},
					// Battery isLow (CC 128) -> ZWaveBooleanBinarySensor
					{
						CommandClass:     client.CCBattery,
						CommandClassName: "Battery",
						Endpoint:         0,
						Property:         client.StringKey("isLow"),
						PropertyName:     "isLow",
						Value:            false,
						Metadata: client.ValueMetadata{
							Type:     "boolean",
							Readable: true,
							Label:    "Low battery level",
						},
					},
					// Notification CC Home Security Motion (CC 113) -> ZWaveNotificationBinarySensor + idle button
					{
						CommandClass:     client.CCNotification,
						CommandClassName: "Notification",
						Endpoint:         0,
						Property:         client.StringKey("Home Security"),
						PropertyName:     "Home Security",
						PropertyKey:      new(client.StringKey("Motion sensor status")),
						PropertyKeyName:  "Motion sensor status",
						Value:            0,
						Metadata: client.ValueMetadata{
							Type:       "number",
							Readable:   true,
							Label:      "Motion sensor status",
							CCSpecific: map[string]any{"notificationType": 7},
							States: map[string]string{
								"0": "idle",
								"8": "Motion detection",
							},
						},
					},
					// Config parameter number (CC 112)
					{
						CommandClass:     client.CCConfiguration,
						CommandClassName: "Configuration",
						Endpoint:         0,
						Property:         client.IntKey(10),
						PropertyName:     "Power Report Threshold",
						Value:            5,
						Metadata: client.ValueMetadata{
							Type:             "number",
							Readable:         true,
							Writeable:        true,
							Min:              &minOne,
							Max:              &maxTen,
							Unit:             "W",
							AllowManualEntry: new(true),
							Label:            "Power Report Threshold",
							States:           map[string]string{"0": "Disabled"},
						},
					},
					// Config parameter select (CC 112)
					{
						CommandClass:     client.CCConfiguration,
						CommandClassName: "Configuration",
						Endpoint:         0,
						Property:         client.IntKey(11),
						PropertyName:     "LED Indicator Mode",
						Value:            1,
						Metadata: client.ValueMetadata{
							Type:             "number",
							Readable:         true,
							Writeable:        true,
							Min:              &minZero,
							Max:              &maxHundred,
							AllowManualEntry: new(false),
							Label:            "LED Indicator Mode",
							States: map[string]string{
								"0": "Always Off",
								"1": "On When Switch On",
							},
						},
					},
					// Central Scene stateless event (CC 91) -> ZwaveEventEntity
					{
						CommandClass:     client.CCCentralScene,
						CommandClassName: "Central Scene",
						Endpoint:         0,
						Property:         client.StringKey("scene"),
						PropertyName:     "scene",
						PropertyKey:      new(client.StringKey("001")),
						PropertyKeyName:  "001",
						Metadata: client.ValueMetadata{
							Type:     "number",
							Readable: true,
							Stateful: new(false),
							Label:    "Scene 001",
							States: map[string]string{
								"0": "KeyPressed",
								"3": "KeyPressed2x",
							},
						},
					},
				},
			},
		},
	}

	fs := startFakeZWaveServer(t, state)
	env := newPlatformTestEnv(t)

	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, fs.wsURL()))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure: res=%v err=%v", res, err)
	}
	entry := env.entries.Entries(Domain, false, false)[0]
	t.Cleanup(func() {
		_, _ = env.entries.Unload(context.Background(), entry.EntryID)
	})

	// 1. Switch entity: check initial state, call turn_on, simulate value updated.
	swID := env.reg.Entities.GetEntityID("switch", Domain, GetUniqueID(homeID, "5-37-0-currentValue"))
	if swID == "" {
		t.Fatal("switch entity not registered")
	}
	waitForState(t, env.hass, swID, "off")

	svcData := pyval.NewDict()
	_ = svcData.Set("entity_id", swID)
	if _, err := env.hass.Services.Call(context.Background(), "switch", "turn_on", svcData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("switch.turn_on: %v", err)
	}
	cmd := fs.waitCmd("node.set_value")
	if cmd.Raw["value"] != true {
		t.Fatalf("switch.turn_on sent value=%v, want true", cmd.Raw["value"])
	}

	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass": 37,
			"endpoint":     0,
			"property":     "currentValue",
			"newValue":     true,
		},
	})
	waitForState(t, env.hass, swID, "on")

	// 2. Sensors: temperature, meter (with extra attrs), battery, node status, controller status.
	tempID := env.reg.Entities.GetEntityID("sensor", Domain, GetUniqueID(homeID, "5-49-0-Air temperature"))
	if tempID == "" {
		t.Fatal("temperature sensor not registered")
	}
	tempSt := waitForState(t, env.hass, tempID, "22.5")
	if u, _ := tempSt.Attributes.Get("unit_of_measurement"); u != "°C" {
		t.Fatalf("temperature unit=%v, want °C", u)
	}

	meterID := env.reg.Entities.GetEntityID("sensor", Domain, GetUniqueID(homeID, "5-50-0-value-66049"))
	if meterID == "" {
		t.Fatal("meter sensor not registered")
	}
	meterSt := waitForState(t, env.hass, meterID, "150.2")
	if mt, _ := meterSt.Attributes.Get(AttrMeterTypeName); mt != "ELECTRIC" {
		t.Fatalf("meter_type_name=%v, want ELECTRIC", mt)
	}

	battID := env.reg.Entities.GetEntityID("sensor", Domain, GetUniqueID(homeID, "5-128-0-level"))
	if battID == "" {
		t.Fatal("battery sensor not registered")
	}
	waitForState(t, env.hass, battID, "87.0")

	nodeStatusID := env.reg.Entities.GetEntityID("sensor", Domain, GetValuelessBaseUniqueID(homeID, 5)+".node_status")
	if nodeStatusID == "" {
		t.Fatal("node_status sensor not registered")
	}
	waitForState(t, env.hass, nodeStatusID, "alive")

	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "dead",
		"nodeId": 5,
	})
	waitForState(t, env.hass, nodeStatusID, "dead")

	ctrlStatusID := env.reg.Entities.GetEntityID("sensor", Domain, GetValuelessBaseUniqueID(homeID, 1)+".controller_status")
	if ctrlStatusID == "" {
		t.Fatal("controller_status sensor not registered")
	}
	waitForState(t, env.hass, ctrlStatusID, "ready")

	// 3. Binary sensors: battery isLow + notification motion.
	lowBattID := env.reg.Entities.GetEntityID("binary_sensor", Domain, GetUniqueID(homeID, "5-128-0-isLow"))
	if lowBattID == "" {
		t.Fatal("battery isLow binary_sensor not registered")
	}
	waitForState(t, env.hass, lowBattID, "off")

	motionID := env.reg.Entities.GetEntityID("binary_sensor", Domain, GetUniqueID(homeID, "5-113-0-Home Security-Motion sensor status")+".8")
	if motionID == "" {
		t.Fatal("notification motion binary_sensor not registered")
	}
	waitForState(t, env.hass, motionID, "off")
	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass": 113,
			"endpoint":     0,
			"property":     "Home Security",
			"propertyKey":  "Motion sensor status",
			"newValue":     8,
		},
	})
	waitForState(t, env.hass, motionID, "on")

	// 4. Buttons: ping button, notification idle button, boolean reset button.
	pingID := env.reg.Entities.GetEntityID("button", Domain, GetValuelessBaseUniqueID(homeID, 5)+".ping")
	if pingID == "" {
		t.Fatal("ping button not registered")
	}
	pingData := pyval.NewDict()
	_ = pingData.Set("entity_id", pingID)
	if _, err := env.hass.Services.Call(context.Background(), "button", "press", pingData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press ping: %v", err)
	}
	fs.waitCmd("node.ping")

	idleID := env.reg.Entities.GetEntityID("button", Domain, GetUniqueID(homeID, "5-113-0-Home Security-Motion sensor status")+".notification_idle")
	if idleID == "" {
		t.Fatal("notification idle button not registered")
	}
	numID := env.reg.Entities.GetEntityID("number", Domain, GetUniqueID(homeID, "5-112-0-10"))
	if numID == "" {
		t.Fatal("config parameter number not registered")
	}
	selID := env.reg.Entities.GetEntityID("select", Domain, GetUniqueID(homeID, "5-112-0-11"))
	if selID == "" {
		t.Fatal("config parameter select not registered")
	}
	// Disabled-by-default entities should be disabled by integration initially.
	for _, eid := range []string{idleID, numID, selID} {
		if ent := env.reg.Entities.Get(eid); ent == nil || ent.DisabledBy == nil || *ent.DisabledBy != "integration" {
			t.Fatalf("entity %s should be disabled by integration by default, got %+v", eid, ent)
		}
		if _, err := env.reg.Entities.UpdateEntity(eid, registry.EntityUpdate{DisabledBy: registry.Set[*string](nil)}); err != nil {
			t.Fatalf("enable %s: %v", eid, err)
		}
	}
	// Reload entry so newly enabled entities are added to the state machine.
	if ok, err := env.entries.Reload(context.Background(), entry.EntryID); err != nil || !ok {
		t.Fatalf("Reload: ok=%v err=%v", ok, err)
	}

	idleData := pyval.NewDict()
	_ = idleData.Set("entity_id", idleID)
	if _, err := env.hass.Services.Call(context.Background(), "button", "press", idleData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press idle: %v", err)
	}
	fs.waitCmd("node.manually_idle_notification_value")

	resetID := env.reg.Entities.GetEntityID("button", Domain, GetUniqueID(homeID, "5-50-0-reset"))
	if resetID == "" {
		t.Fatal("meter reset button not registered")
	}
	resetData := pyval.NewDict()
	_ = resetData.Set("entity_id", resetID)
	if _, err := env.hass.Services.Call(context.Background(), "button", "press", resetData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press reset: %v", err)
	}
	fs.waitCmd("node.set_value")

	// 5. Number (config parameter): check state, reserved_values, set_value.
	numSt := waitForState(t, env.hass, numID, "5.0")
	if _, ok := numSt.Attributes.Get(AttrReservedValues); !ok {
		t.Fatal("config parameter number missing reserved_values attribute")
	}
	numCall := pyval.NewDict()
	_ = numCall.Set("entity_id", numID)
	_ = numCall.Set("value", 8.0)
	if _, err := env.hass.Services.Call(context.Background(), "number", "set_value", numCall, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("number.set_value: %v", err)
	}
	numCmd := fs.waitCmd("node.set_value")
	if numCmd.Raw["value"] != float64(8) {
		t.Fatalf("number.set_value sent value=%v, want 8", numCmd.Raw["value"])
	}

	// 6. Select (config parameter): check current_option and select_option.
	waitForState(t, env.hass, selID, "On When Switch On")
	selCall := pyval.NewDict()
	_ = selCall.Set("entity_id", selID)
	_ = selCall.Set("option", "Always Off")
	if _, err := env.hass.Services.Call(context.Background(), "select", "select_option", selCall, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("select.select_option: %v", err)
	}
	selCmd := fs.waitCmd("node.set_value")
	if selCmd.Raw["value"] != float64(0) {
		t.Fatalf("select.select_option sent value=%v, want 0", selCmd.Raw["value"])
	}

	// 7. Event (Central Scene): trigger via value notification.
	evID := env.reg.Entities.GetEntityID("event", Domain, GetUniqueID(homeID, "5-91-0-scene-001"))
	if evID == "" {
		t.Fatal("central scene event entity not registered")
	}
	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value notification",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass":     91,
			"commandClassName": "Central Scene",
			"endpoint":         0,
			"property":         "scene",
			"propertyName":     "scene",
			"propertyKey":      "001",
			"propertyKeyName":  "001",
			"value":            3,
		},
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := env.hass.States.Get(evID)
		if st != nil {
			if et, _ := st.Attributes.Get("event_type"); et == "KeyPressed2x" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("event entity %s did not record KeyPressed2x", evID)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 8. Availability: value removed marks entity unavailable; value added restores it.
	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value removed",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass": 37,
			"endpoint":     0,
			"property":     "currentValue",
		},
	})
	waitForState(t, env.hass, swID, "unavailable")

	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value added",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass": 37,
			"endpoint":     0,
			"property":     "currentValue",
			"newValue":     false,
			"metadata": map[string]any{
				"type":     "boolean",
				"readable": true,
				"label":    "Current value",
			},
		},
	})
	waitForState(t, env.hass, swID, "off")

	// 9. Late value added after node ready dynamically discovers a new sensor.
	fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "value added",
		"nodeId": 5,
		"args": map[string]any{
			"commandClass":     49,
			"commandClassName": "Multilevel Sensor",
			"endpoint":         0,
			"property":         "Humidity",
			"propertyName":     "Humidity",
			"newValue":         55,
			"metadata": map[string]any{
				"type":       "number",
				"readable":   true,
				"label":      "Humidity",
				"unit":       "%",
				"ccSpecific": map[string]any{"sensorType": 5, "scale": 0},
			},
		},
	})
	lateUID := GetUniqueID(homeID, "5-49-0-Humidity")
	deadline = time.Now().Add(3 * time.Second)
	var lateID string
	for time.Now().Before(deadline) {
		if lateID = env.reg.Entities.GetEntityID("sensor", Domain, lateUID); lateID != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lateID == "" {
		t.Fatal("late-added humidity sensor was not discovered")
	}
	waitForState(t, env.hass, lateID, "55.0")
}
