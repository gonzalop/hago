package client

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func sampleServerState() ServerState {
	bitmask := IntKey(255)
	return ServerState{
		Driver: DriverData{
			LogConfig: LogConfig{Enabled: true, Level: "info"},
		},
		Controller: ControllerState{
			HomeID:    3245146787,
			OwnNodeID: 1,
		},
		Nodes: []NodeState{
			{
				NodeID: 1,
				Status: NodeStatusAlive,
				Ready:  true,
				Name:   "Controller",
			},
			{
				NodeID: 2,
				Status: NodeStatusAlive,
				Ready:  true,
				Name:   "Living Room Switch",
				Endpoints: []EndpointState{
					{
						NodeID: 2,
						Index:  0,
						CommandClasses: []CommandClassInfo{
							{ID: CCSwitchBinary, Name: "Binary Switch", Version: 1},
							{ID: CCConfiguration, Name: "Configuration", Version: 1},
						},
					},
				},
				Values: []ValueState{
					{
						Endpoint:         0,
						CommandClass:     CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Property:         StringKey("currentValue"),
						PropertyName:     "currentValue",
						Metadata: ValueMetadata{
							Type:      "boolean",
							Readable:  true,
							Writeable: false,
							Label:     "Current value",
						},
						Value: false,
					},
					{
						Endpoint:         0,
						CommandClass:     CCSwitchBinary,
						CommandClassName: "Binary Switch",
						Property:         StringKey("targetValue"),
						PropertyName:     "targetValue",
						Metadata: ValueMetadata{
							Type:      "boolean",
							Readable:  true,
							Writeable: true,
							Label:     "Target value",
						},
					},
					{
						Endpoint:         0,
						CommandClass:     CCConfiguration,
						CommandClassName: "Configuration",
						Property:         IntKey(1),
						PropertyName:     "LED Mode",
						Metadata: ValueMetadata{
							Type:             "number",
							Readable:         true,
							Writeable:        true,
							Label:            "LED Mode",
							AllowManualEntry: new(false),
							States: map[string]string{
								"0": "On when off",
								"1": "On when on",
								"2": "Always off",
							},
						},
						Value: float64(0),
					},
					{
						Endpoint:         0,
						CommandClass:     CCConfiguration,
						CommandClassName: "Configuration",
						Property:         IntKey(2),
						PropertyName:     "Auto Off Timer",
						Metadata: ValueMetadata{
							Type:      "number",
							Readable:  true,
							Writeable: true,
							Label:     "Auto Off Timer",
							Min:       new(float64(0)),
							Max:       new(float64(3600)),
						},
						Value: float64(60),
					},
					{
						Endpoint:         0,
						CommandClass:     CCConfiguration,
						CommandClassName: "Configuration",
						Property:         IntKey(3),
						PropertyName:     "Partial Param",
						PropertyKey:      &bitmask,
						Metadata: ValueMetadata{
							Type:      "number",
							Readable:  true,
							Writeable: true,
							Label:     "Partial Param",
							Min:       new(float64(0)),
							Max:       new(float64(100)),
						},
						Value: float64(10),
					},
				},
			},
		},
	}
}

func TestHandshakeAndSchemaVersion(t *testing.T) {
	t.Parallel()

	srv := NewFakeServer(VersionInfo{
		DriverVersion:    "14.1.0",
		ServerVersion:    "3.0.1",
		HomeID:           3245146787,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 42,
	}, sampleServerState())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// GetServerVersion one-shot probe.
	ver, err := GetServerVersion(ctx, srv.URL())
	if err != nil {
		t.Fatalf("GetServerVersion: %v", err)
	}
	if ver.HomeID != 3245146787 || ver.MaxSchemaVersion != 42 {
		t.Fatalf("unexpected version: %+v", ver)
	}

	// Normal connect negotiates min(clientMax=45, serverMax=42) = 42.
	c := New(srv.URL(), Options{})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	if got := c.SchemaVersion(); got != 42 {
		t.Fatalf("SchemaVersion = %d, want 42", got)
	}
	if !c.Connected() {
		t.Fatal("expected Connected() == true")
	}

	// Incompatible schema version rejected cleanly.
	oldSrv := NewFakeServer(VersionInfo{
		ServerVersion:    "1.0.0",
		HomeID:           1,
		MinSchemaVersion: 0,
		MaxSchemaVersion: 10,
	}, ServerState{})
	defer oldSrv.Close()

	c2 := New(oldSrv.URL(), Options{MinSchemaVersion: 34, MaxSchemaVersion: 45})
	err = c2.Connect(ctx)
	if _, ok := errors.AsType[*InvalidServerVersionError](err); !ok {
		t.Fatalf("expected InvalidServerVersionError, got %v", err)
	}
}

