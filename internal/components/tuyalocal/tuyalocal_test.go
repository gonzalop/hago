package tuyalocal

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	binarysensor "github.com/gonzalop/hago/internal/components/binarysensor"
	numbercomp "github.com/gonzalop/hago/internal/components/number"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const (
	testDeviceID = "eb5e66358c9f9506a7yqik"
	testLocalKey = "0123456789abcdef"
)

// fakeTuyaV35Server implements a minimal in-memory Tuya v3.5 device over TCP.
type fakeTuyaV35Server struct {
	ln       net.Listener
	localKey []byte

	mu          sync.Mutex
	baseDPs     map[string]any
	optionalDPs map[string]any
	conns       map[net.Conn][]byte // active conn -> sessionKey
	rejecting   bool
	updatedIDs  []int
	closed      bool
}

func newFakeTuyaV35Server(t *testing.T, localKey string) *fakeTuyaV35Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &fakeTuyaV35Server{
		ln:       ln,
		localKey: []byte(localKey),
		baseDPs: map[string]any{
			"1":   false,
			"106": true,
			"141": int64(9),
			"142": int64(0),
			"143": int64(12),
			"144": int64(30),
			"145": int64(15),
			"146": int64(0),
			"147": int64(18),
			"148": int64(0),
			"149": int64(2400),
			"151": int64(3),
			"152": int64(1800),
			"154": int64(3),
			"155": int64(1500),
			"157": int64(3),
			"158": int64(1200),
			"160": int64(2),
			"189": false,
			"190": int64(3000),
			"191": int64(60),
		},
		optionalDPs: map[string]any{
			"2":   int64(0),
			"102": true,
			"103": int64(2200),
			"104": int64(3873), // 0x0f21
		},
		conns: map[net.Conn][]byte{},
	}
	go s.acceptLoop()
	t.Cleanup(func() { s.Close() })
	return s
}

func (s *fakeTuyaV35Server) Addr() string {
	return s.ln.Addr().String()
}

func (s *fakeTuyaV35Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.conns = map[net.Conn][]byte{}
	s.mu.Unlock()
	_ = s.ln.Close()
}

func (s *fakeTuyaV35Server) DropConnectionsAndReject(reject bool) {
	s.mu.Lock()
	s.rejecting = reject
	for c := range s.conns {
		_ = c.Close()
	}
	s.conns = map[net.Conn][]byte{}
	s.mu.Unlock()
}

func (s *fakeTuyaV35Server) PushDPs(dps map[string]any) {
	s.mu.Lock()
	maps.Copy(s.baseDPs, dps)
	conns := maps.Clone(s.conns)
	s.mu.Unlock()

	body, _ := json.Marshal(map[string]any{"dps": dps})
	payload := append(append([]byte{}, v35ProtocolHeader...), body...)
	for c, key := range conns {
		_ = writeDeviceFrame(c, key, 0, cmdStatus, payload)
	}
}

func (s *fakeTuyaV35Server) GetDP(id string) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.baseDPs[id]; ok {
		return v
	}
	return s.optionalDPs[id]
}

func (s *fakeTuyaV35Server) acceptLoop() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		reject := s.rejecting || s.closed
		s.mu.Unlock()
		if reject {
			_ = c.Close()
			continue
		}
		go s.handleConn(c)
	}
}

func writeDeviceFrame(w io.Writer, key []byte, seqno, cmd uint32, payload []byte) error {
	plain := make([]byte, 4+len(payload))
	binary.BigEndian.PutUint32(plain[:4], 0) // retcode = 0
	copy(plain[4:], payload)
	frame, err := encodeFrame6699(key, seqno, cmd, plain)
	if err != nil {
		return err
	}
	_, err = w.Write(frame)
	return err
}

