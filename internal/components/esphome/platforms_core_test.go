package esphome

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/date"
	"github.com/gonzalop/hago/internal/components/datetime"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/number"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/text"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
	"google.golang.org/protobuf/proto"
)

func newPlatformTestEnv(t *testing.T, dir string) *testEnv {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	h := core.New(core.Options{ConfigDir: dir})
	t.Cleanup(func() { h.Stop(context.Background()) })

	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	entMgr := entity.NewManager(h, reg, entity.Options{})
	for _, setup := range []func(*entity.Manager) *entity.Component{
		alarmcontrolpanel.Setup,
		binarysensor.Setup,
		button.Setup,
		camera.Setup,
		climate.Setup,
		cover.Setup,
		date.Setup,
		datetime.Setup,
		event.Setup,
		fan.Setup,
		light.Setup,
		lock.Setup,
		number.Setup,
		selectcomp.Setup,
		sensor.Setup,
		siren.Setup,
		switchcomp.Setup,
		text.Setup,
		timecomp.Setup,
		update.Setup,
		valve.Setup,
		waterheater.Setup,
	} {
		setup(entMgr)
	}
	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   entMgr,
		Component:  func(domain string) *entity.Component { return entMgr.Component(domain) },
	})
	if err := entries.Load(); err != nil {
		t.Fatalf("entries.Load: %v", err)
	}
	tmpl := template.NewEnv()
	esp := Register(Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
		Entities:      entMgr,
		Templates:     tmpl,
	})
	return &testEnv{
		t:       t,
		hass:    h,
		reg:     reg,
		entMgr:  entMgr,
		entries: entries,
		tmpl:    tmpl,
		esp:     esp,
	}
}