func TestStartListeningAndEvents(t *testing.T) {
	t.Parallel()

	srv := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := New(srv.URL(), Options{})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	driver, err := c.StartListening(ctx)
	if err != nil {
		t.Fatalf("StartListening: %v", err)
	}
	if driver.Controller.OwnNode() == nil || driver.Controller.OwnNode().NodeID != 1 {
		t.Fatalf("unexpected own node: %+v", driver.Controller.OwnNode())
	}

	node := driver.Controller.Node(2)
	if node == nil {
		t.Fatal("node 2 missing")
	}
	v, ok := node.GetValue("2-37-0-currentValue")
	if !ok || v.Value != false {
		t.Fatalf("unexpected initial value: ok=%v val=%+v", ok, v)
	}

	// Verify ConfigurationValue classification.
	cfgVals := node.ConfigurationValues()
	if got := cfgVals["2-112-0-1"].ConfigurationValueType(); got != ConfigTypeEnumerated {
		t.Fatalf("param 1 type = %q, want enumerated", got)
	}
	if got := cfgVals["2-112-0-2"].ConfigurationValueType(); got != ConfigTypeRange {
		t.Fatalf("param 2 type = %q, want range", got)
	}

	// Subscribe to events and verify in-place state mutations.
	valueUpdatedCh := make(chan Event, 1)
	node.On("value updated", func(e Event) { valueUpdatedCh <- e })

	valueAddedCh := make(chan Event, 1)
	node.On("value added", func(e Event) { valueAddedCh <- e })

	valueRemovedCh := make(chan Event, 1)
	node.On("value removed", func(e Event) { valueRemovedCh <- e })

	metaUpdatedCh := make(chan Event, 1)
	node.On("metadata updated", func(e Event) { metaUpdatedCh <- e })

	statusCh := make(chan Event, 4)
	node.On("dead", func(e Event) { statusCh <- e })
	node.On("alive", func(e Event) { statusCh <- e })
	node.On("sleep", func(e Event) { statusCh <- e })
	node.On("wake up", func(e Event) { statusCh <- e })

	notifCh := make(chan Event, 1)
	node.On("notification", func(e Event) { notifCh <- e })

	valNotifCh := make(chan Event, 1)
	node.On("value notification", func(e Event) { valNotifCh <- e })

	nodeAddedCh := make(chan Event, 1)
	driver.Controller.On("node added", func(e Event) { nodeAddedCh <- e })

	nodeRemovedCh := make(chan Event, 1)
	driver.Controller.On("node removed", func(e Event) { nodeRemovedCh <- e })

	allReadyCh := make(chan Event, 1)
	var onceCount atomic.Int32
	driver.Once("all nodes ready", func(e Event) {
		onceCount.Add(1)
		allReadyCh <- e
	})

	// 1. value updated
	if err := srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": 37,
			"endpoint":     0,
			"property":     "currentValue",
			"prevValue":    false,
			"newValue":     true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	ev := <-valueUpdatedCh
	if ev.Value == nil || ev.Value.Value != true || ev.Value.PrevValue != false {
		t.Fatalf("unexpected value updated event: %+v", ev.Value)
	}
	v, _ = node.GetValue("2-37-0-currentValue")
	if v.Value != true {
		t.Fatalf("node value not mutated: %v", v.Value)
	}

	// 2. value added + metadata updated + value removed
	_ = srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value added",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": 49,
			"endpoint":     0,
			"property":     "Air temperature",
			"newValue":     21.5,
			"metadata":     map[string]any{"type": "number", "unit": "°C", "readable": true},
		},
	})
	<-valueAddedCh
	if v, ok := node.GetValue("2-49-0-Air temperature"); !ok || v.Value != 21.5 || v.Metadata.Unit != "°C" {
		t.Fatalf("value added failed: ok=%v v=%+v", ok, v)
	}

	_ = srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "metadata updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": 49,
			"endpoint":     0,
			"property":     "Air temperature",
			"metadata":     map[string]any{"type": "number", "unit": "°F", "readable": true},
		},
	})
	<-metaUpdatedCh
	if v, _ := node.GetValue("2-49-0-Air temperature"); v.Metadata.Unit != "°F" {
		t.Fatalf("metadata not updated: %+v", v.Metadata)
	}

	_ = srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value removed",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": 49,
			"endpoint":     0,
			"property":     "Air temperature",
		},
	})
	<-valueRemovedCh
	if _, ok := node.GetValue("2-49-0-Air temperature"); ok {
		t.Fatal("value should have been removed")
	}

	// 3. Node status transitions
	for _, tc := range []struct {
		evName string
		want   NodeStatus
	}{
		{"dead", NodeStatusDead},
		{"alive", NodeStatusAlive},
		{"sleep", NodeStatusAsleep},
		{"wake up", NodeStatusAwake},
	} {
		_ = srv.PushEvent(map[string]any{"source": "node", "event": tc.evName, "nodeId": 2})
		<-statusCh
		if got, _ := node.GetStatus(); got != tc.want {
			t.Fatalf("after %q status = %v, want %v", tc.evName, got, tc.want)
		}
	}

	// 4. Notification & ValueNotification
	_ = srv.PushEvent(map[string]any{
		"source":        "node",
		"event":         "notification",
		"nodeId":        2,
		"endpointIndex": 0,
		"ccId":          int(CCNotification),
		"args":          map[string]any{"type": 6, "event": 22},
	})
	ne := <-notifCh
	if ne.Notification == nil || ne.Notification.CommandClass != CCNotification {
		t.Fatalf("unexpected notification: %+v", ne.Notification)
	}

	_ = srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value notification",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": int(CCCentralScene),
			"endpoint":     0,
			"property":     "scene",
			"propertyKey":  "001",
			"value":        0,
		},
	})
	vne := <-valNotifCh
	if vne.ValueNotification == nil || vne.ValueNotification.CommandClass != CCCentralScene || vne.ValueNotification.PropertyKey.String() != "001" {
		t.Fatalf("unexpected value notification: %+v", vne.ValueNotification)
	}

	// 5. Controller node added / ready / node removed
	_ = srv.PushEvent(map[string]any{
		"source": "controller",
		"event":  "node added",
		"node":   map[string]any{"nodeId": 9, "status": 0, "ready": false},
	})
	added := <-nodeAddedCh
	if added.Node == nil || driver.Controller.Node(9) == nil {
		t.Fatal("node 9 not added")
	}
	readyCh := make(chan Event, 1)
	added.Node.On("ready", func(e Event) { readyCh <- e })
	_ = srv.PushEvent(map[string]any{
		"source":    "node",
		"event":     "ready",
		"nodeId":    9,
		"nodeState": map[string]any{"nodeId": 9, "status": 4, "ready": true, "name": "New Sensor"},
	})
	<-readyCh
	if st, rdy := added.Node.GetStatus(); !rdy || st != NodeStatusAlive || added.Node.Name != "New Sensor" {
		t.Fatalf("node 9 ready state not applied: status=%v ready=%v name=%q", st, rdy, added.Node.Name)
	}

	_ = srv.PushEvent(map[string]any{
		"source": "controller",
		"event":  "node removed",
		"node":   map[string]any{"nodeId": 9},
	})
	<-nodeRemovedCh
	if driver.Controller.Node(9) != nil {
		t.Fatal("node 9 should have been removed")
	}

	// 6. Driver all nodes ready (Once fires once)
	_ = srv.PushEvent(map[string]any{"source": "driver", "event": "all nodes ready"})
	<-allReadyCh
	_ = srv.PushEvent(map[string]any{"source": "driver", "event": "all nodes ready"})
	// Trigger a round-trip command to ensure second event was processed.
	if _, err := c.Ping(ctx, 2); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if onceCount.Load() != 1 {
		t.Fatalf("Once fired %d times, want 1", onceCount.Load())
	}
}

