package esphome

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"google.golang.org/protobuf/proto"
)

type testEnv struct {
	t       *testing.T
	hass    *core.Hass
	reg     *registry.Registries
	entMgr  *entity.Manager
	entries *configentries.Manager
	tmpl    *template.Env
	esp     *ESPHome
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
	tmpl := template.NewEnv()
	esp := Register(Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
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

type fakeNode struct {
	t               *testing.T
	ln              net.Listener
	deviceInfo      *pb.DeviceInfoResponse
	entities        []proto.Message
	services        []*pb.ListEntitiesServicesResponse
	initialStates   []proto.Message
	noisePSK        string
	password        string
	apiVersionMinor uint32

	mu       sync.Mutex
	writeMu  sync.Mutex
	conns    []net.Conn
	received []proto.Message
	onExec   func(*pb.ExecuteServiceRequest) *pb.ExecuteServiceResponse
	msgCh    chan proto.Message
}

func newFakeNode(t *testing.T, di *pb.DeviceInfoResponse) *fakeNode {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	fn := &fakeNode{
		t:          t,
		ln:         ln,
		deviceInfo: di,
		msgCh:      make(chan proto.Message, 64),
	}
	t.Cleanup(func() {
		_ = ln.Close()
		fn.mu.Lock()
		for _, c := range fn.conns {
			_ = c.Close()
		}
		fn.mu.Unlock()
	})
	go fn.acceptLoop()
	return fn
}

func (fn *fakeNode) hostPort() (string, int) {
	host, portStr, _ := net.SplitHostPort(fn.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}

func (fn *fakeNode) acceptLoop() {
	for {
		c, err := fn.ln.Accept()
		if err != nil {
			return
		}
		fn.mu.Lock()
		fn.conns = append(fn.conns, c)
		fn.mu.Unlock()
		go fn.serveConn(c)
	}
}

func (fn *fakeNode) serveConn(c net.Conn) {
	defer func() { _ = c.Close() }()
	fn.mu.Lock()
	psk := fn.noisePSK
	di := fn.deviceInfo
	fn.mu.Unlock()
	if psk != "" {
		fr, err := api.AcceptServerFramer(c, psk, di.Name, di.MacAddress)
		if err != nil {
			return
		}
		fn.serveFramed(fr)
		return
	}
	// Peek first byte for plaintext framing.
	buf := make([]byte, 1)
	if _, err := io.ReadFull(c, buf); err != nil {
		return
	}
	if buf[0] != 0x00 {
		return
	}
	for {
		id, payload, err := readPlaintextAfterPreamble(c)
		if err != nil {
			return
		}
		msg, err := api.DecodeMessage(id, payload)
		if err != nil {
			return
		}
		fn.mu.Lock()
		fn.received = append(fn.received, msg)
		fn.mu.Unlock()
		select {
		case fn.msgCh <- msg:
		default:
		}
		switch m := msg.(type) {
		case *pb.HelloRequest:
			minor := fn.apiVersionMinor
			if minor == 0 {
				minor = 10
			}
			fn.writeMsg(c, &pb.HelloResponse{
				ApiVersionMajor: 1,
				ApiVersionMinor: minor,
				ServerInfo:      "fake-esphome",
				Name:            fn.deviceInfo.Name,
			})
		//lint:ignore SA1019 legacy ESPHome password support
		case *pb.AuthenticationRequest:
			fn.mu.Lock()
			wantPw := fn.password
			fn.mu.Unlock()
			//lint:ignore SA1019 legacy ESPHome password support
			fn.writeMsg(c, &pb.AuthenticationResponse{InvalidPassword: wantPw != "" && m.Password != wantPw})
		case *pb.DeviceInfoRequest:
			fn.mu.Lock()
			di := fn.deviceInfo
			fn.mu.Unlock()
			fn.writeMsg(c, di)
		case *pb.ListEntitiesRequest:
			fn.mu.Lock()
			ents := append([]proto.Message(nil), fn.entities...)
			svcs := append([]*pb.ListEntitiesServicesResponse(nil), fn.services...)
			fn.mu.Unlock()
			for _, e := range ents {
				fn.writeMsg(c, e)
			}
			for _, s := range svcs {
				fn.writeMsg(c, s)
			}
			fn.writeMsg(c, &pb.ListEntitiesDoneResponse{})
		case *pb.SubscribeStatesRequest:
			fn.mu.Lock()
			init := append([]proto.Message(nil), fn.initialStates...)
			fn.mu.Unlock()
			for _, st := range init {
				fn.writeMsg(c, st)
			}
		case *pb.PingRequest:
			fn.writeMsg(c, &pb.PingResponse{})
		case *pb.ExecuteServiceRequest:
			if fn.onExec != nil {
				if resp := fn.onExec(m); resp != nil {
					fn.writeMsg(c, resp)
				}
			}
		case *pb.DisconnectRequest:
			fn.writeMsg(c, &pb.DisconnectResponse{})
			return
		}
		// Read next preamble byte
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		if buf[0] != 0x00 {
			return
		}
	}
}

func (fn *fakeNode) writeMsg(c net.Conn, msg proto.Message) {
	fn.writeMu.Lock()
	defer fn.writeMu.Unlock()
	_ = writePlaintext(c, msg)
}

func (fn *fakeNode) serveFramed(fr api.Framer) {
	write := func(msg proto.Message) {
		id, payload, err := api.EncodeMessage(msg)
		if err != nil {
			return
		}
		fn.writeMu.Lock()
		defer fn.writeMu.Unlock()
		_ = fr.WritePacket(id, payload)
	}
	for {
		id, payload, err := fr.ReadPacket()
		if err != nil {
			return
		}
		msg, err := api.DecodeMessage(id, payload)
		if err != nil {
			return
		}
		fn.mu.Lock()
		fn.received = append(fn.received, msg)
		fn.mu.Unlock()
		select {
		case fn.msgCh <- msg:
		default:
		}
		switch m := msg.(type) {
		case *pb.HelloRequest:
			minor := fn.apiVersionMinor
			if minor == 0 {
				minor = 10
			}
			write(&pb.HelloResponse{
				ApiVersionMajor: 1,
				ApiVersionMinor: minor,
				ServerInfo:      "fake-esphome",
				Name:            fn.deviceInfo.Name,
			})
		//lint:ignore SA1019 legacy ESPHome password support
		case *pb.AuthenticationRequest:
			fn.mu.Lock()
			wantPw := fn.password
			fn.mu.Unlock()
			//lint:ignore SA1019 legacy ESPHome password support
			write(&pb.AuthenticationResponse{InvalidPassword: wantPw != "" && m.Password != wantPw})
		case *pb.DeviceInfoRequest:
			fn.mu.Lock()
			di := fn.deviceInfo
			fn.mu.Unlock()
			write(di)
		case *pb.ListEntitiesRequest:
			write(&pb.ListEntitiesDoneResponse{})
		case *pb.PingRequest:
			write(&pb.PingResponse{})
		case *pb.DisconnectRequest:
			write(&pb.DisconnectResponse{})
			return
		}
	}
}

func (fn *fakeNode) sendToLatest(msg proto.Message) {
	fn.mu.Lock()
	var c net.Conn
	if len(fn.conns) > 0 {
		c = fn.conns[len(fn.conns)-1]
	}
	fn.mu.Unlock()
	if c != nil {
		fn.writeMsg(c, msg)
	}
}

func (fn *fakeNode) waitForMsg(t *testing.T, match func(proto.Message) bool) proto.Message {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-fn.msgCh:
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatal("timed out waiting for message on fakeNode")
			return nil
		}
	}
}

func readVarUint(r io.Reader) (uint32, error) {
	var res uint32
	var shift uint
	var b [1]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, err
		}
		res |= uint32(b[0]&0x7f) << shift
		if b[0]&0x80 == 0 {
			return res, nil
		}
		shift += 7
	}
}