func (s *fakeTuyaV35Server) handleConn(c net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		_ = c.Close()
	}()

	// Step 1: read SESS_KEY_NEG_START (0x03).
	f1, err := readFrame6699(c, s.localKey, false)
	if err != nil || f1.cmd != cmdSessKeyNegStart || len(f1.payload) != 16 {
		return
	}
	localNonce := f1.payload
	remoteNonce := make([]byte, 16)
	_, _ = io.ReadFull(rand.Reader, remoteNonce)
	respPayload := append(append([]byte{}, remoteNonce...), hmacSHA256(s.localKey, localNonce)...)
	if err := writeDeviceFrame(c, s.localKey, f1.seqno, cmdSessKeyNegResp, respPayload); err != nil {
		return
	}

	// Step 3: read SESS_KEY_NEG_FINISH (0x05).
	f3, err := readFrame6699(c, s.localKey, false)
	if err != nil || f3.cmd != cmdSessKeyNegFinish {
		return
	}
	if !hmac.Equal(f3.payload, hmacSHA256(s.localKey, remoteNonce)) {
		return
	}
	sessKey, err := deriveSessionKeyV35(s.localKey, localNonce, remoteNonce)
	if err != nil {
		return
	}

	s.mu.Lock()
	s.conns[c] = sessKey
	s.mu.Unlock()

	for {
		f, err := readFrame6699(c, sessKey, false)
		if err != nil {
			return
		}
		switch f.cmd {
		case cmdHeartBeat:
			_ = writeDeviceFrame(c, sessKey, f.seqno, cmdHeartBeat, nil)
		case cmdDPQueryNew:
			s.mu.Lock()
			snap := maps.Clone(s.baseDPs)
			s.mu.Unlock()
			body, _ := json.Marshal(map[string]any{"dps": snap})
			_ = writeDeviceFrame(c, sessKey, f.seqno, cmdDPQueryNew, body)
		case cmdUpdateDPs:
			var req struct {
				DPID []int `json:"dpId"`
			}
			_ = json.Unmarshal(f.payload, &req)
			s.mu.Lock()
			s.updatedIDs = append([]int(nil), req.DPID...)
			snap := maps.Clone(s.optionalDPs)
			s.mu.Unlock()
			body, _ := json.Marshal(map[string]any{"dps": snap})
			payload := append(append([]byte{}, v35ProtocolHeader...), body...)
			_ = writeDeviceFrame(c, sessKey, f.seqno, cmdStatus, payload)
		case cmdControlNew:
			raw := f.payload
			if bytes.HasPrefix(raw, []byte("3.5")) && len(raw) >= 15 {
				raw = raw[15:]
			}
			if dps, ok := parseDPsPayload(raw); ok {
				s.mu.Lock()
				for k, v := range dps {
					if _, isOpt := s.optionalDPs[k]; isOpt {
						s.optionalDPs[k] = v
					} else {
						s.baseDPs[k] = v
					}
				}
				s.mu.Unlock()
				body, _ := json.Marshal(map[string]any{"dps": dps})
				payload := append(append([]byte{}, v35ProtocolHeader...), body...)
				_ = writeDeviceFrame(c, sessKey, f.seqno, cmdStatus, payload)
			}
		}
	}
}

func setupTestEnv(t *testing.T, configDir string) (*core.Hass, *configentries.Manager, *registry.Registries) {
	t.Helper()
	if configDir == "" {
		configDir = t.TempDir()
	}
	h := core.New(core.Options{ConfigDir: configDir})
	ce := configentries.New(h, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatalf("ce.Load: %v", err)
	}
	reg := registry.New(h, registry.Options{ConfigEntries: ce})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(h, reg, entity.Options{})
	switchcomp.Setup(em)
	numbercomp.Setup(em)
	binarysensor.Setup(em)
	timecomp.Setup(em)

	ce.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	Register(Options{
		Hass:          h,
		ConfigEntries: ce,
		ConfigDir:     configDir,
		RetryInitial:  40 * time.Millisecond,
		RetryMax:      120 * time.Millisecond,
		Heartbeat:     200 * time.Millisecond,
		ReadTimeout:   2 * time.Second,
	})
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	return h, ce, reg
}