func TestCommandsAndErrors(t *testing.T) {
	t.Parallel()

	srv := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	defer srv.Close()

	srv.OnCommand("node.poll_value", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{"value": true}, nil
	})
	srv.OnCommand("endpoint.invoke_cc_api", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{"response": map[string]any{"userCode": "1234"}}, nil
	})
	srv.OnCommand("controller.get_available_firmware_updates", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{
			"updates": []map[string]any{
				{"version": "2.0.0", "changelog": "Bug fixes"},
			},
		}, nil
	})
	srv.OnCommand("controller.firmware_update_ota", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{
			"result": map[string]any{"status": 255, "success": true},
		}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := New(srv.URL(), Options{})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	if _, err := c.StartListening(ctx); err != nil {
		t.Fatalf("StartListening: %v", err)
	}

	// SetValue success
	vid := ValueID{CommandClass: CCSwitchBinary, Endpoint: 0, Property: StringKey("targetValue")}
	res, err := c.SetValue(ctx, 2, vid, true, map[string]any{"transitionDuration": "2s"})
	if err != nil || !res.Status.Success() {
		t.Fatalf("SetValue: res=%+v err=%v", res, err)
	}

	// PollValue
	polled, err := c.PollValue(ctx, 2, vid)
	if err != nil || polled != true {
		t.Fatalf("PollValue: got %v, err=%v", polled, err)
	}

	// SetConfigParameter: enumerated by label, range by number, partial by bitmask
	if _, err := c.SetConfigParameter(ctx, 2, 1, "Always off", nil); err != nil {
		t.Fatalf("SetConfigParameter enum by label: %v", err)
	}
	if _, err := c.SetConfigParameter(ctx, 2, "Auto Off Timer", 120, nil); err != nil {
		t.Fatalf("SetConfigParameter range by label: %v", err)
	}
	if _, err := c.SetConfigParameter(ctx, 2, 3, 50, new(255)); err != nil {
		t.Fatalf("SetConfigParameter partial: %v", err)
	}

	// SetConfigParameter validation errors
	var invErr *InvalidNewValueError
	if _, err := c.SetConfigParameter(ctx, 2, 1, "Invalid State", nil); !errors.As(err, &invErr) {
		t.Fatalf("expected InvalidNewValueError, got %v", err)
	}
	if _, err := c.SetConfigParameter(ctx, 2, 2, 9999, nil); !errors.As(err, &invErr) {
		t.Fatalf("expected InvalidNewValueError for out-of-range, got %v", err)
	}
	var nfErr *NotFoundError
	if _, err := c.SetConfigParameter(ctx, 2, 99, 1, nil); !errors.As(err, &nfErr) {
		t.Fatalf("expected NotFoundError, got %v", err)
	}

	// MulticastSetValue, Ping, Refresh*, InvokeCCAPI, Firmware
	if _, err := c.MulticastSetValue(ctx, []int{2, 3}, vid, true, nil); err != nil {
		t.Fatalf("MulticastSetValue: %v", err)
	}
	if ok, err := c.Ping(ctx, 2); err != nil || !ok {
		t.Fatalf("Ping: ok=%v err=%v", ok, err)
	}
	if err := c.RefreshInfo(ctx, 2, false, false); err != nil {
		t.Fatalf("RefreshInfo: %v", err)
	}
	if err := c.RefreshValues(ctx, 2); err != nil {
		t.Fatalf("RefreshValues: %v", err)
	}
	if err := c.RefreshCCValues(ctx, 2, CCSwitchBinary); err != nil {
		t.Fatalf("RefreshCCValues: %v", err)
	}
	ccResp, err := c.InvokeCCAPI(ctx, 2, 0, CCUserCode, "get", []any{1})
	if err != nil || !strings.Contains(string(ccResp), "1234") {
		t.Fatalf("InvokeCCAPI: resp=%s err=%v", string(ccResp), err)
	}
	updates, err := c.GetAvailableFirmwareUpdates(ctx, 2, "", false)
	if err != nil || len(updates) != 1 || updates[0].Version != "2.0.0" {
		t.Fatalf("GetAvailableFirmwareUpdates: %+v err=%v", updates, err)
	}
	fwRes, err := c.FirmwareUpdateOTA(ctx, 2, updates[0])
	if err != nil || !fwRes.Success {
		t.Fatalf("FirmwareUpdateOTA: %+v err=%v", fwRes, err)
	}
	if err := c.AbortFirmwareUpdate(ctx, 2); err != nil {
		t.Fatalf("AbortFirmwareUpdate: %v", err)
	}

	// SetValueFailedError when status is Fail
	srv.OnCommand("node.set_value", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{
			"result": map[string]any{"status": int(SetValueStatusFail), "message": "rejected"},
		}, nil
	})
	var svErr *SetValueFailedError
	if _, err := c.SetValue(ctx, 2, vid, false, nil); !errors.As(err, &svErr) {
		t.Fatalf("expected SetValueFailedError, got %v", err)
	}

	// FailedCommandError with Z-Wave error code
	srv.OnCommand("node.ping", func(_ map[string]any) (any, *FakeCommandError) {
		return nil, &FakeCommandError{
			ErrorCode:         "zwave_error",
			ZWaveErrorCode:    new(202),
			ZWaveErrorMessage: "Node did not respond",
		}
	})
	var fcErr *FailedCommandError
	if _, err := c.Ping(ctx, 2); !errors.As(err, &fcErr) || !fcErr.IsZWaveError() || fcErr.ZWaveErrorCode == nil || *fcErr.ZWaveErrorCode != 202 {
		t.Fatalf("expected FailedCommandError(202), got %v", err)
	}
}

