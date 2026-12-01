package esphome

import (
	"context"
	"encoding/base64"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestCameraWaitersClearCancelAndError(t *testing.T) {
	rd := newRuntimeEntryData("entry-cam", "dev-cam", nil)
	rd.Available = true

	cam := newCamera(nil, rd, &pb.ListEntitiesCameraResponse{Key: 1, ObjectId: "cam", Name: "Cam"}).(*esphomeCamera)

	// sendCommand fails when Conn is nil; waiter must be removed and error returned.
	if _, err := cam.CameraImage(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error when disconnected")
	}
	cam.waitMu.Lock()
	if len(cam.waiters) != 0 {
		cam.waitMu.Unlock()
		t.Fatalf("waiters leaked after sendCommand error: %d", len(cam.waiters))
	}
	cam.waitMu.Unlock()

	// applyState(nil, false) must wake waiting callers instead of stranding them.
	ch := make(chan bool, 1)
	cam.waitMu.Lock()
	cam.waiters = append(cam.waiters, ch)
	cam.waitMu.Unlock()

	cam.applyState(nil, false)
	select {
	case ok := <-ch:
		if ok {
			t.Fatal("expected ok=false when state cleared")
		}
	case <-time.After(time.Second):
		t.Fatal("waiter was stranded on applyState(nil, false)")
	}
}

func TestClimateNaNTargetHumidity(t *testing.T) {
	rd := newRuntimeEntryData("entry-clim", "dev-clim", nil)
	clim := newClimate(nil, rd, &pb.ListEntitiesClimateResponse{
		Key:          1,
		ObjectId:     "hvac",
		Name:         "HVAC",
		FeatureFlags: climateFeatTargetHumidity,
	}).(*esphomeClimate)

	clim.applyState(&pb.ClimateStateResponse{
		Key:            1,
		TargetHumidity: float32(math.NaN()),
	}, true)
	if clim.AttrTargetHumidity != nil {
		t.Fatalf("AttrTargetHumidity on NaN = %v, want nil", clim.AttrTargetHumidity)
	}
}

func testNoisePSK(b byte) string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = b
	}
	return base64.StdEncoding.EncodeToString(key)
}