func readPlaintextAfterPreamble(r io.Reader) (uint16, []byte, error) {
	length, err := readVarUint(r)
	if err != nil {
		return 0, nil, err
	}
	msgType, err := readVarUint(r)
	if err != nil {
		return 0, nil, err
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}
	return uint16(msgType), payload, nil
}

func appendVarUint(b []byte, v uint32) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func writePlaintext(w io.Writer, msg proto.Message) error {
	id, payload, err := api.EncodeMessage(msg)
	if err != nil {
		return err
	}
	var hdr []byte
	hdr = append(hdr, 0x00)
	hdr = appendVarUint(hdr, uint32(len(payload)))
	hdr = appendVarUint(hdr, uint32(id))
	hdr = append(hdr, payload...)
	_, err = w.Write(hdr)
	return err
}

func randomPSK(t *testing.T) string {
	t.Helper()
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b[:])
}

func TestStorageEncryptionKeysAndEntryStore(t *testing.T) {
	env := newTestEnv(t)

	// EncryptionKeyStorage
	psk := randomPSK(t)
	if err := env.esp.encKeys.StoreKey("AA:BB:CC:DD:EE:FF", psk); err != nil {
		t.Fatalf("StoreKey: %v", err)
	}
	got, err := env.esp.encKeys.GetKey("aa:bb:cc:dd:ee:ff")
	if err != nil || got != psk {
		t.Fatalf("GetKey = (%q, %v), want %q", got, err, psk)
	}
	// Reload from disk with fresh instance
	reloaded := NewEncryptionKeyStorage(env.hass, storage.Options{})
	got2, err := reloaded.GetKey("AA:BB:CC:DD:EE:FF")
	if err != nil || got2 != psk {
		t.Fatalf("reloaded GetKey = (%q, %v), want %q", got2, err, psk)
	}
	if err := env.esp.encKeys.RemoveKey("aa:bb:cc:dd:ee:ff"); err != nil {
		t.Fatalf("RemoveKey: %v", err)
	}
	got3, _ := env.esp.encKeys.GetKey("aa:bb:cc:dd:ee:ff")
	if got3 != "" {
		t.Fatalf("after RemoveKey got %q, want empty", got3)
	}

	// EntryStore
	store := NewEntryStore(env.hass, "entry123", storage.Options{})
	snap := &EntrySnapshot{
		DeviceInfo: &pb.DeviceInfoResponse{
			Name:       "livingroom",
			MacAddress: "AA:BB:CC:DD:EE:01",
		},
		Entities: []proto.Message{
			&pb.ListEntitiesSensorResponse{ObjectId: "temp", Key: 1, Name: "Temp"},
		},
		Services: []*pb.ListEntitiesServicesResponse{
			{Name: "ping", Key: 42},
		},
	}
	if err := store.Save(snap); err != nil {
		t.Fatalf("EntryStore.Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("EntryStore.Load: %v", err)
	}
	if loaded == nil || loaded.DeviceInfo.Name != "livingroom" || len(loaded.Entities) != 1 || len(loaded.Services) != 1 {
		t.Fatalf("unexpected loaded snapshot: %+v", loaded)
	}
	uid := BuildDeviceUniqueID("aa:bb:cc:dd:ee:01", loaded.Entities[0])
	if uid != "AA:BB:CC:DD:EE:01/0/sensor/Temp" {
		t.Fatalf("BuildDeviceUniqueID = %q", uid)
	}
	if leg := buildLegacyDeviceUniqueID("aa:bb:cc:dd:ee:01", loaded.Entities[0], 1); leg != "AA:BB:CC:DD:EE:01-sensor-temp" {
		t.Fatalf("legacy v1 unique_id = %q", leg)
	}
}

func TestConfigFlowUserAndDiscoveryAndOptions(t *testing.T) {
	env := newTestEnv(t)
	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "kitchen",
		FriendlyName:   "Kitchen Node",
		MacAddress:     "AA:BB:CC:DD:EE:10",
		EsphomeVersion: "2026.1.0",
		Model:          "esp32dev",
	})
	host, port := fn.hostPort()

	// User flow
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Flows.Init(user): %v", err)
	}
	if res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("step 1 = (%v, %s), want form user", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfHost, host, ConfPort, int64(port)))
	if err != nil {
		t.Fatalf("Flows.Configure(user): %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("result type = %v (step=%s, errors=%v), want create_entry", res.Type, res.StepID, res.Errors)
	}
	if res.Title == nil || *res.Title != "Kitchen Node" {
		t.Fatalf("title = %v, want Kitchen Node", res.Title)
	}

	// Duplicate zeroconf discovery should abort as already_configured
	zcRes, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", "zeroconf"), pyval.DictOf(
		"host", host,
		"port", int64(port),
		"hostname", "kitchen.local.",
		"properties", pyval.DictOf("mac", "aabbccddee10", "friendly_name", "Kitchen Node"),
	))
	if err != nil {
		t.Fatalf("Flows.Init(zeroconf): %v", err)
	}
	if zcRes.Type != flow.Abort || !strings.HasPrefix(zcRes.Reason, "already_configured") {
		t.Fatalf("zeroconf duplicate = (%v, %s), want abort already_configured*", zcRes.Type, zcRes.Reason)
	}

	// MQTT discovery for a new device should show discovery_confirm
	mqttPayload, _ := json.Marshal(map[string]any{
		"mac":           "aabbccddee20",
		"name":          "garage",
		"friendly_name": "Garage",
		"ip":            "127.0.0.1",
		"port":          6053,
	})
	mqttRes, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", "mqtt"), pyval.DictOf(
		"topic", "esphome/discover/garage",
		"payload", string(mqttPayload),
	))
	if err != nil {
		t.Fatalf("Flows.Init(mqtt): %v", err)
	}
	if mqttRes.Type != flow.Form || mqttRes.StepID != "discovery_confirm" {
		t.Fatalf("mqtt discovery = (%v, %s), want form discovery_confirm", mqttRes.Type, mqttRes.StepID)
	}

	// Options flow on created entry
	allEntries := env.entries.Entries(Domain, false, false)
	if len(allEntries) != 1 {
		t.Fatalf("entries count = %d, want 1", len(allEntries))
	}
	optRes, err := env.entries.OptionsFlows().Init(allEntries[0].EntryID, nil, nil)
	if err != nil {
		t.Fatalf("OptionsFlows.Init: %v", err)
	}
	if optRes.Type != flow.Form || optRes.StepID != "init" {
		t.Fatalf("options init = (%v, %s)", optRes.Type, optRes.StepID)
	}
	optRes, err = env.entries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		ConfAllowServiceCalls, true,
		ConfSubscribeLogs, true,
	))
	if err != nil {
		t.Fatalf("OptionsFlows.Configure: %v", err)
	}
	if optRes.Type != flow.CreateEntry {
		t.Fatalf("options result = %v, want create_entry", optRes.Type)
	}
}

