package tasmota

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/mqtt"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestLWTPollAndDeepSleepPoll(t *testing.T) {
	env := setupTasmotaTest(t)
	_ = addTasmotaEntry(t, env)

	// 2 relays + 2 switches on same device should emit deduplicated cmnd/STATE "" and cmnd/STATUS "10".
	mac := "00000049A3BC"
	cfgJSON := `{
		"ip": "192.168.15.10",
		"dn": "PollTest",
		"fn": ["R1", "R2"],
		"mac": "00000049A3BC",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON", "TOGGLE", "HOLD"],
		"sw": "14.2.0",
		"t": "tasmota_poll",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [1, 1],
		"swc": [1, 1],
		"ver": 1
	}`
	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	env.fake.Take() // clear any non-LWT publishes

	env.fake.Fire("tasmota_poll/tele/LWT", []byte("Online"), 0, true)
	msgs := env.fake.Take()

	countTopicPayload := func(topic, payload string) int {
		n := 0
		for _, m := range msgs {
			if m.Topic == topic && string(m.Payload) == payload {
				n++
			}
		}
		return n
	}
	if got := countTopicPayload("tasmota_poll/cmnd/STATE", ""); got != 1 {
		t.Fatalf("expected 1 cmnd/STATE poll, got %d (msgs=%+v)", got, msgs)
	}
	if got := countTopicPayload("tasmota_poll/cmnd/STATUS", "10"); got != 1 {
		t.Fatalf("expected 1 cmnd/STATUS 10 poll, got %d (msgs=%+v)", got, msgs)
	}

	// Offline followed by Online polls again.
	env.fake.Fire("tasmota_poll/tele/LWT", []byte("Offline"), 0, false)
	if offMsgs := env.fake.Take(); len(offMsgs) != 0 {
		t.Fatalf("expected no polls on Offline, got %+v", offMsgs)
	}
	env.fake.Fire("tasmota_poll/tele/LWT", []byte("Online"), 0, false)
	msgs = env.fake.Take()
	if got := countTopicPayload("tasmota_poll/cmnd/STATE", ""); got != 1 {
		t.Fatalf("expected 1 cmnd/STATE poll after reconnect, got %d", got)
	}

	// Deep sleep device polls immediately upon discovery without LWT Online.
	dsMac := "112233445566"
	dsJSON := `{
		"ip": "192.168.15.11",
		"dn": "Sleepy",
		"fn": ["Relay"],
		"mac": "112233445566",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON"],
		"sw": "14.2.0",
		"t": "tasmota_sleep",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [1],
		"dslp": 1,
		"ver": 1
	}`
	env.fake.Fire("tasmota/discovery/"+dsMac+"/config", []byte(dsJSON), 0, true)
	dsMsgs := env.fake.Take()
	found := slices.ContainsFunc(dsMsgs, func(m mqtt.PublishMessage) bool {
		return m.Topic == "tasmota_sleep/cmnd/STATE" && string(m.Payload) == ""
	})
	if !found {
		t.Fatalf("expected deep_sleep device to poll cmnd/STATE immediately, got %+v", dsMsgs)
	}
	swID := env.reg.Entities.GetEntityID(switchcomp.Domain, Domain, dsMac+"_relay_relay_1")
	if st := env.h.States.Get(swID); st == nil || st.State == "unavailable" {
		t.Fatalf("expected deep_sleep switch available, got %+v", st)
	}
}