func TestFlowNoisePSKAndReauthAndReconfigure(t *testing.T) {
	env := newTestEnv(t)
	psk1 := testNoisePSK(0x11)
	psk2 := testNoisePSK(0x22)
	wrongPSK := testNoisePSK(0x33)

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "secure-node",
		FriendlyName:   "Secure Node",
		MacAddress:     "AA:BB:CC:DD:EE:51",
		EsphomeVersion: "2026.1.0",
	})
	fn.mu.Lock()
	fn.noisePSK = psk1
	fn.mu.Unlock()
	host, port := fn.hostPort()

	// 1. User flow with Noise PSK: wrong PSK -> invalid_psk, then valid PSK -> creates entry.
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfHost, host, ConfPort, int64(port)))
	if err != nil {
		t.Fatalf("Configure host: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "encryption_key" {
		t.Fatalf("got (%v, %s), want form encryption_key", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfNoisePSK, wrongPSK))
	if err != nil {
		t.Fatalf("Configure wrong psk: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "encryption_key" || res.Errors.Str("base") != errInvalidEncryptionKey {
		t.Fatalf("wrong psk result = (%v, %s, %v)", res.Type, res.StepID, res.Errors)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfNoisePSK, psk1))
	if err != nil {
		t.Fatalf("Configure valid psk: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("valid psk result = (%v, %s), want CreateEntry", res.Type, res.Reason)
	}
	entries := env.entries.Entries(Domain, false, false)
	if len(entries) != 1 || entries[0].Data().Str(ConfNoisePSK) != psk1 {
		t.Fatalf("expected 1 entry with psk1, got %d", len(entries))
	}
	entry := entries[0]

	// 2. Reauth with rotated PSK -> reauth_confirm -> updates entry.
	fn.mu.Lock()
	fn.noisePSK = psk2
	fn.mu.Unlock()
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReauth, "entry_id", entry.EntryID), nil)
	if err != nil {
		t.Fatalf("Init reauth: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "reauth_confirm" {
		t.Fatalf("reauth step = (%v, %s), want form reauth_confirm", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfNoisePSK, psk2))
	if err != nil {
		t.Fatalf("Configure reauth psk2: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "reauth_successful" {
		t.Fatalf("reauth psk2 result = (%v, %s), want abort reauth_successful", res.Type, res.Reason)
	}
	if got := entry.Data().Str(ConfNoisePSK); got != psk2 {
		t.Fatalf("entry psk after reauth = %q, want %q", got, psk2)
	}

	// 3. Reauth when encryption removed but MAC does not match -> abort wrong device.
	fn.mu.Lock()
	fn.noisePSK = ""
	fn.deviceInfo = &pb.DeviceInfoResponse{
		Name:           "other-node",
		MacAddress:     "AA:BB:CC:DD:EE:99",
		EsphomeVersion: "2026.1.0",
	}
	fn.mu.Unlock()
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReauth, "entry_id", entry.EntryID), nil)
	if err != nil {
		t.Fatalf("Init reauth wrong MAC: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "reauth_unique_id_changed" {
		t.Fatalf("wrong MAC reauth = (%v, %s), want abort reauth_unique_id_changed", res.Type, res.Reason)
	}

	// 4. Reauth when encryption removed with matching MAC -> confirm -> clears noise_psk.
	fn.mu.Lock()
	fn.deviceInfo = &pb.DeviceInfoResponse{
		Name:           "secure-node",
		FriendlyName:   "Secure Node",
		MacAddress:     "AA:BB:CC:DD:EE:51",
		EsphomeVersion: "2026.1.0",
	}
	fn.mu.Unlock()
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReauth, "entry_id", entry.EntryID), nil)
	if err != nil {
		t.Fatalf("Init reauth encryption removed: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "reauth_encryption_removed_confirm" {
		t.Fatalf("encryption removed step = (%v, %s), want form reauth_encryption_removed_confirm", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.NewDict())
	if err != nil {
		t.Fatalf("Confirm encryption removed: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "reauth_successful" {
		t.Fatalf("confirm encryption removed = (%v, %s), want abort reauth_successful", res.Type, res.Reason)
	}
	if got := entry.Data().Str(ConfNoisePSK); got != "" {
		t.Fatalf("entry psk after removal = %q, want empty", got)
	}

	// 5. Reconfigure flow -> updates port to second listener with same MAC.
	fn2 := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "secure-node",
		FriendlyName:   "Secure Node",
		MacAddress:     "AA:BB:CC:DD:EE:51",
		EsphomeVersion: "2026.1.0",
	})
	host2, port2 := fn2.hostPort()
	res, err = env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceReconfigure, "entry_id", entry.EntryID), nil)
	if err != nil {
		t.Fatalf("Init reconfigure: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("reconfigure step = (%v, %s), want form user", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfHost, host2, ConfPort, int64(port2)))
	if err != nil {
		t.Fatalf("Configure reconfigure: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "reconfigure_successful" {
		t.Fatalf("reconfigure result = (%v, %s), want abort reconfigure_successful", res.Type, res.Reason)
	}
	if got := intFromDict(entry.Data(), ConfPort, 0); got != port2 {
		t.Fatalf("reconfigured port = %d, want %d", got, port2)
	}
}

func TestFlowPasswordAuth(t *testing.T) {
	env := newTestEnv(t)
	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "pw-node",
		FriendlyName:   "PW Node",
		MacAddress:     "AA:BB:CC:DD:EE:52",
		EsphomeVersion: "2026.1.0",
		//lint:ignore SA1019 legacy ESPHome password support
		UsesPassword: true,
	})
	fn.mu.Lock()
	fn.password = "secret123"
	fn.mu.Unlock()
	host, port := fn.hostPort()

	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfHost, host, ConfPort, int64(port)))
	if err != nil {
		t.Fatalf("Configure host: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "authenticate" {
		t.Fatalf("got (%v, %s), want form authenticate", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfPassword, "wrong"))
	if err != nil {
		t.Fatalf("Configure wrong password: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "authenticate" || res.Errors.Str("base") != errInvalidPasswordAuth {
		t.Fatalf("wrong password = (%v, %s, %v)", res.Type, res.StepID, res.Errors)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfPassword, "secret123"))
	if err != nil {
		t.Fatalf("Configure valid password: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("valid password = (%v, %s), want CreateEntry", res.Type, res.Reason)
	}
}

func TestHandleServiceCallSecurityDenials(t *testing.T) {
	env := newTestEnv(t)
	mac := "aa:bb:cc:dd:ee:53"
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Sec Node",
		UniqueID: &mac,
		Data:     pyval.DictOf(ConfHost, "127.0.0.1", ConfPort, int64(6053), ConfDeviceName, "sec-node"),
		Options:  pyval.DictOf(ConfAllowServiceCalls, false),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}

	var eventFired atomic.Bool
	unsub, _ := env.hass.Bus.Listen("homeassistant.restart", func(*core.Event) {
		eventFired.Store(true)
	}, nil)
	defer unsub()

	var serviceCalled atomic.Bool
	env.hass.Services.Register("light", "turn_on", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			serviceCalled.Store(true)
			return nil, nil
		},
	})

	rd := newRuntimeEntryData(entry.EntryID, "sec-node", nil)
	rd.DeviceInfo = &pb.DeviceInfoResponse{Name: "sec-node", FriendlyName: "Sec Node"}
	em := &EntryManager{
		e:     env.esp,
		entry: entry,
		rd:    rd,
		log:   env.hass.Log,
		ctx:   context.Background(),
	}

	// Non-esphome event domain must be rejected.
	em.handleServiceCall(nil, &pb.HomeassistantActionRequest{
		Service: "homeassistant.restart",
		IsEvent: true,
	})
	if eventFired.Load() {
		t.Fatal("non-esphome event should have been rejected")
	}

	// Service call with allow_service_calls=false (default) must be rejected and create an issue.
	em.handleServiceCall(nil, &pb.HomeassistantActionRequest{
		Service: "light.turn_on",
		IsEvent: false,
	})
	if serviceCalled.Load() {
		t.Fatal("service call should have been rejected when allow_service_calls=false")
	}
	if iss := env.reg.Issues.Get(Domain, em.servicesIssueID()); iss == nil {
		t.Fatal("expected service_calls_not_allowed repair issue")
	}
}