func TestReconnectLoop(t *testing.T) {
	t.Parallel()

	srv := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	connectedCh := make(chan *Driver, 4)
	disconnectedCh := make(chan error, 4)

	c := New(srv.URL(), Options{
		ReconnectInitialBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:     50 * time.Millisecond,
		OnConnected: func(d *Driver) {
			connectedCh <- d
		},
		OnDisconnected: func(err error) {
			disconnectedCh <- err
		},
	})

	runDone := make(chan error, 1)
	go func() {
		runDone <- c.Run(ctx)
	}()

	// Wait for first connection.
	select {
	case d := <-connectedCh:
		if d.Controller.Node(2) == nil {
			t.Fatal("node 2 missing on initial connect")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial connect")
	}

	// Simulate server disconnect; client should automatically reconnect.
	srv.DropConnections()

	select {
	case <-disconnectedCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for disconnect callback")
	}

	select {
	case d := <-connectedCh:
		if d.Controller.Node(2) == nil {
			t.Fatal("node 2 missing after reconnect")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for reconnect")
	}

	if srv.ConnectionCount() < 2 {
		t.Fatalf("ConnectionCount = %d, want >= 2", srv.ConnectionCount())
	}

	cancel()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v, want context.Canceled", err)
	}
}

// TestUnmarshalUpstreamFixtures verifies that every node dump in the pinned HA
// test fixtures unmarshals cleanly into NodeState when scratch/ is present.
func TestUnmarshalUpstreamFixtures(t *testing.T) {
	t.Parallel()

	fixturesDir := filepath.Join("..", "..", "..", "..", "scratch", "github.com", "home-assistant", "core", "tests", "components", "zwave_js", "fixtures")
	entries, err := os.ReadDir(fixturesDir)
	if err != nil {
		t.Skipf("upstream fixtures not present: %v", err)
	}

	count := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, "_state.json") || name == "controller_state.json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(fixturesDir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var ns NodeState
		if err := json.Unmarshal(raw, &ns); err != nil {
			t.Errorf("unmarshal %s into NodeState failed: %v", name, err)
		}
		count++
	}
	if count == 0 {
		t.Fatal("no *_state.json fixtures found")
	}
	t.Logf("unmarshaled %d upstream node state fixtures cleanly", count)
}