func waitForState(t *testing.T, h *core.Hass, entityID, want string) *core.State {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.States.Get(entityID); st != nil && st.State == want {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := h.States.Get(entityID)
	got := "<nil>"
	if st != nil {
		got = st.State
	}
	t.Fatalf("entity %s: got state %q, want %q", entityID, got, want)
	return nil
}

func TestConfigFlow(t *testing.T) {
	_, ce, _ := setupTestEnv(t, "")

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("expected user form, got %+v", res)
	}

	// Short local_key should return form error.
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfHost, "127.0.0.1",
		ConfDeviceID, testDeviceID,
		ConfLocalKey, "short",
		ConfType, "black_decker_pool_pump",
	))
	if err != nil {
		t.Fatalf("Configure invalid: %v", err)
	}
	if res.Type != flow.Form {
		t.Fatalf("expected form, got %+v", res)
	}
	if errVal, _ := res.Errors.GetStr(ConfLocalKey); errVal != "invalid_local_key" {
		t.Fatalf("expected invalid_local_key error, got %v", errVal)
	}

	// Valid input creates entry.
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfHost, "127.0.0.1:1",
		ConfDeviceID, testDeviceID,
		ConfLocalKey, testLocalKey,
		ConfProtocolVersion, "3.5",
		ConfType, "black_decker_pool_pump",
		ConfName, "Pool pump",
	))
	if err != nil {
		t.Fatalf("Configure valid: %v", err)
	}
	if res.Type != flow.CreateEntry || res.Title == nil || *res.Title != "Pool pump" {
		t.Fatalf("expected create_entry Pool pump, got %+v", res)
	}

	// Second flow for same device_id aborts with already_configured.
	res2, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init 2: %v", err)
	}
	res2, err = ce.Flows().Configure(res2.FlowID, pyval.DictOf(
		ConfHost, "127.0.0.1:1",
		ConfDeviceID, testDeviceID,
		ConfLocalKey, testLocalKey,
		ConfType, "black_decker_pool_pump",
	))
	if err != nil {
		t.Fatalf("Configure dup: %v", err)
	}
	if res2.Type != flow.Abort || res2.Reason != "already_configured" {
		t.Fatalf("expected already_configured abort, got %+v", res2)
	}
}

