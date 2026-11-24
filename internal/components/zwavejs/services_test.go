package zwavejs

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/lock"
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

type stage8fTestEnv struct {
	hass    *core.Hass
	reg     *registry.Registries
	mgr     *entity.Manager
	entries *configentries.Manager
	z       *ZWaveJS
	fs      *fakeZWaveServer
	entryID string
	node2ID string
	node3ID string
}

func setupStage8fTestEnv(t *testing.T, extraOpts func(*Options)) *stage8fTestEnv {
	t.Helper()
	tDir := t.TempDir()
	h := core.New(core.Options{ConfigDir: tDir})
	t.Cleanup(func() { h.Stop(context.Background()) })

	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	mgr := entity.NewManager(h, reg, entity.Options{})
	comps := map[string]*entity.Component{
		"sensor": sensor.Setup(mgr),
		"switch": switchent.Setup(mgr),
		"lock":   lock.Setup(mgr),
	}
	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   mgr,
		Component: func(domain string) *entity.Component {
			return comps[domain]
		},
	})
	if err := entries.Load(); err != nil {
		t.Fatalf("entries.Load: %v", err)
	}

	min0, max255 := 0.0, 255.0
	valSize1 := 1
	isRouting := true
	state := client.ServerState{
		Driver: client.DriverData{LogConfig: client.LogConfig{Enabled: false}},
		Controller: client.ControllerState{
			HomeID:           0xdeadbeef,
			OwnNodeID:        1,
			SDKVersion:       "7.18.3",
			SerialAPIVersion: "7.18",
			Status:           client.ControllerStatusReady,
		},
		Nodes: []client.NodeState{
			{
				NodeID: 1,
				Status: client.NodeStatusAlive,
				Ready:  true,
				Name:   "Controller",
			},
			{
				NodeID:            2,
				Status:            client.NodeStatusAlive,
				Ready:             true,
				Name:              "Front Lock & Switch",
				IsRouting:         &isRouting,
				IsSecure:          client.FlexBool{Bool: true, IsSet: true},
				DeviceDatabaseURL: "https://devices.zwave-js.io/node2",
				DeviceConfig: &client.DeviceConfig{
					Manufacturer: "TestCorp",
					Label:        "LOCK-1",
					Description:  "Smart Lock",
					Metadata: &client.DeviceConfigMetadata{
						Inclusion: "Press include",
						Exclusion: "Press exclude",
						Reset:     "Hold 10s",
						Manual:    "https://example.com/manual.pdf",
					},
				},
				Endpoints: []client.EndpointState{
					{
						NodeID: 2,
						Index:  0,
						CommandClasses: []client.CommandClassInfo{
							{ID: client.CCSwitchBinary, Name: "Binary Switch", Version: 1},
							{ID: client.CCDoorLock, Name: "Door Lock", Version: 2},
							{ID: client.CCUserCode, Name: "User Code", Version: 1},
							{ID: client.CCMeter, Name: "Meter", Version: 3},
							{ID: client.CCConfiguration, Name: "Configuration", Version: 1},
							{ID: client.CCNotification, Name: "Notification", Version: 3},
							{ID: client.CCCentralScene, Name: "Central Scene", Version: 3},
							{ID: client.CCFirmwareUpdateMD, Name: "Firmware Update Meta Data", Version: 5},
						},
					},
				},
				Values: []client.ValueState{
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("currentValue"),
						PropertyName:     "currentValue",
						Value:            false,
						Metadata:         client.ValueMetadata{Type: "boolean", Readable: true, Writeable: false, Label: "Current value"},
					},
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("targetValue"),
						PropertyName:     "targetValue",
						Value:            false,
						Metadata:         client.ValueMetadata{Type: "boolean", Readable: true, Writeable: true, Label: "Target value"},
					},
					{
						CommandClass:     client.CCDoorLock,
						CommandClassName: "Door Lock",
						Endpoint:         0,
						Property:         client.StringKey("currentMode"),
						PropertyName:     "currentMode",
						Value:            255,
						Metadata:         client.ValueMetadata{Type: "number", Readable: true, Label: "Current lock mode"},
					},
					{
						CommandClass:     client.CCDoorLock,
						CommandClassName: "Door Lock",
						Endpoint:         0,
						Property:         client.StringKey("targetMode"),
						PropertyName:     "targetMode",
						Value:            255,
						Metadata:         client.ValueMetadata{Type: "number", Readable: true, Writeable: true, Label: "Target lock mode"},
					},
					{
						CommandClass:     client.CCUserCode,
						CommandClassName: "User Code",
						Endpoint:         0,
						Property:         client.StringKey("userCode"),
						PropertyName:     "userCode",
						PropertyKey:      new(client.IntKey(1)),
						Value:            "1234",
						Metadata:         client.ValueMetadata{Type: "string", Readable: true, Writeable: true, Label: "User Code (1)"},
					},
					{
						CommandClass:     client.CCUserCode,
						CommandClassName: "User Code",
						Endpoint:         0,
						Property:         client.StringKey("userIdStatus"),
						PropertyName:     "userIdStatus",
						PropertyKey:      new(client.IntKey(1)),
						Value:            1,
						Metadata:         client.ValueMetadata{Type: "number", Readable: true, Writeable: true, Label: "User ID status (1)"},
					},
					{
						CommandClass:     client.CCMeter,
						CommandClassName: "Meter",
						Endpoint:         0,
						Property:         client.StringKey("value"),
						PropertyName:     "value",
						PropertyKey:      new(client.IntKey(65537)),
						Value:            12.5,
						Metadata: client.ValueMetadata{
							Type:       "number",
							Readable:   true,
							Unit:       "kWh",
							Label:      "Electric Consumed",
							CCSpecific: map[string]any{"meterType": float64(1), "scale": float64(0)},
						},
					},
					{
						CommandClass:     client.CCConfiguration,
						CommandClassName: "Configuration",
						Endpoint:         0,
						Property:         client.IntKey(1),
						PropertyName:     "LED Mode",
						Value:            1,
						Metadata: client.ValueMetadata{
							Type:      "number",
							Readable:  true,
							Writeable: true,
							Min:       &min0,
							Max:       &max255,
							Label:     "LED Mode",
							States:    map[string]string{"0": "Off", "1": "On"},
						},
					},
					{
						CommandClass:     client.CCConfiguration,
						CommandClassName: "Configuration",
						Endpoint:         0,
						Property:         client.IntKey(2),
						PropertyName:     "Partial Param",
						PropertyKey:      new(client.IntKey(0x0F)),
						Value:            3,
						Metadata: client.ValueMetadata{
							Type:      "number",
							Readable:  true,
							Writeable: true,
							Min:       &min0,
							Max:       &max255,
							ValueSize: &valSize1,
							Label:     "Lower Nibble",
						},
					},
					{
						CommandClass:     client.CCConfiguration,
						CommandClassName: "Configuration",
						Endpoint:         0,
						Property:         client.IntKey(2),
						PropertyName:     "Partial Param",
						PropertyKey:      new(client.IntKey(0xF0)),
						Value:            2,
						Metadata: client.ValueMetadata{
							Type:      "number",
							Readable:  true,
							Writeable: true,
							Min:       &min0,
							Max:       &max255,
							ValueSize: &valSize1,
							Label:     "Upper Nibble",
						},
					},
					{
						CommandClass:     client.CCCentralScene,
						CommandClassName: "Central Scene",
						Endpoint:         0,
						Property:         client.StringKey("scene"),
						PropertyName:     "scene",
						PropertyKey:      new(client.StringKey("001")),
						Value:            nil,
						Metadata:         client.ValueMetadata{Type: "number", Readable: true, Label: "Scene 001", States: map[string]string{"0": "KeyPressed"}},
					},
				},
			},
			{
				NodeID: 3,
				Status: client.NodeStatusAlive,
				Ready:  true,
				Name:   "Second Switch",
				Endpoints: []client.EndpointState{
					{NodeID: 3, Index: 0, CommandClasses: []client.CommandClassInfo{{ID: client.CCSwitchBinary, Name: "Binary Switch", Version: 1}}},
				},
				Values: []client.ValueState{
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("currentValue"),
						PropertyName:     "currentValue",
						Value:            false,
						Metadata:         client.ValueMetadata{Type: "boolean", Readable: true, Label: "Current value"},
					},
					{
						CommandClass:     client.CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Endpoint:         0,
						Property:         client.StringKey("targetValue"),
						PropertyName:     "targetValue",
						Value:            false,
						Metadata:         client.ValueMetadata{Type: "boolean", Readable: true, Writeable: true, Label: "Target value"},
					},
				},
			},
		},
	}

	fs := startFakeZWaveServer(t, state)
	opts := Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
		Entities:      mgr,
		GetServerVersion: func(_ context.Context, _ string) (*client.VersionInfo, error) {
			return &client.VersionInfo{
				DriverVersion:    "12.0.0",
				ServerVersion:    "1.34.0",
				HomeID:           0xdeadbeef,
				MinSchemaVersion: 0,
				MaxSchemaVersion: 40,
			}, nil
		},
	}
	if extraOpts != nil {
		extraOpts(&opts)
	}
	z := Register(opts)

	res, err := entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Flows.Init: %v", err)
	}
	res, err = entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfURL, fs.wsURL()))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Flows.Configure: res=%v err=%v", res, err)
	}
	entry := entries.Entries(Domain, false, false)[0]
	t.Cleanup(func() {
		_, _ = entries.Unload(context.Background(), entry.EntryID)
	})

	// Wait for node 2 device & entities to be registered.
	var node2Dev, node3Dev *registry.DeviceEntry
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ident2 := GetDeviceIdentifier(0xdeadbeef, 2)
		ident3 := GetDeviceIdentifier(0xdeadbeef, 3)
		node2Dev = reg.Devices.GetDeviceByIdentifier([2]string{ident2[0], ident2[1]}, entry.EntryID)
		node3Dev = reg.Devices.GetDeviceByIdentifier([2]string{ident3[0], ident3[1]}, entry.EntryID)
		if node2Dev != nil && node3Dev != nil && len(reg.Entities.ForDevice(node2Dev.ID, false)) >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if node2Dev == nil || node3Dev == nil {
		t.Fatalf("devices not registered in time")
	}

	return &stage8fTestEnv{
		hass:    h,
		reg:     reg,
		mgr:     mgr,
		entries: entries,
		z:       z,
		fs:      fs,
		entryID: entry.EntryID,
		node2ID: node2Dev.ID,
		node3ID: node3Dev.ID,
	}
}