// TestSendCommandInsideEventCallbackNoDeadlock verifies that synchronously
// calling SendCommand (e.g. an automation triggered via Hass.GoEager calling
// switch.turn_on on a Z-Wave switch) inside a Z-Wave event callback does not
// deadlock readLoop.
func TestSendCommandInsideEventCallbackNoDeadlock(t *testing.T) {
	t.Parallel()

	srv := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	defer srv.Close()

	srv.OnCommand("node.set_value", func(_ map[string]any) (any, *FakeCommandError) {
		return map[string]any{"result": map[string]any{"status": 1}}, nil
	})

	c := New(srv.URL(), Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := c.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	driver, err := c.StartListening(ctx)
	if err != nil {
		t.Fatalf("StartListening: %v", err)
	}
	node := driver.Controller.Node(2)
	if node == nil {
		t.Fatal("node 2 missing")
	}

	done := make(chan error, 1)
	node.On("value updated", func(_ Event) {
		_, err := c.SetValue(ctx, 2, ValueID{CommandClass: 37, Endpoint: 0, Property: StringKey("targetValue")}, true, nil)
		done <- err
	})

	if err := srv.PushEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": 37,
			"endpoint":     0,
			"property":     "currentValue",
			"prevValue":    false,
			"newValue":     true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SetValue inside event callback failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("deadlock: SetValue inside event callback timed out")
	}
}