func TestConfigFlowNameConflictMigrate(t *testing.T) {
	env := newTestEnv(t)
	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "hallway",
		FriendlyName:   "Hallway",
		MacAddress:     "AA:BB:CC:DD:EE:30",
		EsphomeVersion: "2026.1.0",
	})
	host, port := fn.hostPort()

	// Seed an existing entry with the same device_name ("hallway") but an old MAC.
	oldMAC := "aa:bb:cc:dd:ee:99"
	oldEntry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Hallway",
		UniqueID: &oldMAC,
		Data: pyval.DictOf(
			ConfHost, "127.0.0.1",
			ConfPort, int64(6053),
			ConfDeviceName, "hallway",
		),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	dev, err := env.reg.Devices.GetOrCreate(oldEntry.EntryID, registry.DeviceInfo{
		Connections: [][2]string{{"mac", oldMAC}},
	})
	if err != nil {
		t.Fatalf("GetOrCreate device: %v", err)
	}
	ent, err := env.reg.Entities.GetOrCreate("sensor", Domain, "AA:BB:CC:DD:EE:99-sensor-temp", registry.EntityCreate{
		ConfigEntryID: registry.Set(&oldEntry.EntryID),
		DeviceID:      registry.Set(&dev.ID),
	})
	if err != nil {
		t.Fatalf("GetOrCreate entity: %v", err)
	}

	// User flow connects to replacement hardware -> name_conflict menu -> migrate
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf(ConfHost, host, ConfPort, int64(port)))
	if err != nil {
		t.Fatalf("Configure host: %v", err)
	}
	if res.Type != flow.Menu || res.StepID != "name_conflict" {
		t.Fatalf("got (%v, %s), want menu name_conflict", res.Type, res.StepID)
	}
	res, err = env.entries.Flows().Configure(res.FlowID, pyval.DictOf("next_step_id", "name_conflict_migrate"))
	if err != nil {
		t.Fatalf("Configure migrate: %v", err)
	}
	if res.Type != flow.Abort || res.Reason != "name_conflict_migrated" {
		t.Fatalf("migrate result = (%v, %s), want abort name_conflict_migrated", res.Type, res.Reason)
	}
	if got := strAny(oldEntry.UniqueID()); got != "aa:bb:cc:dd:ee:30" {
		t.Fatalf("migrated entry unique_id = %q, want aa:bb:cc:dd:ee:30", got)
	}
	updatedEnt := env.reg.Entities.Get(ent.EntityID)
	if updatedEnt == nil || updatedEnt.UniqueID != "AA:BB:CC:DD:EE:30-sensor-temp" {
		t.Fatalf("migrated entity unique_id = %v", updatedEnt)
	}
}