func waitState(t *testing.T, h *core.Hass, entityID, want string) *core.State {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.States.Get(entityID); st != nil && st.State == want {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := h.States.Get(entityID)
	got := "<nil>"
	if st != nil {
		got = st.State
	}
	t.Fatalf("timed out waiting for %s == %q (got %q)", entityID, want, got)
	return nil
}

func waitStateAny(t *testing.T, h *core.Hass, entityID string) *core.State {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.States.Get(entityID); st != nil {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s state to exist", entityID)
	return nil
}

func TestCorePlatformsLiveAndCommands(t *testing.T) {
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:01"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "living-room",
		FriendlyName:   "Living Room",
		MacAddress:     mac,
		EsphomeVersion: "2026.1.0",
		Model:          "esp32",
		Manufacturer:   "Espressif",
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesBinarySensorResponse{
			ObjectId:    "motion",
			Key:         1,
			Name:        "Motion",
			DeviceClass: "motion",
		},
		&pb.ListEntitiesBinarySensorResponse{
			ObjectId:             "status",
			Key:                  2,
			Name:                 "Status",
			DeviceClass:          "connectivity",
			IsStatusBinarySensor: true,
		},
		&pb.ListEntitiesSensorResponse{
			ObjectId:          "temperature",
			Key:               3,
			Name:              "Temperature",
			DeviceClass:       "temperature",
			UnitOfMeasurement: "°C",
			AccuracyDecimals:  1,
			StateClass:        pb.SensorStateClass_STATE_CLASS_MEASUREMENT,
		},
		&pb.ListEntitiesSensorResponse{
			ObjectId:    "boot_time",
			Key:         4,
			Name:        "Boot Time",
			DeviceClass: "timestamp",
		},
		&pb.ListEntitiesTextSensorResponse{
			ObjectId: "firmware",
			Key:      5,
			Name:     "Firmware",
			Icon:     "mdi:chip",
		},
		&pb.ListEntitiesTextSensorResponse{
			ObjectId:    "build_date",
			Key:         6,
			Name:        "Build Date",
			DeviceClass: "date",
		},
		&pb.ListEntitiesSwitchResponse{
			ObjectId:     "relay",
			Key:          7,
			Name:         "Relay",
			DeviceClass:  "outlet",
			AssumedState: true,
		},
		&pb.ListEntitiesButtonResponse{
			ObjectId:    "restart",
			Key:         8,
			Name:        "Restart",
			DeviceClass: "restart",
		},
		&pb.ListEntitiesNumberResponse{
			ObjectId:    "brightness",
			Key:         9,
			Name:        "Brightness",
			MinValue:    0,
			MaxValue:    100,
			Step:        5,
			Mode:        pb.NumberMode_NUMBER_MODE_SLIDER,
			DeviceClass: "battery",
		},
		&pb.ListEntitiesSelectResponse{
			ObjectId: "mode",
			Key:      10,
			Name:     "Mode",
			Options:  []string{"eco", "boost", "off"},
		},
		&pb.ListEntitiesTextResponse{
			ObjectId:  "label",
			Key:       11,
			Name:      "Label",
			MinLength: 1,
			MaxLength: 32,
			Mode:      pb.TextMode_TEXT_MODE_TEXT,
		},
	}
	fn.initialStates = []proto.Message{
		&pb.BinarySensorStateResponse{Key: 1, State: true},
		&pb.SensorStateResponse{Key: 3, State: 22.5},
		&pb.SensorStateResponse{Key: 4, State: 1700000000},
		&pb.TextSensorStateResponse{Key: 5, State: "2026.1.0"},
		&pb.TextSensorStateResponse{Key: 6, State: "2026-01-15"},
		&pb.SwitchStateResponse{Key: 7, State: false},
		&pb.NumberStateResponse{Key: 9, State: 50},
		&pb.SelectStateResponse{Key: 10, State: "eco"},
		&pb.TextStateResponse{Key: 11, State: "hello"},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Living Room",
		UniqueID: new(FormatMAC(mac)),
		Data: pyval.DictOf(
			ConfHost, host,
			ConfPort, int64(port),
			ConfDeviceName, "living-room",
		),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })

	waitState(t, env.hass, "binary_sensor.living_room_motion", "on")
	waitState(t, env.hass, "binary_sensor.living_room_status", "on")
	stTemp := waitState(t, env.hass, "sensor.living_room_temperature", "22.5")
	if u, _ := stTemp.Attributes.GetStr("unit_of_measurement"); u != "°C" {
		t.Fatalf("unit_of_measurement = %v, want °C", u)
	}
	if sc, _ := stTemp.Attributes.GetStr("state_class"); sc != "measurement" {
		t.Fatalf("state_class = %v, want measurement", sc)
	}
	waitStateAny(t, env.hass, "sensor.living_room_boot_time")
	stFW := waitState(t, env.hass, "sensor.living_room_firmware", "2026.1.0")
	if ic, _ := stFW.Attributes.GetStr("icon"); ic != "mdi:chip" {
		t.Fatalf("icon = %v, want mdi:chip", ic)
	}
	waitState(t, env.hass, "sensor.living_room_build_date", "2026-01-15")
	stSw := waitState(t, env.hass, "switch.living_room_relay", "off")
	if dc, _ := stSw.Attributes.GetStr("device_class"); dc != "outlet" {
		t.Fatalf("switch device_class = %v, want outlet", dc)
	}
	waitState(t, env.hass, "button.living_room_restart", "unknown")
	stNum := waitState(t, env.hass, "number.living_room_brightness", "50.0")
	if mode, _ := stNum.Attributes.GetStr("mode"); mode != "slider" {
		t.Fatalf("number mode = %v, want slider", mode)
	}
	waitState(t, env.hass, "select.living_room_mode", "eco")
	waitState(t, env.hass, "text.living_room_label", "hello")

	// NaN sensor becomes unknown.
	fn.sendToLatest(&pb.SensorStateResponse{Key: 3, State: float32(math.NaN())})
	waitState(t, env.hass, "sensor.living_room_temperature", "unknown")

	// Missing number state becomes unknown.
	fn.sendToLatest(&pb.NumberStateResponse{Key: 9, MissingState: true})
	waitState(t, env.hass, "number.living_room_brightness", "unknown")

	// Commands: switch.turn_on
	if _, err := env.hass.Services.Call(context.Background(), "switch", "turn_on",
		pyval.DictOf("entity_id", "switch.living_room_relay"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("switch.turn_on: %v", err)
	}
	swCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.SwitchCommandRequest); return ok }).(*pb.SwitchCommandRequest)
	if swCmd.Key != 7 || !swCmd.State {
		t.Fatalf("unexpected SwitchCommandRequest: %+v", swCmd)
	}

	// Commands: button.press
	if _, err := env.hass.Services.Call(context.Background(), "button", "press",
		pyval.DictOf("entity_id", "button.living_room_restart"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press: %v", err)
	}
	btnCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.ButtonCommandRequest); return ok }).(*pb.ButtonCommandRequest)
	if btnCmd.Key != 8 {
		t.Fatalf("unexpected ButtonCommandRequest: %+v", btnCmd)
	}
	if stBtn := env.hass.States.Get("button.living_room_restart"); stBtn == nil || stBtn.State == "unknown" || stBtn.State == "unavailable" {
		t.Fatalf("expected timestamp state on pressed button, got %+v", stBtn)
	}

	// Commands: number.set_value
	if _, err := env.hass.Services.Call(context.Background(), "number", "set_value",
		pyval.DictOf("entity_id", "number.living_room_brightness", "value", 75.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("number.set_value: %v", err)
	}
	numCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.NumberCommandRequest); return ok }).(*pb.NumberCommandRequest)
	if numCmd.Key != 9 || numCmd.State != 75 {
		t.Fatalf("unexpected NumberCommandRequest: %+v", numCmd)
	}

	// Commands: select.select_option
	if _, err := env.hass.Services.Call(context.Background(), "select", "select_option",
		pyval.DictOf("entity_id", "select.living_room_mode", "option", "boost"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("select.select_option: %v", err)
	}
	selCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.SelectCommandRequest); return ok }).(*pb.SelectCommandRequest)
	if selCmd.Key != 10 || selCmd.State != "boost" {
		t.Fatalf("unexpected SelectCommandRequest: %+v", selCmd)
	}

	// Commands: text.set_value
	if _, err := env.hass.Services.Call(context.Background(), "text", "set_value",
		pyval.DictOf("entity_id", "text.living_room_label", "value", "world"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("text.set_value: %v", err)
	}
	txtCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.TextCommandRequest); return ok }).(*pb.TextCommandRequest)
	if txtCmd.Key != 11 || txtCmd.State != "world" {
		t.Fatalf("unexpected TextCommandRequest: %+v", txtCmd)
	}

	// Simulate unexpected drop -> regular entities unavailable, status binary_sensor stays available ("off").
	_ = fn.ln.Close()
	fn.mu.Lock()
	for _, c := range fn.conns {
		_ = c.Close()
	}
	fn.mu.Unlock()

	waitState(t, env.hass, "switch.living_room_relay", "unavailable")
	waitState(t, env.hass, "button.living_room_restart", "unavailable")
	waitState(t, env.hass, "binary_sensor.living_room_status", "off")
}