func TestLightTransition(t *testing.T) {
	env := setupTasmotaTest(t)
	ctx := context.Background()
	_ = addTasmotaEntry(t, env)

	mac := "00000049A3BC"
	cfgJSON := `{
		"ip": "192.168.15.10",
		"dn": "Bulb",
		"fn": ["Test"],
		"mac": "00000049A3BC",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON"],
		"sw": "14.2.0",
		"t": "tasmota_lt",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [2],
		"lt_st": 5,
		"ver": 1
	}`
	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	env.fake.Fire("tasmota_lt/tele/LWT", []byte("Online"), 0, true)
	env.fake.Take()

	ltID := env.reg.Entities.GetEntityID(light.Domain, Domain, mac+"_light_light_1")
	if ltID == "" {
		t.Fatal("missing light entity")
	}

	// 0 -> 100%, transition=4s => Speed2 8
	callOn := func(extra *pyval.Dict) mqtt.PublishMessage {
		t.Helper()
		_ = extra.Set("entity_id", ltID)
		if _, err := env.h.Services.Call(ctx, light.Domain, "turn_on", extra, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("light.turn_on: %v", err)
		}
		msgs := env.fake.Take()
		if len(msgs) != 1 {
			t.Fatalf("expected 1 publish, got %d: %+v", len(msgs), msgs)
		}
		return msgs[0]
	}

	m := callOn(pyval.DictOf("brightness", int64(255), "transition", float64(4)))
	if m.Topic != "tasmota_lt/cmnd/Backlog" || string(m.Payload) != "NoDelay;Fade2 1;NoDelay;Speed2 8;NoDelay;Dimmer 100" {
		t.Fatalf("unexpected 0->100 transition: %s -> %q", m.Topic, string(m.Payload))
	}

	// 0 -> 50%, transition=4s => Speed2 16
	m = callOn(pyval.DictOf("brightness", int64(128), "transition", float64(4)))
	if string(m.Payload) != "NoDelay;Fade2 1;NoDelay;Speed2 16;NoDelay;Dimmer 50" {
		t.Fatalf("unexpected 0->50 transition: %q", string(m.Payload))
	}

	// Update state to ON @ Dimmer 50, then TurnOff with transition=6s => Speed2 24
	env.fake.Fire("tasmota_lt/tele/STATE", []byte(`{"POWER":"ON","Dimmer":50}`), 0, false)
	env.fake.Take()

	offData := pyval.DictOf("entity_id", ltID, "transition", float64(6))
	if _, err := env.h.Services.Call(ctx, light.Domain, "turn_off", offData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_off: %v", err)
	}
	msgs := env.fake.Take()
	if len(msgs) != 1 || string(msgs[0].Payload) != "NoDelay;Fade2 1;NoDelay;Speed2 24;NoDelay;POWER OFF" {
		t.Fatalf("unexpected 50->0 turn_off transition: %+v", msgs)
	}

	// TurnOff with transition=0 => Fade2 0
	offZero := pyval.DictOf("entity_id", ltID, "transition", float64(0))
	if _, err := env.h.Services.Call(ctx, light.Domain, "turn_off", offZero, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_off zero: %v", err)
	}
	msgs = env.fake.Take()
	if len(msgs) != 1 || string(msgs[0].Payload) != "NoDelay;Fade2 0;NoDelay;POWER OFF" {
		t.Fatalf("unexpected transition=0 turn_off: %+v", msgs)
	}
}

func TestBinarySensorOffDelayAndForceUpdate(t *testing.T) {
	env := setupTasmotaTest(t)
	_ = addTasmotaEntry(t, env)

	mac := "00000049A3BC"
	cfgJSON := `{
		"ip": "192.168.15.10",
		"dn": "Push",
		"mac": "00000049A3BC",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON"],
		"sw": "14.2.0",
		"t": "tasmota_push",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [],
		"swc": [13],
		"ver": 1
	}`
	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	bsID := env.reg.Entities.GetEntityID(binarysensor.Domain, Domain, mac+"_binary_sensor_switch_1")
	if bsID == "" {
		t.Fatal("missing binary_sensor entity")
	}

	stateCh := make(chan string, 10)
	unsub, _ := env.h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if eid, _ := ev.Data.GetStr("entity_id"); eid == bsID {
			if ns, ok := ev.Data.GetStr("new_state"); ok && ns != nil {
				if st, ok := ns.(*core.State); ok {
					stateCh <- st.State
				}
			}
		}
	}, nil)
	defer unsub()

	env.fake.Fire("tasmota_push/tele/LWT", []byte("Online"), 0, true)
	// Repeated ON should fire state_changed twice due to force_update.
	env.fake.Fire("tasmota_push/stat/RESULT", []byte(`{"Switch1":{"Action":"ON"}}`), 0, false)
	env.fake.Fire("tasmota_push/stat/RESULT", []byte(`{"Switch1":{"Action":"ON"}}`), 0, false)

	// Periodic tele/SENSOR should be ignored for PUSHON mode.
	env.fake.Fire("tasmota_push/tele/SENSOR", []byte(`{"Switch1":"OFF"}`), 0, false)
	if st := env.h.States.Get(bsID); st == nil || st.State != "on" {
		t.Fatalf("expected tele/SENSOR ignored for PUSHON, got %+v", st)
	}

	// Wait for 1s off_delay auto-reset.
	var got []string
	deadline := time.After(2 * time.Second)
	for len(got) < 4 {
		select {
		case s := <-stateCh:
			got = append(got, s)
		case <-deadline:
			t.Fatalf("timed out waiting for off_delay events, got %v", got)
		}
	}
	want := []string{"unknown", "on", "on", "off"}
	if !slices.Equal(got, want) {
		t.Fatalf("state_changed sequence = %v, want %v", got, want)
	}
}