func TestRuntimeDeviceRegistryAndHABridge(t *testing.T) {
	env := newTestEnv(t)
	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:           "office-node",
		FriendlyName:   "Office Node",
		MacAddress:     "AA:BB:CC:DD:EE:40",
		EsphomeVersion: "2026.1.0",
		ProjectName:    "acme.widget",
		ProjectVersion: "1.2.3",
		WebserverPort:  80,
		SuggestedArea:  "Office",
		Devices: []*pb.DeviceInfo{
			{DeviceId: 1, Name: "Relay Sub", Relation: pb.DeviceRelation_DEVICE_RELATION_VIA},
			{DeviceId: 2, Name: "Child Sub", Relation: pb.DeviceRelation_DEVICE_RELATION_CHILD},
		},
	})
	var execCalls []*pb.ExecuteServiceRequest
	fn.services = []*pb.ListEntitiesServicesResponse{
		{
			Name:             "echo",
			Key:              7,
			SupportsResponse: pb.SupportsResponseType_SUPPORTS_RESPONSE_ONLY,
			Args: []*pb.ListEntitiesServicesArgument{
				{Name: "msg", Type: pb.ServiceArgType_SERVICE_ARG_TYPE_STRING},
				{Name: "count", Type: pb.ServiceArgType_SERVICE_ARG_TYPE_INT},
			},
		},
	}
	fn.onExec = func(req *pb.ExecuteServiceRequest) *pb.ExecuteServiceResponse {
		execCalls = append(execCalls, req)
		return &pb.ExecuteServiceResponse{
			CallId:       req.CallId,
			Success:      true,
			ResponseData: []byte(`{"echoed":"ok"}`),
		}
	}

	host, port := fn.hostPort()
	mac := "aa:bb:cc:dd:ee:40"
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Office Node",
		UniqueID: &mac,
		Data: pyval.DictOf(
			ConfHost, host,
			ConfPort, int64(port),
			ConfDeviceName, "office-node",
		),
		Options: pyval.DictOf(ConfAllowServiceCalls, true),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.entries.Unload(context.Background(), entry.EntryID)
	})

	// Wait for SubscribeHomeAssistantStatesRequest (last message sent in onConnect)
	fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.SubscribeHomeAssistantStatesRequest)
		return ok
	})

	// Verify device registry (main + VIA + CHILD)
	devs := env.reg.Devices.ForConfigEntry(entry.EntryID)
	if len(devs) != 3 {
		t.Fatalf("devices = %d, want 3 (main + via + child)", len(devs))
	}
	rd := env.esp.RuntimeData(entry.EntryID)
	if rd == nil || rd.MainDeviceEntryID == "" {
		t.Fatal("MainDeviceEntryID not set")
	}
	children := env.reg.Devices.Children(rd.MainDeviceEntryID)
	if len(children) != 1 || children[0].Name == nil || *children[0].Name != "Child Sub" {
		t.Fatalf("children = %+v, want Child Sub", children)
	}

	// Verify GetTimeRequest -> GetTimeResponse
	fn.sendToLatest(&pb.GetTimeRequest{})
	timeResp := fn.waitForMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.GetTimeResponse)
		return ok
	}).(*pb.GetTimeResponse)
	if timeResp.EpochSeconds == 0 {
		t.Fatal("GetTimeResponse.EpochSeconds == 0")
	}

	// Verify user-defined ESPHome service -> esphome.office_node_echo
	svcResp, err := env.hass.Services.Call(context.Background(), Domain, "office_node_echo",
		pyval.DictOf("msg", "hello", "count", int64(3)),
		core.CallOptions{Blocking: true, ReturnResponse: true},
	)
	if err != nil {
		t.Fatalf("Services.Call(office_node_echo): %v", err)
	}
	if got, _ := svcResp.GetStr("echoed"); got != "ok" {
		t.Fatalf("service response = %v, want echoed=ok", svcResp)
	}

	// Verify HA state subscription (initial + updates)
	_ = env.hass.States.Set("sensor.test_temp", "21.5", pyval.DictOf("flag", true), core.SetOptions{})
	fn.sendToLatest(&pb.SubscribeHomeAssistantStateResponse{
		EntityId: "sensor.test_temp",
	})
	stMsg := fn.waitForMsg(t, func(m proto.Message) bool {
		s, ok := m.(*pb.HomeAssistantStateResponse)
		return ok && s.EntityId == "sensor.test_temp"
	}).(*pb.HomeAssistantStateResponse)
	if stMsg.State != "21.5" {
		t.Fatalf("initial HA state = %q, want 21.5", stMsg.State)
	}

	// Verify HomeassistantActionRequest (service call with response + tag_scanned event)
	env.hass.Services.Register("testdom", "ping", &core.Service{
		SupportsResponse: core.ResponseOnly,
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			v, _ := call.Data.GetStr("x")
			return pyval.DictOf("got", v), nil
		},
	})
	fn.sendToLatest(&pb.HomeassistantActionRequest{
		Service:       "testdom.ping",
		Data:          []*pb.HomeassistantServiceMap{{Key: "x", Value: "42"}},
		CallId:        99,
		WantsResponse: true,
	})
	actionResp := fn.waitForMsg(t, func(m proto.Message) bool {
		r, ok := m.(*pb.HomeassistantActionResponse)
		return ok && r.CallId == 99
	}).(*pb.HomeassistantActionResponse)
	if !actionResp.Success || !strings.Contains(string(actionResp.ResponseData), `"got":"42"`) {
		t.Fatalf("actionResp = %+v (%s)", actionResp, string(actionResp.ResponseData))
	}

	// Verify tag_scanned event
	tagEvCh := make(chan *core.Event, 1)
	unsubTag, _ := env.hass.Bus.Listen(tag.EventTagScanned, func(ev *core.Event) {
		select {
		case tagEvCh <- ev:
		default:
		}
	}, nil)
	defer unsubTag()

	fn.sendToLatest(&pb.HomeassistantActionRequest{
		Service: "esphome.tag_scanned",
		IsEvent: true,
		Data:    []*pb.HomeassistantServiceMap{{Key: "tag_id", Value: "nfc-123"}},
	})
	select {
	case ev := <-tagEvCh:
		if tid, _ := ev.Data.GetStr("tag_id"); tid != "nfc-123" {
			t.Fatalf("tag_id = %v, want nfc-123", tid)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tag_scanned event")
	}
}