func TestDeepSleepStateCachingAndAvailability(t *testing.T) {
	dir := t.TempDir()
	env1 := newPlatformTestEnv(t, dir)
	mac := "AA:BB:CC:DD:EE:02"
	entryID := "deep-sleep-entry"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:         "garden-sensor",
		FriendlyName: "Garden Sensor",
		MacAddress:   mac,
		HasDeepSleep: true,
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesSensorResponse{ObjectId: "soil", Key: 1, Name: "Soil Moisture", UnitOfMeasurement: "%"},
		&pb.ListEntitiesSwitchResponse{ObjectId: "pump", Key: 2, Name: "Pump"},
	}
	fn.initialStates = []proto.Message{
		&pb.SensorStateResponse{Key: 1, State: 42},
		&pb.SwitchStateResponse{Key: 2, State: true},
	}

	host, port := fn.hostPort()
	entry, err := env1.entries.Add(context.Background(), configentries.NewEntry{
		EntryID:  entryID,
		Domain:   Domain,
		Version:  1,
		Title:    "Garden Sensor",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "garden-sensor"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}

	waitState(t, env1.hass, "sensor.garden_sensor_soil_moisture", "42.0")
	waitState(t, env1.hass, "switch.garden_sensor_pump", "on")

	// Device requests clean disconnect (going to deep sleep) and listener stops so it stays sleeping.
	_ = fn.ln.Close()
	fn.sendToLatest(&pb.DisconnectRequest{})
	fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.DisconnectResponse); return ok })

	// Wait for onDisconnect to update availability and persist deep-sleep states.
	deadline := time.Now().Add(2 * time.Second)
	saved := false
	for time.Now().Before(deadline) {
		rd := env1.esp.RuntimeData(entry.EntryID)
		if rd != nil {
			rd.mu.RLock()
			ed, av := rd.ExpectedDisconnect, rd.Available
			rd.mu.RUnlock()
			if ed && !av {
				if snap, err := rd.Store.Load(); err == nil && snap != nil && snap.ExpectedDisconnect && len(snap.States) >= 2 {
					saved = true
					break
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !saved {
		t.Fatal("timed out waiting for deep-sleep disconnect and store save")
	}

	if st := env1.hass.States.Get("sensor.garden_sensor_soil_moisture"); st == nil || st.State != "42.0" {
		t.Fatalf("expected deep-sleep sensor to keep state 42.0 while sleeping, got %+v", st)
	}
	if st := env1.hass.States.Get("switch.garden_sensor_pump"); st == nil || st.State != "on" {
		t.Fatalf("expected deep-sleep switch to keep state on while sleeping, got %+v", st)
	}

	_, _ = env1.entries.Unload(context.Background(), entry.EntryID)
	env1.hass.Stop(context.Background())

	// Boot a fresh env on the same ConfigDir with device offline -> restored cached states!
	env2 := newPlatformTestEnv(t, dir)
	env2.entries.SetupDomain(context.Background(), Domain)
	t.Cleanup(func() { _, _ = env2.entries.Unload(context.Background(), entryID) })

	waitState(t, env2.hass, "sensor.garden_sensor_soil_moisture", "42.0")
	waitState(t, env2.hass, "switch.garden_sensor_pump", "on")
}

func TestSubDevicesAndEntityMetadata(t *testing.T) {
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:03"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:         "hub-node",
		FriendlyName: "Hub Node",
		MacAddress:   mac,
		Devices: []*pb.DeviceInfo{
			{DeviceId: 10, Name: "Via Sensor Box", Relation: pb.DeviceRelation_DEVICE_RELATION_VIA},
			{DeviceId: 20, Name: "Child Relay", Relation: pb.DeviceRelation_DEVICE_RELATION_CHILD},
		},
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesSensorResponse{
			ObjectId:       "main_temp",
			Key:            1,
			Name:           "Main Temp",
			EntityCategory: pb.EntityCategory_ENTITY_CATEGORY_DIAGNOSTIC,
		},
		&pb.ListEntitiesSensorResponse{
			ObjectId: "via_hum",
			Key:      2,
			Name:     "Humidity",
			DeviceId: 10,
		},
		&pb.ListEntitiesSwitchResponse{
			ObjectId: "child_sw",
			Key:      3,
			Name:     "Outlet",
			DeviceId: 20,
		},
		&pb.ListEntitiesSensorResponse{
			ObjectId:          "hidden_dbg",
			Key:               4,
			Name:              "Hidden Debug",
			DisabledByDefault: true,
		},
		// Config category binary_sensor should fail to add without breaking others.
		&pb.ListEntitiesBinarySensorResponse{
			ObjectId:       "bad_bin",
			Key:            5,
			Name:           "Bad Binary",
			EntityCategory: pb.EntityCategory_ENTITY_CATEGORY_CONFIG,
		},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Hub Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "hub-node"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })

	waitState(t, env.hass, "sensor.hub_node_main_temp", "unknown")
	waitState(t, env.hass, "sensor.via_sensor_box_humidity", "unknown")
	waitState(t, env.hass, "switch.hub_node_child_relay_outlet", "unknown")

	entMain := env.reg.Entities.Get("sensor.hub_node_main_temp")
	if entMain == nil || entMain.EntityCategory == nil || *entMain.EntityCategory != "diagnostic" {
		t.Fatalf("expected diagnostic entity category on main_temp, got %+v", entMain)
	}

	viaDev := env.reg.Devices.GetDeviceByIdentifier([2]string{Domain, mac + "_10"}, entry.EntryID)
	entVia := env.reg.Entities.Get("sensor.via_sensor_box_humidity")
	if viaDev == nil || entVia == nil || entVia.DeviceID == nil || *entVia.DeviceID != viaDev.ID {
		t.Fatalf("expected via entity linked to via device %+v, got %+v", viaDev, entVia)
	}

	childDev := env.reg.Devices.GetChildDeviceByIdentifier([2]string{Domain, mac + "_20"}, entry.EntryID)
	entChild := env.reg.Entities.Get("switch.hub_node_child_relay_outlet")
	if childDev == nil || entChild == nil || entChild.DeviceID == nil || *entChild.DeviceID != childDev.ID {
		t.Fatalf("expected child entity linked to child device %+v, got %+v", childDev, entChild)
	}

	hiddenUID := BuildDeviceUniqueID(mac, fn.entities[3])
	hiddenID := env.reg.Entities.GetEntityID("sensor", Domain, hiddenUID)
	hiddenEnt := env.reg.Entities.Get(hiddenID)
	if hiddenEnt == nil || hiddenEnt.DisabledBy == nil || *hiddenEnt.DisabledBy != registry.EntityDisabledIntegration {
		t.Fatalf("expected disabled_by=integration for disabled_by_default entity, got %+v", hiddenEnt)
	}

	if st := env.hass.States.Get("binary_sensor.hub_node_bad_binary"); st != nil {
		t.Fatalf("expected config-category binary_sensor not to have state, got %+v", st)
	}
}

func TestReconnectEntityRemovalRekeyRenameAndMove(t *testing.T) {
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:04"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:         "dyn-node",
		FriendlyName: "Dyn Node",
		MacAddress:   mac,
		Devices: []*pb.DeviceInfo{
			{DeviceId: 5, Name: "Sub Box", Relation: pb.DeviceRelation_DEVICE_RELATION_VIA},
		},
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesSensorResponse{ObjectId: "to_remove", Key: 1, Name: "To Remove"},
		&pb.ListEntitiesSensorResponse{ObjectId: "old_obj", Key: 2, Name: "Renamed Sensor"},
		&pb.ListEntitiesSensorResponse{ObjectId: "rekeyed", Key: 3, Name: "Rekeyed"},
		&pb.ListEntitiesSensorResponse{ObjectId: "mover", Key: 4, Name: "Mover"},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Dyn Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "dyn-node"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })

	waitState(t, env.hass, "sensor.dyn_node_to_remove", "unknown")
	waitState(t, env.hass, "sensor.dyn_node_renamed_sensor", "unknown")
	waitState(t, env.hass, "sensor.dyn_node_rekeyed", "unknown")
	waitState(t, env.hass, "sensor.dyn_node_mover", "unknown")

	// Prepare updated firmware entity list on reconnect:
	// - to_remove is gone
	// - old_obj renamed to new_obj at same key=2
	// - rekeyed kept same object_id, key changed 3 -> 33
	// - mover moved from device_id=0 -> device_id=5
	fn.mu.Lock()
	fn.entities = []proto.Message{
		&pb.ListEntitiesSensorResponse{ObjectId: "new_obj", Key: 2, Name: "Renamed Sensor"},
		&pb.ListEntitiesSensorResponse{ObjectId: "rekeyed", Key: 33, Name: "Rekeyed"},
		&pb.ListEntitiesSensorResponse{ObjectId: "mover", Key: 4, Name: "Mover", DeviceId: 5},
	}
	fn.initialStates = []proto.Message{
		&pb.SensorStateResponse{Key: 33, State: 99},
		&pb.SensorStateResponse{Key: 4, DeviceId: 5, State: 77},
	}
	fn.conns[len(fn.conns)-1].Close()
	fn.mu.Unlock()

	waitState(t, env.hass, "sensor.dyn_node_rekeyed", "99.0")
	waitState(t, env.hass, "sensor.dyn_node_mover", "77.0")

	if env.hass.States.Get("sensor.dyn_node_to_remove") != nil {
		t.Fatal("expected removed entity state to be gone")
	}
	if renamed := env.reg.Entities.Get("sensor.dyn_node_renamed_sensor"); renamed == nil ||
		renamed.UniqueID != BuildDeviceUniqueID(mac, &pb.ListEntitiesSensorResponse{ObjectId: "new_obj", Name: "Renamed Sensor"}) {
		t.Fatalf("expected migrated unique_id for renamed sensor, got %+v", renamed)
	}
	subDev := env.reg.Devices.GetDeviceByIdentifier([2]string{Domain, mac + "_5"}, entry.EntryID)
	moverEnt := env.reg.Entities.Get("sensor.dyn_node_mover")
	if subDev == nil || moverEnt == nil || moverEnt.DeviceID == nil || *moverEnt.DeviceID != subDev.ID {
		t.Fatalf("expected moved entity attached to sub-device %+v, got %+v", subDev, moverEnt)
	}
}