func TestCoverShutterTiltAndInverted(t *testing.T) {
	env := setupTasmotaTest(t)
	ctx := context.Background()
	_ = addTasmotaEntry(t, env)

	mac := "00000049A3BC"
	cfgJSON := `{
		"ip": "192.168.15.10",
		"dn": "Blinds",
		"mac": "00000049A3BC",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON"],
		"sw": "14.2.0",
		"t": "tasmota_cov",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [3, 3, 3, 3],
		"sho": [0, 1],
		"sht": [[-90, 90, 24], [0, 0, 0]],
		"ver": 1
	}`
	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	env.fake.Fire("tasmota_cov/tele/LWT", []byte("Online"), 0, true)
	env.fake.Take()

	cov1 := env.reg.Entities.GetEntityID(cover.Domain, Domain, mac+"_shutter_shutter_1")
	cov2 := env.reg.Entities.GetEntityID(cover.Domain, Domain, mac+"_shutter_shutter_2")

	// cov1 supports tilt, cov2 does not.
	st1 := env.h.States.Get(cov1)
	st2 := env.h.States.Get(cov2)
	sf1, _ := st1.Attributes.GetStr("supported_features")
	sf2, _ := st2.Attributes.GetStr("supported_features")
	tiltMask := int64(cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureStopTilt | cover.FeatureSetTiltPosition)
	if sf1.(int64)&tiltMask != tiltMask {
		t.Fatalf("expected cov1 tilt features, got %d", sf1)
	}
	if sf2.(int64)&tiltMask != 0 {
		t.Fatalf("expected cov2 no tilt features, got %d", sf2)
	}

	// Tilt state scaling: -90 -> 0, 0 -> 50, 90 -> 100.
	env.fake.Fire("tasmota_cov/tele/SENSOR", []byte(`{"Shutter1":{"Position":54,"Direction":-1,"Tilt":0}}`), 0, false)
	st1 = env.h.States.Get(cov1)
	if tp, _ := st1.Attributes.GetStr("current_tilt_position"); tp != int64(50) {
		t.Fatalf("expected tilt 50, got %v", tp)
	}

	// Tilt commands.
	for _, tc := range []struct {
		svc     string
		extra   *pyval.Dict
		topic   string
		payload string
	}{
		{"open_cover_tilt", pyval.DictOf("entity_id", cov1), "tasmota_cov/cmnd/ShutterTilt1", "OPEN"},
		{"close_cover_tilt", pyval.DictOf("entity_id", cov1), "tasmota_cov/cmnd/ShutterTilt1", "CLOSE"},
		{"stop_cover_tilt", pyval.DictOf("entity_id", cov1), "tasmota_cov/cmnd/ShutterStop1", ""},
		{"set_cover_tilt_position", pyval.DictOf("entity_id", cov1, "tilt_position", int64(0)), "tasmota_cov/cmnd/ShutterTilt1", "-90"},
		{"set_cover_tilt_position", pyval.DictOf("entity_id", cov1, "tilt_position", int64(100)), "tasmota_cov/cmnd/ShutterTilt1", "90"},
	} {
		if _, err := env.h.Services.Call(ctx, cover.Domain, tc.svc, tc.extra, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("%s: %v", tc.svc, err)
		}
		msgs := env.fake.Take()
		if len(msgs) != 1 || msgs[0].Topic != tc.topic || string(msgs[0].Payload) != tc.payload {
			t.Fatalf("%s: got %+v, want %s=%q", tc.svc, msgs, tc.topic, tc.payload)
		}
	}

	// Inverted cover (sho[1]=1): Position 30 -> 70; set_cover_position(99) -> "1".
	env.fake.Fire("tasmota_cov/tele/SENSOR", []byte(`{"Shutter2":{"Position":30,"Direction":0}}`), 0, false)
	st2 = env.h.States.Get(cov2)
	if cp, _ := st2.Attributes.GetStr("current_position"); cp != int64(70) {
		t.Fatalf("expected inverted position 70, got %v", cp)
	}
	if _, err := env.h.Services.Call(ctx, cover.Domain, "set_cover_position", pyval.DictOf("entity_id", cov2, "position", int64(99)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("set_cover_position inverted: %v", err)
	}
	msgs := env.fake.Take()
	if len(msgs) != 1 || msgs[0].Topic != "tasmota_cov/cmnd/ShutterPosition2" || string(msgs[0].Payload) != "1" {
		t.Fatalf("inverted set_cover_position: got %+v", msgs)
	}
}

func TestRemoveDeviceClearsDiscoveryTopics(t *testing.T) {
	env := setupTasmotaTest(t)
	ctx := context.Background()
	entry := addTasmotaEntry(t, env)

	// 1. Stale (undiscovered) device should NOT publish retained clear messages.
	staleDev, err := env.reg.Devices.GetOrCreate(entry.EntryID, registry.DeviceInfo{
		Connections: [][2]string{{"mac", "12:34:56:ab:cd:ef"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.fake.Take()
	if err := env.entries.RemoveConfigEntryDevice(ctx, entry.EntryID, staleDev.ID); err != nil {
		t.Fatalf("RemoveConfigEntryDevice stale: %v", err)
	}
	if msgs := env.fake.Take(); len(msgs) != 0 {
		t.Fatalf("expected no publishes for stale device, got %+v", msgs)
	}

	// 2. Discovered device SHOULD clear retained config & sensors topics.
	mac := "00000049A3BC"
	cfgJSON := `{"ip":"192.168.15.10","dn":"Rem","mac":"00000049A3BC","md":"Generic","t":"tasmota_rem","ft":"%topic%/%prefix%/","tp":["cmnd","stat","tele"],"ver":1}`
	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	dev := env.reg.Devices.GetDeviceByConnection([2]string{"mac", "00:00:00:49:a3:bc"}, entry.EntryID)
	if dev == nil {
		t.Fatal("expected discovered device")
	}
	env.fake.Take()

	if err := env.entries.RemoveConfigEntryDevice(ctx, entry.EntryID, dev.ID); err != nil {
		t.Fatalf("RemoveConfigEntryDevice discovered: %v", err)
	}
	msgs := env.fake.Take()
	wantTopics := map[string]bool{
		"tasmota/discovery/" + mac + "/config":  false,
		"tasmota/discovery/" + mac + "/sensors": false,
	}
	for _, m := range msgs {
		if _, ok := wantTopics[m.Topic]; ok && m.Retain && len(m.Payload) == 0 {
			wantTopics[m.Topic] = true
		}
	}
	for topic, seen := range wantTopics {
		if !seen {
			t.Fatalf("expected retained empty publish on %s, got %+v", topic, msgs)
		}
	}
}

func TestConfigFlowMQTTDiscovery(t *testing.T) {
	env := setupTasmotaTest(t)

	// Invalid topic (does not end with /config) aborts.
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", "mqtt"), pyval.DictOf(
		"topic", "tasmota/discovery/AABBCCDDEEFF/sensors",
		"payload", "{}",
	))
	if err != nil {
		t.Fatalf("Init invalid topic: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "invalid_discovery_info" {
		t.Fatalf("expected invalid_discovery_info, got type=%s reason=%s", res.Type, res.Reason)
	}

	// Empty payload aborts.
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", "mqtt"), pyval.DictOf(
		"topic", "tasmota/discovery/AABBCCDDEEFF/config",
		"payload", "",
	))
	if err != nil {
		t.Fatalf("Init empty payload: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "invalid_discovery_info" {
		t.Fatalf("expected invalid_discovery_info, got type=%s reason=%s", res.Type, res.Reason)
	}

	// Valid MQTT discovery shows confirm form, then creates entry with default prefix.
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", "mqtt"), pyval.DictOf(
		"topic", "tasmota/discovery/AABBCCDDEEFF/config",
		"payload", `{"mac":"AABBCCDDEEFF"}`,
	))
	if err != nil {
		t.Fatalf("Init valid mqtt: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "confirm" {
		t.Fatalf("expected confirm form, got type=%s step=%s", res.Type, res.StepID)
	}

	res, err = env.entries.Flows().Configure(res.FlowID, pyval.NewDict())
	if err != nil {
		t.Fatalf("Configure confirm: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("expected create_entry, got %s", res.Type)
	}
	env.entries.Wait()

	// Subsequent MQTT discovery aborts with single_instance_allowed.
	res2, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", "mqtt"), pyval.DictOf(
		"topic", "tasmota/discovery/112233445566/config",
		"payload", `{"mac":"112233445566"}`,
	))
	if err != nil {
		t.Fatalf("second mqtt Init: %v", err)
	}
	if res2.Type != flow.Abort || res2.Reason != "single_instance_allowed" {
		t.Fatalf("expected single_instance_allowed, got type=%s reason=%s", res2.Type, res2.Reason)
	}
}