func (e *stage8fTestEnv) findEntity(t *testing.T, devID, prefix string) string {
	t.Helper()
	for _, ent := range e.reg.Entities.ForDevice(devID, false) {
		if len(ent.EntityID) >= len(prefix) && ent.EntityID[:len(prefix)] == prefix {
			return ent.EntityID
		}
	}
	t.Fatalf("no entity with prefix %q for device %s", prefix, devID)
	return ""
}

func TestServicesEndToEnd(t *testing.T) {
	env := setupStage8fTestEnv(t, nil)
	ctx := context.Background()
	call := func(svc string, data *pyval.Dict, returnResp bool) (*pyval.Dict, error) {
		return env.hass.Services.Call(ctx, Domain, svc, data, core.CallOptions{
			Blocking:       true,
			ReturnResponse: returnResp,
		})
	}

	lockEnt := env.findEntity(t, env.node2ID, "lock.")
	switchEnt := env.findEntity(t, env.node2ID, "switch.")
	meterEnt := ""
	for _, ent := range env.reg.Entities.ForDevice(env.node2ID, false) {
		if s, ok := env.mgr.Entity(ent.EntityID).(*zwaveSensor); ok && s.isMeter {
			meterEnt = ent.EntityID
			break
		}
	}
	if meterEnt == "" {
		t.Fatalf("meter sensor entity not found")
	}

	// 1. set_config_parameter (normal by label/int + raw)
	if _, err := call(serviceSetConfigParameter, pyval.DictOf(
		"device_id", env.node2ID,
		"parameter", int64(1),
		"value", "Off",
	), false); err != nil {
		t.Fatalf("set_config_parameter: %v", err)
	}
	cmd := env.fs.waitCmd("node.set_value")
	if cmd.Raw["value"] != float64(0) {
		t.Fatalf("set_config_parameter value = %v, want 0", cmd.Raw["value"])
	}

	if _, err := call(serviceSetConfigParameter, pyval.DictOf(
		"device_id", env.node2ID,
		"parameter", int64(5),
		"value", int64(42),
		"value_size", int64(1),
		"value_format", int64(0),
	), false); err != nil {
		t.Fatalf("set_config_parameter raw: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	if cmd.Raw["methodName"] != "set" {
		t.Fatalf("raw config method = %v, want set", cmd.Raw["methodName"])
	}

	// 2. bulk_set_partial_config_parameters
	if _, err := call(serviceBulkSetPartialConfigParameters, pyval.DictOf(
		"device_id", env.node2ID,
		"parameter", int64(2),
		"value", pyval.DictOf("0x0F", int64(5)),
	), false); err != nil {
		t.Fatalf("bulk_set_partial_config_parameters: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	args := cmd.Raw["args"].([]any)
	firstArg := args[0].(map[string]any)
	// Upper nibble was 2 (0x20), lower nibble overridden to 5 -> 0x25 = 37
	if firstArg["value"] != float64(0x25) {
		t.Fatalf("bulk partial value = %v, want %d", firstArg["value"], 0x25)
	}

	// 3. set_value
	if _, err := call(serviceSetValue, pyval.DictOf(
		"device_id", env.node2ID,
		"command_class", int64(client.CCSwitchBinary),
		"property", "targetValue",
		"value", true,
	), false); err != nil {
		t.Fatalf("set_value: %v", err)
	}
	cmd = env.fs.waitCmd("node.set_value")
	if cmd.Raw["value"] != true {
		t.Fatalf("set_value value = %v, want true", cmd.Raw["value"])
	}

	// 4. multicast_set_value (multi-node + broadcast)
	if _, err := call(serviceMulticastSetValue, pyval.DictOf(
		"device_id", pyval.NewList(env.node2ID, env.node3ID),
		"command_class", int64(client.CCSwitchBinary),
		"property", "targetValue",
		"value", true,
	), false); err != nil {
		t.Fatalf("multicast_set_value: %v", err)
	}
	cmd = env.fs.waitCmd("multicast_group.set_value")
	if len(cmd.Raw["nodeIDs"].([]any)) != 2 {
		t.Fatalf("multicast nodeIDs = %v, want 2 nodes", cmd.Raw["nodeIDs"])
	}

	if _, err := call(serviceMulticastSetValue, pyval.DictOf(
		"broadcast", true,
		"command_class", int64(client.CCSwitchBinary),
		"property", "targetValue",
		"value", false,
	), false); err != nil {
		t.Fatalf("multicast_set_value broadcast: %v", err)
	}
	env.fs.waitCmd("broadcast_node.set_value")

	// 5. refresh_value
	if _, err := call(serviceRefreshValue, pyval.DictOf(
		"entity_id", switchEnt,
	), false); err != nil {
		t.Fatalf("refresh_value: %v", err)
	}
	env.fs.waitCmd("node.poll_value")

	// 6. ping
	if _, err := call(servicePing, pyval.DictOf("device_id", env.node2ID), false); err != nil {
		t.Fatalf("ping: %v", err)
	}
	env.fs.waitCmd("node.ping")

	// 7. reset_meter
	if _, err := call(serviceResetMeter, pyval.DictOf(
		"entity_id", meterEnt,
		"meter_type", int64(1),
		"value", int64(0),
	), false); err != nil {
		t.Fatalf("reset_meter: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	if cmd.Raw["methodName"] != "reset" {
		t.Fatalf("reset_meter method = %v, want reset", cmd.Raw["methodName"])
	}

	// 8. invoke_cc_api
	if _, err := call(serviceInvokeCCAPI, pyval.DictOf(
		"device_id", env.node2ID,
		"command_class", int64(client.CCSwitchBinary),
		"method_name", "get",
		"parameters", pyval.NewList(),
	), false); err != nil {
		t.Fatalf("invoke_cc_api: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	if cmd.Raw["methodName"] != "get" {
		t.Fatalf("invoke_cc_api method = %v, want get", cmd.Raw["methodName"])
	}

	// 9. refresh_notifications
	if _, err := call(serviceRefreshNotifications, pyval.DictOf(
		"device_id", env.node2ID,
		"notification_type", int64(6),
		"notification_event", int64(1),
	), false); err != nil {
		t.Fatalf("refresh_notifications: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	if cmd.Raw["commandClass"] != float64(client.CCNotification) {
		t.Fatalf("refresh_notifications cc = %v, want %d", cmd.Raw["commandClass"], client.CCNotification)
	}

	// 10-13. Lock services: set_lock_usercode, get_lock_usercode, clear_lock_usercode, set_lock_configuration
	if _, err := call(serviceSetLockUsercode, pyval.DictOf(
		"entity_id", lockEnt,
		"code_slot", int64(1),
		"usercode", "5678",
	), false); err != nil {
		t.Fatalf("set_lock_usercode: %v", err)
	}
	env.fs.waitCmd("node.set_value")

	resp, err := call(serviceGetLockUsercode, pyval.DictOf(
		"entity_id", lockEnt,
		"code_slot", int64(1),
	), true)
	if err != nil {
		t.Fatalf("get_lock_usercode: %v", err)
	}
	lockRespRaw, ok := resp.GetStr(lockEnt)
	if !ok {
		t.Fatalf("get_lock_usercode missing %s in response: %v", lockEnt, resp)
	}
	slot1Raw, ok := lockRespRaw.(*pyval.Dict).GetStr("1")
	if !ok {
		t.Fatalf("get_lock_usercode missing slot 1")
	}
	if uc, _ := slot1Raw.(*pyval.Dict).GetStr("usercode"); uc != "1234" {
		t.Fatalf("slot 1 usercode = %v, want 1234", uc)
	}

	if _, err := call(serviceClearLockUsercode, pyval.DictOf(
		"entity_id", lockEnt,
		"code_slot", int64(1),
	), false); err != nil {
		t.Fatalf("clear_lock_usercode: %v", err)
	}
	env.fs.waitCmd("node.set_value")

	if _, err := call(serviceSetLockConfiguration, pyval.DictOf(
		"entity_id", lockEnt,
		"operation_type", "TIMED",
		"lock_timeout", int64(30),
		"twist_assist", true,
	), false); err != nil {
		t.Fatalf("set_lock_configuration: %v", err)
	}
	cmd = env.fs.waitCmd("endpoint.invoke_cc_api")
	if cmd.Raw["methodName"] != "setConfiguration" {
		t.Fatalf("set_lock_configuration method = %v, want setConfiguration", cmd.Raw["methodName"])
	}
}
