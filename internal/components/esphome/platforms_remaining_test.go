package esphome

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/date"
	"github.com/gonzalop/hago/internal/components/datetime"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/siren"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

func TestRemainingPlatformsDateTimeEventUpdateAlarmSiren(t *testing.T) {
	t.Parallel()
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:60"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "remnode",
		FriendlyName:   "Rem Node",
		MacAddress:     mac,
		Model:          "ESP32",
		EsphomeVersion: "2025.11.5",
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesDateResponse{Key: 1, ObjectId: "wake_date", Name: "Wake Date"},
		&pb.ListEntitiesTimeResponse{Key: 2, ObjectId: "wake_time", Name: "Wake Time"},
		&pb.ListEntitiesDateTimeResponse{Key: 3, ObjectId: "wake_dt", Name: "Wake DateTime"},
		&pb.ListEntitiesEventResponse{
			Key:         4,
			ObjectId:    "door_button",
			Name:        "Door Button",
			DeviceClass: "button",
			EventTypes:  []string{"single", "double"},
		},
		&pb.ListEntitiesUpdateResponse{
			Key:         5,
			ObjectId:    "fw",
			Name:        "Firmware",
			DeviceClass: "firmware",
		},
		&pb.ListEntitiesAlarmControlPanelResponse{
			Key:               6,
			ObjectId:          "panel",
			Name:              "Panel",
			SupportedFeatures: 1 | 2 | 4 | 8 | 16 | 32,
			RequiresCode:      true,
			RequiresCodeToArm: true,
		},
		&pb.ListEntitiesSirenResponse{
			Key:              7,
			ObjectId:         "chime",
			Name:             "Chime",
			Tones:            []string{"chirp", "alarm"},
			SupportsVolume:   true,
			SupportsDuration: true,
		},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Rem Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "remnode"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })
	fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.SubscribeStatesRequest); return ok })

	// Wait for all 7 entities to register with initial unknown states.
	waitState(t, env.hass, "date.rem_node_wake_date", core.StateUnknown)
	waitState(t, env.hass, "time.rem_node_wake_time", core.StateUnknown)
	waitState(t, env.hass, "datetime.rem_node_wake_datetime", core.StateUnknown)
	evInit := waitState(t, env.hass, "event.rem_node_door_button", core.StateUnknown)
	if v, _ := evInit.Attributes.GetStr(entity.AttrDeviceClass); pyval.Str(v) != "button" {
		t.Fatalf("event device_class = %v, want button", evInit.Attributes)
	}
	waitState(t, env.hass, "update.rem_node_firmware", core.StateUnknown)
	waitState(t, env.hass, "alarm_control_panel.rem_node_panel", core.StateUnknown)
	waitState(t, env.hass, "siren.rem_node_chime", core.StateUnknown)

	// Date: push state then missing_state, then set_value command.
	fn.sendToLatest(&pb.DateStateResponse{Key: 1, Year: 2026, Month: 11, Day: 23})
	waitState(t, env.hass, "date.rem_node_wake_date", "2026-11-23")
	fn.sendToLatest(&pb.DateStateResponse{Key: 1, MissingState: true})
	waitState(t, env.hass, "date.rem_node_wake_date", core.StateUnknown)

	if _, err := env.hass.Services.Call(context.Background(), date.Domain, "set_value", pyval.DictOf(
		"entity_id", "date.rem_node_wake_date",
		date.AttrDate, "2027-01-15",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("date.set_value: %v", err)
	}
	dateCmd := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.DateCommandRequest)
		return ok
	}).(*pb.DateCommandRequest)
	if dateCmd.Year != 2027 || dateCmd.Month != 1 || dateCmd.Day != 15 {
		t.Fatalf("DateCommandRequest = %+v", dateCmd)
	}

	// Time: push state and set_value.
	fn.sendToLatest(&pb.TimeStateResponse{Key: 2, Hour: 8, Minute: 30, Second: 5})
	waitState(t, env.hass, "time.rem_node_wake_time", "08:30:05")
	fn.sendToLatest(&pb.TimeStateResponse{Key: 2, MissingState: true})
	waitState(t, env.hass, "time.rem_node_wake_time", core.StateUnknown)

	if _, err := env.hass.Services.Call(context.Background(), timecomp.Domain, "set_value", pyval.DictOf(
		"entity_id", "time.rem_node_wake_time",
		timecomp.AttrTime, "21:45:10",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("time.set_value: %v", err)
	}
	timeCmd := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.TimeCommandRequest)
		return ok
	}).(*pb.TimeCommandRequest)
	if timeCmd.Hour != 21 || timeCmd.Minute != 45 || timeCmd.Second != 10 {
		t.Fatalf("TimeCommandRequest = %+v", timeCmd)
	}

	// DateTime: push state and set_value.
	wantTS := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC).Unix()
	fn.sendToLatest(&pb.DateTimeStateResponse{Key: 3, EpochSeconds: uint32(wantTS)})
	waitState(t, env.hass, "datetime.rem_node_wake_datetime", "2026-06-01T12:00:00+00:00")
	fn.sendToLatest(&pb.DateTimeStateResponse{Key: 3, MissingState: true})
	waitState(t, env.hass, "datetime.rem_node_wake_datetime", core.StateUnknown)

	if _, err := env.hass.Services.Call(context.Background(), datetime.Domain, "set_value", pyval.DictOf(
		"entity_id", "datetime.rem_node_wake_datetime",
		datetime.AttrDatetime, "2026-07-04T09:15:30Z",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("datetime.set_value: %v", err)
	}
	dtCmd := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.DateTimeCommandRequest)
		return ok
	}).(*pb.DateTimeCommandRequest)
	wantCmdTS := uint32(time.Date(2026, 7, 4, 9, 15, 30, 0, time.UTC).Unix())
	if dtCmd.EpochSeconds != wantCmdTS {
		t.Fatalf("DateTimeCommandRequest = %+v, want epoch %d", dtCmd, wantCmdTS)
	}

	// Event: triggers even on repeated identical EventResponse payloads (no dedup).
	fn.sendToLatest(&pb.EventResponse{Key: 4, EventType: "single"})
	evSt1 := waitStateAny(t, env.hass, "event.rem_node_door_button")
	deadline := time.Now().Add(3 * time.Second)
	for (evSt1.State == core.StateUnknown || evSt1.Attributes == nil) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		evSt1 = env.hass.States.Get("event.rem_node_door_button")
	}
	if v, _ := evSt1.Attributes.GetStr(event.AttrEventType); pyval.Str(v) != "single" {
		t.Fatalf("event state 1 = %#v, want event_type=single", evSt1)
	}
	firstTS := evSt1.State

	time.Sleep(5 * time.Millisecond)
	fn.sendToLatest(&pb.EventResponse{Key: 4, EventType: "single"})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur := env.hass.States.Get("event.rem_node_door_button")
		if cur != nil && cur.State != firstTS && cur.State != core.StateUnknown {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	evSt2 := env.hass.States.Get("event.rem_node_door_button")
	if evSt2 == nil || evSt2.State == firstTS {
		t.Fatalf("repeat identical event did not re-trigger: first=%q second=%v", firstTS, evSt2)
	}

	// Update: "_build" suffix stripped so equal base versions report "off", newer reports "on".
	fn.sendToLatest(&pb.UpdateStateResponse{
		Key:            5,
		CurrentVersion: "2025.11.5_c51f7548",
		LatestVersion:  "2025.11.5_deadbeef",
	})
	waitState(t, env.hass, "update.rem_node_firmware", entity.StateOff)

	fn.sendToLatest(&pb.UpdateStateResponse{
		Key:            5,
		CurrentVersion: "2025.11.5_c51f7548",
		LatestVersion:  "2025.12.0_abcd1234",
		Title:          "ESPHome Node",
		ReleaseSummary: "Bug fixes",
		ReleaseUrl:     "https://example.com/rel",
	})
	updSt := waitState(t, env.hass, "update.rem_node_firmware", entity.StateOn)
	if v, _ := updSt.Attributes.GetStr(update.AttrTitle); pyval.Str(v) != "ESPHome Node" {
		t.Fatalf("title = %v", updSt.Attributes)
	}
	if _, err := env.hass.Services.Call(context.Background(), update.Domain, update.ServiceInstall, pyval.DictOf(
		"entity_id", "update.rem_node_firmware",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("update.install: %v", err)
	}
	updCmd := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.UpdateCommandRequest)
		return ok
	}).(*pb.UpdateCommandRequest)
	if updCmd.Command != pb.UpdateCommand_UPDATE_COMMAND_UPDATE {
		t.Fatalf("UpdateCommand = %v, want UPDATE", updCmd.Command)
	}
	fn.sendToLatest(&pb.UpdateStateResponse{
		Key:            5,
		CurrentVersion: "2025.11.5_c51f7548",
		LatestVersion:  "2025.12.0_abcd1234",
		InProgress:     true,
		HasProgress:    true,
		Progress:       42,
		Title:          "ESPHome Node",
		ReleaseSummary: "Bug fixes",
		ReleaseUrl:     "https://example.com/rel",
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := env.hass.States.Get("update.rem_node_firmware")
		if st != nil {
			if pct, _ := st.Attributes.GetStr(update.AttrUpdatePercentage); pct == int64(42) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	updProg := env.hass.States.Get("update.rem_node_firmware")
	if pct, _ := updProg.Attributes.GetStr(update.AttrUpdatePercentage); pct != int64(42) {
		t.Fatalf("update_percentage = %#v, want 42", pct)
	}
	// Trigger explicit check update via Updater interface.
	ent := env.entMgr.Entity("update.rem_node_firmware")
	if updater, ok := ent.(entity.Updater); !ok {
		t.Fatalf("esphomeUpdate does not implement entity.Updater")
	} else if err := updater.Update(context.Background()); err != nil {
		t.Fatalf("updater.Update: %v", err)
	}
	checkCmd := fn.waitForMsg(t, func(m proto.Message) bool {
		req, ok := m.(*pb.UpdateCommandRequest)
		return ok && req.Command == pb.UpdateCommand_UPDATE_COMMAND_CHECK
	}).(*pb.UpdateCommandRequest)
	if checkCmd.Key != 5 {
		t.Fatalf("checkCmd = %+v", checkCmd)
	}

	// Alarm Control Panel: states + all 7 commands.
	fn.sendToLatest(&pb.AlarmControlPanelStateResponse{Key: 6, State: pb.AlarmControlPanelState_ALARM_STATE_DISARMED})
	alarmSt := waitState(t, env.hass, "alarm_control_panel.rem_node_panel", alarmcontrolpanel.StateDisarmed)
	if v, _ := alarmSt.Attributes.GetStr(alarmcontrolpanel.AttrCodeFormat); pyval.Str(v) != alarmcontrolpanel.CodeFormatNumber {
		t.Fatalf("code_format = %v, want number", alarmSt.Attributes)
	}
	if car, _ := alarmSt.Attributes.GetStr(alarmcontrolpanel.AttrCodeArmRequired); car != true {
		t.Fatalf("code_arm_required = %#v, want true", car)
	}
	fn.sendToLatest(&pb.AlarmControlPanelStateResponse{Key: 6, State: pb.AlarmControlPanelState_ALARM_STATE_ARMED_AWAY})
	waitState(t, env.hass, "alarm_control_panel.rem_node_panel", alarmcontrolpanel.StateArmedAway)

	alarmServices := []struct {
		svc string
		cmd pb.AlarmControlPanelStateCommand
	}{
		{alarmcontrolpanel.ServiceAlarmArmHome, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_HOME},
		{alarmcontrolpanel.ServiceAlarmArmAway, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_AWAY},
		{alarmcontrolpanel.ServiceAlarmArmNight, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_NIGHT},
		{alarmcontrolpanel.ServiceAlarmArmVacation, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_VACATION},
		{alarmcontrolpanel.ServiceAlarmArmCustomBypass, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_CUSTOM_BYPASS},
		{alarmcontrolpanel.ServiceAlarmTrigger, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_TRIGGER},
		{alarmcontrolpanel.ServiceAlarmDisarm, pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_DISARM},
	}
	for _, tc := range alarmServices {
		if _, err := env.hass.Services.Call(context.Background(), alarmcontrolpanel.Domain, tc.svc, pyval.DictOf(
			"entity_id", "alarm_control_panel.rem_node_panel",
			alarmcontrolpanel.AttrCode, "1234",
		), core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("%s: %v", tc.svc, err)
		}
		got := fn.waitForMsg(t, func(m proto.Message) bool {
			req, ok := m.(*pb.AlarmControlPanelCommandRequest)
			return ok && req.Command == tc.cmd
		}).(*pb.AlarmControlPanelCommandRequest)
		if got.Code != "1234" {
			t.Fatalf("%s code = %q, want 1234", tc.svc, got.Code)
		}
	}

	// Siren: state + turn_on (tone, duration, volume) + turn_off.
	fn.sendToLatest(&pb.SirenStateResponse{Key: 7, State: true})
	sirenSt := waitState(t, env.hass, "siren.rem_node_chime", entity.StateOn)
	if tones, _ := sirenSt.Attributes.GetStr(siren.AttrAvailableTones); tones == nil {
		t.Fatalf("missing available_tones attribute: %v", sirenSt.Attributes)
	}
	if _, err := env.hass.Services.Call(context.Background(), siren.Domain, entity.ServiceTurnOn, pyval.DictOf(
		"entity_id", "siren.rem_node_chime",
		siren.AttrTone, "chirp",
		siren.AttrDuration, int64(5),
		siren.AttrVolumeLevel, 0.75,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("siren.turn_on: %v", err)
	}
	sirenOn := fn.waitForMsg(t, func(m proto.Message) bool {
		req, ok := m.(*pb.SirenCommandRequest)
		return ok && req.State
	}).(*pb.SirenCommandRequest)
	if !sirenOn.HasTone || sirenOn.Tone != "chirp" || !sirenOn.HasDuration || sirenOn.Duration != 5 || !sirenOn.HasVolume || math.Abs(float64(sirenOn.Volume)-0.75) > 0.01 {
		t.Fatalf("SirenCommandRequest turn_on = %+v", sirenOn)
	}
	if _, err := env.hass.Services.Call(context.Background(), siren.Domain, entity.ServiceTurnOff, pyval.DictOf(
		"entity_id", "siren.rem_node_chime",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("siren.turn_off: %v", err)
	}
	sirenOff := fn.waitForMsg(t, func(m proto.Message) bool {
		req, ok := m.(*pb.SirenCommandRequest)
		return ok && !req.State
	}).(*pb.SirenCommandRequest)
	if !sirenOff.HasState {
		t.Fatalf("SirenCommandRequest turn_off = %+v", sirenOff)
	}
}

func TestCameraPlatformChunkReassemblyAndSnapshotExclusions(t *testing.T) {
	t.Parallel()
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:61"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "camnode",
		FriendlyName:   "Cam Node",
		MacAddress:     mac,
		Model:          "ESP32-CAM",
		HasDeepSleep:   true,
		EsphomeVersion: "2025.11.5",
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesCameraResponse{Key: 10, ObjectId: "front", Name: "Front"},
		&pb.ListEntitiesEventResponse{Key: 11, ObjectId: "motion", Name: "Motion", EventTypes: []string{"detected"}},
		&pb.ListEntitiesSwitchResponse{Key: 12, ObjectId: "flash", Name: "Flash"},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Cam Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "camnode"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })
	fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.SubscribeStatesRequest); return ok })

	waitState(t, env.hass, "camera.cam_node_front", camera.StateIdle)
	waitState(t, env.hass, "event.cam_node_motion", core.StateUnknown)
	waitState(t, env.hass, "switch.cam_node_flash", core.StateUnknown)

	// Send switch + event states so deep sleep snapshot exclusion can be checked later.
	fn.sendToLatest(&pb.SwitchStateResponse{Key: 12, State: true})
	waitState(t, env.hass, "switch.cam_node_flash", entity.StateOn)
	fn.sendToLatest(&pb.EventResponse{Key: 11, EventType: "detected"})

	camEnt := env.entMgr.Entity("camera.cam_node_front").(camera.Camera)

	// Request still image and assemble across 3 chunks.
	imgCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		img, callErr := camEnt.CameraImage(context.Background(), nil, nil)
		errCh <- callErr
		imgCh <- img
	}()

	req := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.CameraImageRequest)
		return ok
	}).(*pb.CameraImageRequest)
	if !req.Single {
		t.Fatalf("CameraImageRequest = %+v, want Single=true", req)
	}

	fn.sendToLatest(&pb.CameraImageResponse{Key: 10, Data: []byte("JPEG-PART1-"), Done: false})
	fn.sendToLatest(&pb.CameraImageResponse{Key: 10, Data: []byte("PART2-"), Done: false})
	fn.sendToLatest(&pb.CameraImageResponse{Key: 10, Data: []byte("END"), Done: true})

	if err := <-errCh; err != nil {
		t.Fatalf("CameraImage error: %v", err)
	}
	gotImg := string(<-imgCh)
	if gotImg != "JPEG-PART1-PART2-END" {
		t.Fatalf("reassembled image = %q, want JPEG-PART1-PART2-END", gotImg)
	}

	// Oversized frame must be dropped cleanly and next valid frame still delivered.
	rd := env.esp.RuntimeData(entry.EntryID)
	rd.updateState(&pb.CameraImageResponse{Key: 10, Data: make([]byte, maxCameraFrameBytes+1), Done: false}, nil)
	rd.updateState(&pb.CameraImageResponse{Key: 10, Data: []byte("tail"), Done: true}, nil)
	rd.updateState(&pb.CameraImageResponse{Key: 10, Data: []byte("FRESH"), Done: true}, nil)
	rd.mu.RLock()
	curCam, ok := rd.States[stateSlot{kind: stateKindCamera, key: 10}].(*pb.CameraImageResponse)
	rd.mu.RUnlock()
	if !ok || string(curCam.Data) != "FRESH" {
		t.Fatalf("state after oversized drop = %v", curCam)
	}

	// Deep sleep snapshot must exclude CameraImageResponse and EventResponse, keeping SwitchStateResponse.
	snap := rd.snapshot()
	if len(snap.States) != 1 {
		t.Fatalf("snapshot states len = %d (%v), want 1 (switch only)", len(snap.States), snap.States)
	}
	if _, isSwitch := snap.States[0].(*pb.SwitchStateResponse); !isSwitch {
		t.Fatalf("snapshot state[0] = %T, want SwitchStateResponse", snap.States[0])
	}

	// Unblocked cleanly if device goes unavailable while waiting on CameraImage.
	waitDone := make(chan []byte, 1)
	waitErr := make(chan error, 1)
	go func() {
		img, callErr := camEnt.CameraImage(context.Background(), nil, nil)
		waitErr <- callErr
		waitDone <- img
	}()
	fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.CameraImageRequest)
		return ok
	})
	_ = fn.ln.Close()
	fn.mu.Lock()
	for _, c := range fn.conns {
		_ = c.Close()
	}
	fn.mu.Unlock()
	if err := <-waitErr; err != nil {
		t.Fatalf("CameraImage on disconnect err = %v, want nil", err)
	}
	if img := <-waitDone; img != nil {
		t.Fatalf("CameraImage on disconnect img = %q, want nil", string(img))
	}
}