func TestFindConfigValueEndpointStringBitmask(t *testing.T) {
	t.Parallel()

	bm1 := IntKey(0x00ff)
	bm2 := IntKey(0xff00)
	node := NewNodeFromState(NodeState{
		NodeID: 2,
		Values: []ValueState{
			{
				Endpoint:     0,
				CommandClass: CCConfiguration,
				Property:     IntKey(10),
				PropertyName: "Partial Group",
				PropertyKey:  &bm1,
				Metadata:     ValueMetadata{Label: "Partial Group"},
			},
			{
				Endpoint:     0,
				CommandClass: CCConfiguration,
				Property:     IntKey(10),
				PropertyName: "Partial Group",
				PropertyKey:  &bm2,
				Metadata:     ValueMetadata{Label: "Partial Group"},
			},
		},
	})

	wantMask := 0xff00
	cv, err := findConfigValueEndpoint(node, 0, "Partial Group", &wantMask)
	if err != nil {
		t.Fatalf("findConfigValueEndpoint: %v", err)
	}
	if cv.PropertyKey == nil || !cv.PropertyKey.IsInt || cv.PropertyKey.Int != 0xff00 {
		t.Fatalf("matched wrong bitmask: %+v", cv.PropertyKey)
	}

	missingMask := 0x0f00
	if _, err := findConfigValueEndpoint(node, 0, "Partial Group", &missingMask); err == nil {
		t.Fatal("expected NotFoundError for unmatched bitmask")
	}
}

func TestWSUnixDialAndSendCommandFailurePaths(t *testing.T) {
	t.Parallel()

	// 1. ws+unix:// connect + command round-trip.
	srv := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	defer srv.Close()

	sockPath := filepath.Join(t.TempDir(), "zwave.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("net.Listen unix: %v", err)
	}
	unixSrv := httptest.NewUnstartedServer(http.HandlerFunc(srv.handleWS))
	unixSrv.Listener = ln
	unixSrv.Start()
	defer unixSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := New("ws+unix://"+sockPath, Options{})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("ws+unix Connect: %v", err)
	}
	if _, err := c.StartListening(ctx); err != nil {
		t.Fatalf("ws+unix StartListening: %v", err)
	}
	_ = c.Disconnect()

	// 2. SendCommand context cancellation while in-flight.
	blockCh := make(chan struct{})
	defer close(blockCh)
	srv.OnCommand("driver.get_log_config", func(_ map[string]any) (any, *FakeCommandError) {
		<-blockCh
		return map[string]any{}, nil
	})

	c2 := New(srv.URL(), Options{})
	if err := c2.Connect(ctx); err != nil {
		t.Fatalf("Connect c2: %v", err)
	}
	defer func() { _ = c2.Disconnect() }()

	cmdCtx, cmdCancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cmdCancel()
	if _, err := c2.SendCommand(cmdCtx, "driver.get_log_config", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SendCommand ctx timeout = %v, want DeadlineExceeded", err)
	}

	// 3. SendCommand mid-flight disconnect fails pending caller.
	srv3 := NewFakeServer(VersionInfo{HomeID: 3245146787}, sampleServerState())
	started := make(chan struct{}, 1)
	srv3.OnCommand("driver.get_log_config", func(_ map[string]any) (any, *FakeCommandError) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-blockCh
		return map[string]any{}, nil
	})

	c3 := New(srv3.URL(), Options{})
	if err := c3.Connect(ctx); err != nil {
		t.Fatalf("Connect c3: %v", err)
	}
	defer func() { _ = c3.Disconnect() }()

	errCh := make(chan error, 1)
	go func() {
		_, err := c3.SendCommand(ctx, "driver.get_log_config", nil)
		errCh <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("timed out waiting for in-flight command")
	}
	srv3.Close()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected error on mid-flight disconnect")
		}
	case <-ctx.Done():
		t.Fatal("SendCommand hung after mid-flight disconnect")
	}
}