func TestBlackDeckerPoolPumpEndToEnd(t *testing.T) {
	srv := newFakeTuyaV35Server(t, testLocalKey)
	h, ce, reg := setupTestEnv(t, "")
	ctx := context.Background()

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfHost, srv.Addr(),
		ConfDeviceID, testDeviceID,
		ConfLocalKey, testLocalKey,
		ConfProtocolVersion, "3.5",
		ConfType, "black_decker_pool_pump",
		ConfName, "Pool pump",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure: res=%+v err=%v", res, err)
	}
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 config entry, got %d", len(entries))
	}
	entry := entries[0]
	ce.Wait()
	t.Cleanup(func() { _, _ = ce.Unload(context.Background(), entry.EntryID) })

	// Wait for initial DPs + UPDATEDPS to populate states.
	waitForState(t, h, "switch.pool_pump_pump_power", "off")
	waitForState(t, h, "switch.pool_pump_schedule_mode", "on")
	waitForState(t, h, "number.pool_pump_manual_speed", "2200.0")
	waitForState(t, h, "number.pool_pump_pump_clock_raw", "3873.0")
	waitForState(t, h, "binary_sensor.pool_pump_fault", "off")
	waitForState(t, h, "time.pool_pump_mode_1_start_time", "09:00:00")
	waitForState(t, h, "time.pool_pump_mode_2_start_time", "12:30:00")
	waitForState(t, h, "number.pool_pump_quick_clean_duration", "60.0")

	// Verify all 21 entities from black_decker_pool_pump.yaml are registered.
	allEnts := reg.Entities.ForConfigEntry(entry.EntryID)
	if len(allEnts) != 21 {
		t.Fatalf("expected 21 entities, got %d", len(allEnts))
	}

	// Verify device registry metadata.
	dev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, testDeviceID}, entry.EntryID)
	if dev == nil {
		t.Fatal("expected device in registry")
	}
	if dev.Manufacturer == nil || *dev.Manufacturer != "Black+Decker" {
		t.Fatalf("unexpected manufacturer: %v", dev.Manufacturer)
	}
	if dev.ModelID == nil || *dev.ModelID != "e1nam2tw" {
		t.Fatalf("unexpected model_id: %v", dev.ModelID)
	}

	// Control: switch.turn_on -> DP 1 = true.
	if _, err := h.Services.Call(ctx, switchcomp.Domain, "turn_on", pyval.DictOf("entity_id", "switch.pool_pump_pump_power"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("switch.turn_on: %v", err)
	}
	waitForState(t, h, "switch.pool_pump_pump_power", "on")
	if got := srv.GetDP("1"); got != true {
		t.Fatalf("expected DP 1 = true, got %#v", got)
	}

	// Control: number.set_value -> DP 103 = 2800 and DP 104 = 5409 (0x1521).
	if _, err := h.Services.Call(ctx, numbercomp.Domain, "set_value", pyval.DictOf("entity_id", "number.pool_pump_manual_speed", "value", 2800.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("number.set_value speed: %v", err)
	}
	waitForState(t, h, "number.pool_pump_manual_speed", "2800.0")

	if _, err := h.Services.Call(ctx, numbercomp.Domain, "set_value", pyval.DictOf("entity_id", "number.pool_pump_pump_clock_raw", "value", 5409.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("number.set_value clock: %v", err)
	}
	waitForState(t, h, "number.pool_pump_pump_clock_raw", "5409.0")

	// Control: time.set_value -> DP 141 = 7, DP 142 = 40.
	if _, err := h.Services.Call(ctx, timecomp.Domain, "set_value", pyval.DictOf("entity_id", "time.pool_pump_mode_1_start_time", "time", "07:40:00"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("time.set_value: %v", err)
	}
	waitForState(t, h, "time.pool_pump_mode_1_start_time", "07:40:00")
	if srv.GetDP("141") != int64(7) || srv.GetDP("142") != int64(40) {
		t.Fatalf("expected DP 141=7, 142=40, got %v, %v", srv.GetDP("141"), srv.GetDP("142"))
	}

	// Fault push: DP 2 = 4 -> binary_sensor on + fault_code attribute = 4.
	srv.PushDPs(map[string]any{"2": int64(4)})
	st := waitForState(t, h, "binary_sensor.pool_pump_fault", "on")
	if fc, ok := st.Attributes.GetStr("fault_code"); !ok || fc != int64(4) {
		t.Fatalf("expected fault_code=4, got %#v (ok=%v)", fc, ok)
	}
	srv.PushDPs(map[string]any{"2": int64(0)})
	waitForState(t, h, "binary_sensor.pool_pump_fault", "off")

	// Simulate Z-Wave breaker power-off -> unavailable -> power-on -> recovers.
	srv.DropConnectionsAndReject(true)
	waitForState(t, h, "switch.pool_pump_pump_power", "unavailable")
	waitForState(t, h, "number.pool_pump_manual_speed", "unavailable")

	srv.DropConnectionsAndReject(false)
	waitForState(t, h, "switch.pool_pump_pump_power", "on")
	waitForState(t, h, "number.pool_pump_manual_speed", "2800.0")
}

func TestCustomProfileOverrideFromConfigDir(t *testing.T) {
	dir := t.TempDir()
	devDir := filepath.Join(dir, "custom_components", "tuya_local", "devices")
	if err := os.MkdirAll(devDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customYAML := `
name: Custom Plug
entities:
  - entity: switch
    name: Power
    dps:
      - id: 1
        type: boolean
        name: switch
`
	if err := os.WriteFile(filepath.Join(devDir, "custom_plug.yaml"), []byte(customYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	profs := loadProfiles(dir)
	if _, ok := profs["black_decker_pool_pump"]; !ok {
		t.Fatal("missing embedded black_decker_pool_pump profile")
	}
	if p, ok := profs["custom_plug"]; !ok || p.Name != "Custom Plug" || len(p.Entities) != 1 {
		t.Fatalf("custom profile not loaded properly: %+v", p)
	}
}