func TestOfflineBootFromStore(t *testing.T) {
	env := newTestEnv(t)
	mac := "aa:bb:cc:dd:ee:50"
	entryID := "sleepy-entry-id"
	store := NewEntryStore(env.hass, entryID, storage.Options{})
	if err := store.Save(&EntrySnapshot{
		DeviceInfo: &pb.DeviceInfoResponse{
			Name:       "sleepy-node",
			MacAddress: mac,
		},
		Entities: []proto.Message{
			&pb.ListEntitiesSensorResponse{ObjectId: "bat", Key: 1, Name: "Battery"},
		},
		Services: []*pb.ListEntitiesServicesResponse{
			{Name: "wake", Key: 5},
		},
	}); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		EntryID:  entryID,
		Domain:   Domain,
		Version:  1,
		Title:    "Sleepy Node",
		UniqueID: &mac,
		Data: pyval.DictOf(
			ConfHost, "127.0.0.1",
			ConfPort, int64(1), // nothing listening
			ConfDeviceName, "sleepy-node",
		),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.entries.Unload(context.Background(), entry.EntryID)
	})

	// Cached user service should be registered even while device is offline
	if !env.hass.Services.Has(Domain, "sleepy_node_wake") {
		t.Fatal("expected cached service esphome.sleepy_node_wake to be registered on offline boot")
	}
	if len(env.reg.Devices.ForConfigEntry(entry.EntryID)) != 1 {
		t.Fatal("expected cached main device to be registered on offline boot")
	}
	if _, err := env.entries.Unload(context.Background(), entry.EntryID); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Unload: %v", err)
	}
}
